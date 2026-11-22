// Package collector keeps the database in sync with Gerrit and with
// Stackalytics' default data, and rebuilds the events table.
package collector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"stackinsight/internal/affiliation"
	"stackinsight/internal/events"
	"stackinsight/internal/gerrit"
	"stackinsight/internal/store"
)

// Config of a collector.
type Config struct {
	// Project name prefixes to collect, e.g. "openstack/", "x/".
	Prefixes []string
	// URL or local path of Stackalytics' default_data.json.
	DefaultData string
	// Changes per Gerrit request.
	PageSize int
	// Time spent on the initial backfill per cycle, so that incremental
	// syncs keep running while the backfill progresses.
	BackfillBudget time.Duration
	// Minimum delay between two events rebuilds while the backfill runs.
	RebuildEvery time.Duration
	// Delay between cycles in Run.
	Interval time.Duration
	// Robot detection.
	Events events.Options
	// User-Agent for default data downloads.
	UserAgent string
}

func (c *Config) defaults() {
	if c.PageSize == 0 {
		c.PageSize = 100
	}
	if c.BackfillBudget == 0 {
		c.BackfillBudget = 30 * time.Minute
	}
	if c.RebuildEvery == 0 {
		c.RebuildEvery = time.Hour
	}
	if c.Interval == 0 {
		c.Interval = 10 * time.Minute
	}
}

type Collector struct {
	cfg  Config
	g    *gerrit.Client
	s    *store.Store
	http *http.Client
	log  *slog.Logger
}

func New(cfg Config, g *gerrit.Client, s *store.Store) *Collector {
	cfg.defaults()
	return &Collector{cfg: cfg, g: g, s: s, http: &http.Client{Timeout: 2 * time.Minute}, log: slog.Default()}
}

// Run loops until ctx is cancelled.
func (c *Collector) Run(ctx context.Context) error {
	for {
		start := time.Now()
		if err := c.RunOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			c.log.Error("collection cycle failed", "error", err)
		}
		wait := c.cfg.Interval - time.Since(start)
		if wait < time.Minute {
			wait = time.Minute
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// RunOnce runs one cycle: projects, incremental sync, part of the backfill,
// default data, and an events rebuild when something changed.
func (c *Collector) RunOnce(ctx context.Context) error {
	if err := c.syncProjects(ctx); err != nil {
		return fmt.Errorf("projects: %w", err)
	}
	changed, err := c.syncIncremental(ctx)
	if err != nil {
		return fmt.Errorf("incremental sync: %w", err)
	}
	resolver, dataHash, dataChanged, err := c.defaultData(ctx)
	if err != nil {
		return fmt.Errorf("default data: %w", err)
	}
	// Show data as soon as possible: when events were never built (first
	// start) or affiliations changed, rebuild before the backfill, which
	// can take the whole cycle budget.
	last, _ := c.s.State(ctx, "events_rebuilt_at")
	if last == "" || dataChanged {
		if err := c.rebuild(ctx, resolver, dataHash); err != nil {
			return err
		}
		changed = 0
	}

	backfilled, done, err := c.backfill(ctx)
	if err != nil {
		return fmt.Errorf("backfill: %w", err)
	}
	changed += backfilled

	last, _ = c.s.State(ctx, "events_rebuilt_at")
	lastAt, _ := strconv.ParseInt(last, 10, 64)
	var noEvents bool
	if err := c.s.DB.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM events)`).Scan(&noEvents); err != nil {
		return err
	}
	due := done || noEvents || time.Since(time.Unix(lastAt, 0)) >= c.cfg.RebuildEvery
	if changed > 0 && due {
		return c.rebuild(ctx, resolver, dataHash)
	}
	return nil
}

// rebuild recomputes the events, then records which default data they
// were built with (only on success, so a failed rebuild is retried).
func (c *Collector) rebuild(ctx context.Context, r *affiliation.Resolver, dataHash string) error {
	stats, err := events.Rebuild(ctx, c.s, r, c.cfg.Events)
	if err != nil {
		return err
	}
	if err := c.s.SetState(ctx, "default_data_sha256", dataHash); err != nil {
		return err
	}
	c.log.Info("events rebuilt", "events", stats.Events, "robots", stats.Robots, "took", stats.Duration.Round(time.Millisecond))
	return c.s.SetState(ctx, "events_rebuilt_at", strconv.FormatInt(time.Now().Unix(), 10))
}

func (c *Collector) syncProjects(ctx context.Context) error {
	last, _ := c.s.State(ctx, "projects_synced_at")
	if at, _ := strconv.ParseInt(last, 10, 64); time.Since(time.Unix(at, 0)) < 24*time.Hour {
		return nil
	}
	var all []gerrit.Project
	for _, p := range c.cfg.Prefixes {
		projects, err := c.g.ListProjects(ctx, p)
		if err != nil {
			return err
		}
		all = append(all, projects...)
	}
	if err := c.s.SaveProjects(ctx, all); err != nil {
		return err
	}
	c.log.Info("projects listed", "count", len(all))
	return c.s.SetState(ctx, "projects_synced_at", strconv.FormatInt(time.Now().Unix(), 10))
}

func (c *Collector) prefixQuery() string {
	var parts []string
	for _, p := range c.cfg.Prefixes {
		parts = append(parts, "projects:"+p)
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

// syncIncremental fetches every change updated since the last sync.
func (c *Collector) syncIncremental(ctx context.Context) (int, error) {
	since, err := c.s.State(ctx, "incremental_since")
	if err != nil {
		return 0, err
	}
	cycleStart := time.Now()
	if since == "" {
		// First run: the backfill covers the past, incremental syncs cover
		// everything updated from now on, including during the backfill.
		return 0, c.s.SetState(ctx, "incremental_since", strconv.FormatInt(cycleStart.Unix(), 10))
	}
	sinceUnix, err := strconv.ParseInt(since, 10, 64)
	if err != nil {
		return 0, err
	}
	// Overlap a little: saving a change twice is harmless.
	after := time.Unix(sinceUnix, 0).Add(-5 * time.Minute)
	query := fmt.Sprintf(`%s after:"%s"`, c.prefixQuery(), gerrit.FormatTime(after))
	total := 0
	for start := 0; ; start += c.cfg.PageSize {
		page, err := c.g.QueryChanges(ctx, query, start, c.cfg.PageSize)
		if err != nil {
			return total, err
		}
		if len(page) > 0 {
			if err := c.s.SaveChanges(ctx, page, "", ""); err != nil {
				return total, err
			}
		}
		total += len(page)
		if len(page) == 0 || !page[len(page)-1].MoreChanges {
			break
		}
	}
	if total > 0 {
		c.log.Info("incremental sync", "changes", total)
	}
	return total, c.s.SetState(ctx, "incremental_since", strconv.FormatInt(cycleStart.Unix(), 10))
}

// backfill fetches the history of projects not fully collected yet, newest
// first, within the cycle's time budget. It pages with a "before:" cursor:
// changes updated meanwhile leave the window and are caught by incremental
// syncs, so nothing is skipped.
func (c *Collector) backfill(ctx context.Context) (saved int, done bool, err error) {
	projects, err := c.s.ProjectNames(ctx)
	if err != nil {
		return 0, false, err
	}
	deadline := time.Now().Add(c.cfg.BackfillBudget)
	pending := 0
	for _, p := range projects {
		state, err := c.s.State(ctx, "backfill:"+p)
		if err != nil {
			return saved, false, err
		}
		if state == "done" {
			continue
		}
		pending++
		if time.Now().After(deadline) {
			continue
		}
		n, finished, err := c.backfillProject(ctx, p, state, deadline)
		saved += n
		if err != nil {
			return saved, false, fmt.Errorf("%s: %w", p, err)
		}
		if finished {
			pending--
		}
	}
	if pending > 0 {
		c.log.Info("backfill in progress", "projects_left", pending, "changes_saved", saved)
	}
	return saved, pending == 0, nil
}

// Backfill state: "" (not started), "<unix>:<skip>" (cursor) or "done".
func (c *Collector) backfillProject(ctx context.Context, project, state string, deadline time.Time) (int, bool, error) {
	var cursor int64
	var skip int
	if state != "" {
		cur, sk, _ := strings.Cut(state, ":")
		cursor, _ = strconv.ParseInt(cur, 10, 64)
		skip, _ = strconv.Atoi(sk)
	}
	saved := 0
	for time.Now().Before(deadline) {
		query := fmt.Sprintf(`project:"%s"`, project)
		if cursor > 0 {
			query += fmt.Sprintf(` before:"%s"`, gerrit.FormatTime(time.Unix(cursor, 0)))
		}
		page, err := c.g.QueryChanges(ctx, query, skip, c.cfg.PageSize)
		if err != nil {
			return saved, false, err
		}
		if len(page) == 0 || !page[len(page)-1].MoreChanges {
			if err := c.s.SaveChanges(ctx, page, "backfill:"+project, "done"); err != nil {
				return saved, false, err
			}
			c.log.Info("project backfilled", "project", project)
			return saved + len(page), true, nil
		}
		// "before:" is inclusive and has a one-second resolution: continue
		// from the oldest timestamp of the page, and skip what was already
		// seen at that exact second if the page did not move forward.
		oldest := page[len(page)-1].Updated.Unix()
		if oldest == cursor {
			skip += len(page)
		} else {
			cursor, skip = oldest, 0
			for i := len(page) - 1; i >= 0 && page[i].Updated.Unix() == oldest; i-- {
				skip++
			}
		}
		next := fmt.Sprintf("%d:%d", cursor, skip)
		if err := c.s.SaveChanges(ctx, page, "backfill:"+project, next); err != nil {
			return saved, false, err
		}
		saved += len(page)
		// Large projects (nova, cinder...) take a while: show signs of life.
		if saved%(10*c.cfg.PageSize) == 0 {
			c.log.Info("backfilling", "project", project, "changes", saved,
				"reached", time.Unix(cursor, 0).UTC().Format("2006-01-02"))
		}
	}
	return saved, false, nil
}

// defaultData loads default_data.json and reports whether it differs from
// the one the current events were built with.
func (c *Collector) defaultData(ctx context.Context) (*affiliation.Resolver, string, bool, error) {
	b, err := c.readDefaultData(ctx)
	if err != nil {
		return nil, "", false, err
	}
	d, err := affiliation.Parse(b)
	if err != nil {
		return nil, "", false, err
	}
	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:])
	prev, err := c.s.State(ctx, "default_data_sha256")
	if err != nil {
		return nil, "", false, err
	}
	if prev != hash {
		c.log.Info("default data loaded", "users", len(d.Users), "companies", len(d.Companies), "releases", len(d.Releases))
	}
	return affiliation.NewResolver(d), hash, prev != hash, nil
}

func (c *Collector) readDefaultData(ctx context.Context) ([]byte, error) {
	src := c.cfg.DefaultData
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		return os.ReadFile(strings.TrimPrefix(src, "file://"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", src, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}
