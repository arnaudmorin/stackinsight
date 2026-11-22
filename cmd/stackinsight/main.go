// Command stackinsight collects OpenStack contribution data from Gerrit and
// serves a dashboard over it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"stackinsight/internal/affiliation"
	"stackinsight/internal/collector"
	"stackinsight/internal/events"
	"stackinsight/internal/gerrit"
	"stackinsight/internal/metrics"
	"stackinsight/internal/store"
	"stackinsight/internal/web"
)

const (
	defaultGerrit      = "https://review.opendev.org"
	defaultDefaultData = "https://opendev.org/x/stackalytics/raw/branch/master/etc/default_data.json"
	userAgent          = "stackinsight (+https://opendev.org/x/stackalytics default_data consumer; contribution statistics)"
)

func env(name, def string) string {
	if v := os.Getenv("STACKINSIGHT_" + name); v != "" {
		return v
	}
	return def
}

func usage() {
	fmt.Fprintf(os.Stderr, `Usage: stackinsight <command> [flags]

Commands:
  collect      sync Gerrit and default data, rebuild events (loops unless -once)
  serve        serve the dashboard and the JSON API
  rebuild      rebuild the events table from the stored data
  backup       write a consistent copy of the database
  affiliation  show how an email is attributed: affiliation <email> [YYYY-MM-DD]

Every flag can also be set with an environment variable STACKINSIGHT_<NAME>,
e.g. STACKINSIGHT_DB=/data/stackinsight.db. Run "stackinsight <command> -h"
for the flags of a command.
`)
}

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "collect":
		err = collect(ctx, args)
	case "serve":
		err = serve(ctx, args)
	case "rebuild":
		err = rebuild(ctx, args)
	case "backup":
		err = backup(ctx, args)
	case "affiliation":
		err = affiliationCheck(ctx, args)
	case "-h", "--help", "help":
		usage()
		return
	default:
		usage()
		os.Exit(2)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		slog.Error(cmd+" failed", "error", err)
		os.Exit(1)
	}
}

type common struct {
	db, defaultData string
	robots          string
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.db, "db", env("DB", "stackinsight.db"), "SQLite database path (STACKINSIGHT_DB)")
	fs.StringVar(&c.defaultData, "default-data", env("DEFAULT_DATA", defaultDefaultData),
		"URL or path of Stackalytics' default_data.json (STACKINSIGHT_DEFAULT_DATA)")
	fs.StringVar(&c.robots, "robots", env("ROBOTS", "sf-project-io,openstack_lightbits"),
		"comma-separated Gerrit usernames always treated as CI robots (STACKINSIGHT_ROBOTS)")
}

func (c *common) eventOptions() events.Options {
	o := events.DefaultOptions
	for _, r := range strings.Split(c.robots, ",") {
		if r = strings.TrimSpace(r); r != "" {
			o.Robots = append(o.Robots, r)
		}
	}
	return o
}

func collect(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("collect", flag.ExitOnError)
	var c common
	c.register(fs)
	gerritURL := fs.String("gerrit", env("GERRIT", defaultGerrit), "Gerrit base URL (STACKINSIGHT_GERRIT)")
	prefixes := fs.String("prefixes", env("PREFIXES", "openstack/,x/"), "comma-separated project name prefixes (STACKINSIGHT_PREFIXES)")
	parallel := fs.Int("parallel", 2, "maximum concurrent Gerrit requests")
	pageSize := fs.Int("page-size", 100, "changes per Gerrit request")
	interval := fs.Duration("interval", mustDuration(env("INTERVAL", "10m")), "delay between cycles (STACKINSIGHT_INTERVAL)")
	budget := fs.Duration("backfill-budget", 30*time.Minute, "time spent on the backfill per cycle")
	once := fs.Bool("once", false, "run one cycle and exit")
	fs.Parse(args)

	s, err := store.Open(c.db)
	if err != nil {
		return err
	}
	defer s.Close()
	var pf []string
	for _, p := range strings.Split(*prefixes, ",") {
		if p = strings.TrimSpace(p); p != "" {
			pf = append(pf, p)
		}
	}
	col := collector.New(collector.Config{
		Prefixes:       pf,
		DefaultData:    c.defaultData,
		PageSize:       *pageSize,
		BackfillBudget: *budget,
		Interval:       *interval,
		Events:         c.eventOptions(),
		UserAgent:      userAgent,
	}, gerrit.NewClient(*gerritURL, userAgent, *parallel), s)
	slog.Info("collector starting", "db", c.db, "gerrit", *gerritURL, "prefixes", pf)
	if *once {
		return col.RunOnce(ctx)
	}
	return col.Run(ctx)
}

func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	db := fs.String("db", env("DB", "stackinsight.db"), "SQLite database path (STACKINSIGHT_DB)")
	listen := fs.String("listen", env("LISTEN", "127.0.0.1:8080"), "listen address (STACKINSIGHT_LISTEN)")
	fs.Parse(args)

	s, err := store.Open(*db)
	if err != nil {
		return err
	}
	defer s.Close()
	h, err := web.New(metrics.New(s.DB))
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              *listen,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      2 * time.Minute,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	slog.Info("serving", "listen", *listen, "db", *db)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func loadResolver(ctx context.Context, src string) (*affiliation.Resolver, error) {
	var b []byte
	var err error
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
		req.Header.Set("User-Agent", userAgent)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET %s: HTTP %d", src, resp.StatusCode)
		}
		if b, err = io.ReadAll(io.LimitReader(resp.Body, 64<<20)); err != nil {
			return nil, err
		}
	} else {
		b, err = os.ReadFile(strings.TrimPrefix(src, "file://"))
		if err != nil {
			return nil, err
		}
	}
	d, err := affiliation.Parse(b)
	if err != nil {
		return nil, err
	}
	return affiliation.NewResolver(d), nil
}

func rebuild(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("rebuild", flag.ExitOnError)
	var c common
	c.register(fs)
	fs.Parse(args)
	s, err := store.Open(c.db)
	if err != nil {
		return err
	}
	defer s.Close()
	r, err := loadResolver(ctx, c.defaultData)
	if err != nil {
		return err
	}
	stats, err := events.Rebuild(ctx, s, r, c.eventOptions())
	if err != nil {
		return err
	}
	slog.Info("events rebuilt", "events", stats.Events, "robots", stats.Robots, "took", stats.Duration.Round(time.Millisecond))
	return nil
}

func backup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	db := fs.String("db", env("DB", "stackinsight.db"), "SQLite database path (STACKINSIGHT_DB)")
	out := fs.String("out", "", "destination file (must not exist)")
	fs.Parse(args)
	if *out == "" {
		return errors.New("backup: -out is required")
	}
	s, err := store.Open(*db)
	if err != nil {
		return err
	}
	defer s.Close()
	// VACUUM INTO writes a consistent, compacted copy while readers and
	// the collector keep working.
	if _, err := s.DB.ExecContext(ctx, `VACUUM INTO ?`, *out); err != nil {
		return err
	}
	slog.Info("backup written", "out", *out)
	return nil
}

func affiliationCheck(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("affiliation", flag.ExitOnError)
	var c common
	c.register(fs)
	fs.Parse(args)
	if fs.NArg() < 1 {
		return errors.New("usage: stackinsight affiliation <email> [YYYY-MM-DD]")
	}
	at := time.Now()
	if fs.NArg() > 1 {
		t, err := time.Parse("2006-01-02", fs.Arg(1))
		if err != nil {
			return err
		}
		at = t
	}
	r, err := loadResolver(ctx, c.defaultData)
	if err != nil {
		return err
	}
	email := fs.Arg(0)
	p := r.PersonByEmail(email)
	company := r.CompanyAt(p, []string{email}, at)
	if p != nil {
		fmt.Printf("person:   %s (default_data profile #%d, emails %v)\n", p.Name, p.ID, p.Emails)
		for _, s := range p.Stints {
			end := "now"
			if !s.End.IsZero() {
				end = s.End.Format("2006-01-02")
			}
			fmt.Printf("  stint:  %-30s until %s\n", s.Company, end)
		}
		fmt.Println("rule:     the default_data profile decides")
	} else if c := r.CompanyByEmail(email); c != "" {
		fmt.Printf("person:   not in default_data\nrule:     email domain\n")
	} else {
		fmt.Printf("person:   not in default_data\nrule:     no known domain, independent\n")
	}
	fmt.Printf("company:  %s (on %s)\nrelease:  %s\n", company, at.Format("2006-01-02"), r.ReleaseAt(at))
	return nil
}

func mustDuration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad duration %q: %v\n", s, err)
		os.Exit(2)
	}
	return d
}
