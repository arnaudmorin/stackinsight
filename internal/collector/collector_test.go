package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"stackinsight/internal/gerrit"
	"stackinsight/internal/store"
)

// fakeGerrit implements the subset of the REST API the collector uses,
// with Gerrit's semantics: results sorted by updated (desc), then number
// (desc); before:/after: inclusive at one-second resolution; S= offset.
type fakeGerrit struct {
	mu       sync.Mutex
	changes  map[int]*gerrit.Change
	projects []string
	requests int
	// onRequest runs before each change query (to simulate concurrent updates).
	onRequest func(n int)
}

var (
	reProject  = regexp.MustCompile(`(?:^|\s)project:"?([^"\s)]+)"?`)
	rePrefixes = regexp.MustCompile(`projects:([^\s)]+)`)
	reBefore   = regexp.MustCompile(`before:"([^"]+)"`)
	reAfter    = regexp.MustCompile(`after:"([^"]+)"`)
)

func (f *fakeGerrit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Write([]byte(")]}'\n"))
	if r.URL.Path == "/projects/" {
		out := map[string]gerrit.Project{}
		for _, p := range f.projects {
			if strings.HasPrefix(p, r.URL.Query().Get("p")) {
				out[p] = gerrit.Project{State: "ACTIVE"}
			}
		}
		json.NewEncoder(w).Encode(out)
		return
	}
	f.requests++
	if f.onRequest != nil {
		f.mu.Unlock()
		f.onRequest(f.requests)
		f.mu.Lock()
	}
	q := r.URL.Query().Get("q")
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	start, _ := strconv.Atoi(r.URL.Query().Get("S"))
	parse := func(re *regexp.Regexp) int64 {
		m := re.FindStringSubmatch(q)
		if m == nil {
			return 0
		}
		t, _ := time.Parse("2006-01-02 15:04:05", m[1])
		return t.Unix()
	}
	before, after := parse(reBefore), parse(reAfter)
	var prefixes []string
	for _, m := range rePrefixes.FindAllStringSubmatch(q, -1) {
		prefixes = append(prefixes, m[1])
	}
	project := ""
	if m := reProject.FindStringSubmatch(q); m != nil {
		project = m[1]
	}

	var matched []*gerrit.Change
	for _, c := range f.changes {
		u := c.Updated.Unix()
		if project != "" && c.Project != project ||
			before != 0 && u > before || after != 0 && u < after {
			continue
		}
		if len(prefixes) > 0 {
			ok := false
			for _, p := range prefixes {
				ok = ok || strings.HasPrefix(c.Project, p)
			}
			if !ok {
				continue
			}
		}
		matched = append(matched, c)
	}
	sort.Slice(matched, func(i, j int) bool {
		if !matched[i].Updated.Equal(matched[j].Updated.Time) {
			return matched[i].Updated.After(matched[j].Updated.Time)
		}
		return matched[i].Number > matched[j].Number
	})
	var page []gerrit.Change
	for i := start; i < len(matched) && len(page) < n; i++ {
		c := *matched[i]
		c.MoreChanges = false
		page = append(page, c)
	}
	if len(page) > 0 && start+len(page) < len(matched) {
		page[len(page)-1].MoreChanges = true
	}
	json.NewEncoder(w).Encode(page)
}

func change(number int, project string, updated time.Time) *gerrit.Change {
	ts := gerrit.Timestamp{Time: updated}
	return &gerrit.Change{
		Number: number, Project: project, Branch: "master", Status: "MERGED",
		Created: ts, Updated: ts, Submitted: ts, Insertions: 1,
		Owner:           gerrit.Account{ID: 1000 + number%7, Username: fmt.Sprintf("dev%d", number%7), Email: fmt.Sprintf("dev%d@example.com", number%7)},
		CurrentRevision: "rev",
		Revisions: map[string]gerrit.Revision{"rev": {
			Number: 1, Created: ts, Uploader: gerrit.Account{ID: 1000 + number%7},
			Commit: &gerrit.Commit{Author: gerrit.GitPerson{Name: "x", Email: fmt.Sprintf("dev%d@example.com", number%7)}},
		}},
	}
}

func newCollector(t *testing.T, f *fakeGerrit) (*Collector, *store.Store) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	dd := filepath.Join(dir, "default_data.json")
	os.WriteFile(dd, []byte(`{"users": [], "companies": [{"company_name": "Example", "domains": ["example.com"]}],
		"releases": [{"release_name": "R1", "end_date": "2030-Jan-01"}]}`), 0o644)
	g := gerrit.NewClient(srv.URL, "test", 2)
	g.MaxRetries = 0
	c := New(Config{Prefixes: []string{"openstack/", "x/"}, DefaultData: dd, PageSize: 50,
		BackfillBudget: time.Minute}, g, s)
	return c, s
}

func countChanges(t *testing.T, s *store.Store) int {
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM changes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestBackfillPaginationAndIncremental(t *testing.T) {
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	f := &fakeGerrit{changes: map[int]*gerrit.Change{}, projects: []string{"openstack/nova", "x/tool"}}
	// 250 nova changes; 120 of them share the same second, which forces
	// the "skip" path of the cursor. Plus a few x/ changes and a project
	// outside the prefixes that must be ignored.
	for i := 1; i <= 250; i++ {
		updated := base.Add(time.Duration(i) * time.Minute)
		if i > 60 && i <= 180 {
			updated = base.Add(time.Hour * 5)
		}
		f.changes[i] = change(i, "openstack/nova", updated)
	}
	for i := 251; i <= 260; i++ {
		f.changes[i] = change(i, "x/tool", base.Add(time.Duration(i)*time.Second))
	}
	f.changes[999] = change(999, "starlingx/config", base)

	// During the backfill, change 5 (old) gets updated: it leaves the
	// backfill window and must be caught by the next incremental sync.
	f.onRequest = func(n int) {
		if n == 3 {
			f.mu.Lock()
			f.changes[5].Updated = gerrit.Timestamp{Time: time.Now().UTC().Add(time.Second)}
			f.changes[5].Status = "ABANDONED"
			f.mu.Unlock()
		}
	}

	c, s := newCollector(t, f)
	ctx := context.Background()
	if err := c.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// Change 5 left the backfill window when it was updated: it is caught
	// by the incremental sync of the next cycle, not by the backfill.
	if got := countChanges(t, s); got != 259 {
		t.Fatalf("after backfill: %d changes, want 259", got)
	}
	for _, p := range []string{"openstack/nova", "x/tool"} {
		if st, _ := s.State(ctx, "backfill:"+p); st != "done" {
			t.Errorf("backfill state of %s = %q", p, st)
		}
	}

	// New activity after the backfill: a new change and an update.
	f.mu.Lock()
	f.onRequest = nil
	f.changes[300] = change(300, "x/tool", time.Now().UTC().Add(2*time.Second))
	f.mu.Unlock()
	if err := c.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := countChanges(t, s); got != 261 {
		t.Errorf("after incremental: %d changes, want 261", got)
	}
	var status string
	s.DB.QueryRow(`SELECT status FROM changes WHERE number = 5`).Scan(&status)
	if status != "ABANDONED" {
		t.Errorf("change updated during the backfill: status %q, want ABANDONED", status)
	}
	var outside int
	s.DB.QueryRow(`SELECT COUNT(*) FROM changes WHERE project NOT LIKE 'openstack/%' AND project NOT LIKE 'x/%'`).Scan(&outside)
	if outside != 0 {
		t.Errorf("%d changes outside the prefixes", outside)
	}
	var events int
	s.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'commit' AND company = 'Example'`).Scan(&events)
	if events != 260 { // 261 changes, one abandoned
		t.Errorf("commit events = %d, want 260", events)
	}
}

func TestBackfillResumesAfterInterruption(t *testing.T) {
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	f := &fakeGerrit{changes: map[int]*gerrit.Change{}, projects: []string{"openstack/nova"}}
	for i := 1; i <= 200; i++ {
		f.changes[i] = change(i, "openstack/nova", base.Add(time.Duration(i)*time.Minute))
	}
	c, s := newCollector(t, f)
	ctx := context.Background()

	// Fail the third change query: the cycle errors out mid-backfill.
	failing := true
	f.onRequest = func(n int) {}
	srvErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing && strings.Contains(r.URL.RawQuery, "before") {
			http.Error(w, "boom", http.StatusBadRequest)
			return
		}
		f.ServeHTTP(w, r)
	}))
	defer srvErr.Close()
	c.g = gerrit.NewClient(srvErr.URL, "test", 1)
	c.g.MaxRetries = 0

	if err := c.RunOnce(ctx); err == nil {
		t.Fatal("expected the cycle to fail")
	}
	partial := countChanges(t, s)
	if partial != 50 {
		t.Fatalf("partial backfill saved %d changes, want the first page (50)", partial)
	}
	failing = false
	if err := c.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := countChanges(t, s); got != 200 {
		t.Errorf("after resume: %d changes, want 200", got)
	}
}

// Changes already stored but events never built (e.g. the collector was
// restarted during its first cycle): events must be built before the
// backfill, even if the backfill then fails or takes the whole cycle.
func TestEventsBuiltBeforeBackfill(t *testing.T) {
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	f := &fakeGerrit{changes: map[int]*gerrit.Change{}, projects: []string{"openstack/nova"}}
	for i := 1; i <= 30; i++ {
		f.changes[i] = change(i, "openstack/nova", base.Add(time.Duration(i)*time.Minute))
	}
	c, s := newCollector(t, f)
	ctx := context.Background()
	// Simulate a previous run: changes stored, incremental watermark set,
	// backfill unfinished, no events yet.
	var stored []gerrit.Change
	for i := 1; i <= 10; i++ {
		stored = append(stored, *f.changes[i])
	}
	if err := s.SaveChanges(ctx, stored, "incremental_since", strconv.FormatInt(time.Now().Unix(), 10)); err != nil {
		t.Fatal(err)
	}

	// Every backfill query fails.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("q"), `project:"`) {
			http.Error(w, "boom", http.StatusBadRequest)
			return
		}
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c.g = gerrit.NewClient(srv.URL, "test", 1)
	c.g.MaxRetries = 0

	if err := c.RunOnce(ctx); err == nil {
		t.Fatal("expected the backfill to fail")
	}
	var n int
	s.DB.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'commit'`).Scan(&n)
	if n != 10 {
		t.Errorf("commit events after a failed backfill = %d, want 10 (built before the backfill)", n)
	}
	if h, _ := s.State(ctx, "default_data_sha256"); h == "" {
		t.Error("default data hash not recorded after a successful rebuild")
	}
}
