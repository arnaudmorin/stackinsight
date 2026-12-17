package metrics

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stackinsight/internal/store"
)

// newDB creates a store with hand-written events.
func newDB(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	day := func(d string) int64 {
		tm, _ := time.Parse("2006-01-02", d)
		return tm.Unix()
	}
	evs := []struct {
		kind, date, release, project, person, name, company string
		value, loc                                          int
	}{
		{"commit", "2025-01-10", "Epoxy", "openstack/nova", "p:1", "Ann", "Red Hat", 0, 100},
		{"commit", "2025-01-20", "Epoxy", "openstack/nova", "p:1", "Ann", "Red Hat", 0, 50},
		{"commit", "2025-02-05", "Epoxy", "x/tool", "a:2", "Bob", "OVH", 0, 10},
		{"review", "2025-02-06", "Epoxy", "openstack/nova", "a:2", "Bob", "OVH", 2, 0},
		{"review", "2025-02-07", "Epoxy", "openstack/nova", "a:2", "Bob", "OVH", 1, 0},
		{"review", "2025-02-08", "Epoxy", "openstack/nova", "p:1", "Ann", "Red Hat", -2, 0},
		{"commit", "2025-05-01", "Flamingo", "openstack/nova", "a:2", "Bob", "OVH", 0, 5},
	}
	for _, e := range evs {
		ns := "openstack"
		if e.project == "x/tool" {
			ns = "x"
		}
		if _, err := s.DB.Exec(`INSERT INTO events (kind, date, release, project, namespace, branch,
			person_key, person_name, company, change, value, loc) VALUES (?, ?, ?, ?, ?, 'master', ?, ?, ?, 1, ?, ?)`,
			e.kind, day(e.date), e.release, e.project, ns, e.person, e.name, e.company, e.value, e.loc); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []struct {
		name string
		end  string
	}{{"Epoxy", "2025-04-02"}, {"Flamingo", "2025-10-01"}, {"Empty", "2026-04-01"}} {
		if _, err := s.DB.Exec(`INSERT INTO releases (name, end_date) VALUES (?, ?)`, r.name, day(r.end)); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestTop(t *testing.T) {
	e := New(newDB(t).DB)
	ctx := context.Background()

	rows, err := e.Top(ctx, Filter{Metric: "commits", Releases: []string{"Epoxy"}}, ByCompany, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Name != "Red Hat" || rows[0].Value != 2 || rows[1].Value != 1 {
		t.Errorf("commits by company: %+v", rows)
	}

	rows, _ = e.Top(ctx, Filter{Metric: "loc"}, ByPerson, 10)
	if rows[0].Key != "p:1" || rows[0].Name != "Ann" || rows[0].Value != 150 || rows[1].Value != 15 {
		t.Errorf("loc by person: %+v", rows)
	}

	rows, _ = e.Top(ctx, Filter{Metric: "reviews"}, ByPerson, 10)
	if v := rows[0].Votes; rows[0].Key != "a:2" || v == nil || *v != (Votes{P1: 1, P2: 1}) || v.Positive() != 100 {
		t.Errorf("review votes: %+v", rows[0])
	}
	if v := rows[1].Votes; *v != (Votes{M2: 1}) || v.Positive() != 0 {
		t.Errorf("review votes: %+v", rows[1])
	}

	if rows, _ = e.Top(ctx, Filter{Metric: "reviews"}, ByProject, 10); rows[0].Votes != nil {
		t.Errorf("project votes without a person: %+v", rows[0])
	}
	rows, _ = e.Top(ctx, Filter{Metric: "reviews", Person: "a:2"}, ByProject, 10)
	if len(rows) != 1 || rows[0].Votes == nil || *rows[0].Votes != (Votes{P1: 1, P2: 1}) {
		t.Errorf("project votes for a person: %+v", rows)
	}

	rows, _ = e.Top(ctx, Filter{Metric: "core_reviews"}, ByPerson, 10)
	if len(rows) != 2 || rows[0].Value != 1 || rows[1].Value != 1 {
		t.Errorf("core reviews (±2 only): %+v", rows)
	}

	rows, _ = e.Top(ctx, Filter{Metric: "commits", Namespace: "x"}, ByProject, 0)
	if len(rows) != 1 || rows[0].Key != "x/tool" {
		t.Errorf("namespace filter: %+v", rows)
	}

	if _, err := e.Top(ctx, Filter{}, "nope", 1); err == nil {
		t.Error("unknown grouping accepted")
	}
}

func TestSummaryTimelineReleases(t *testing.T) {
	e := New(newDB(t).DB)
	ctx := context.Background()

	s, err := e.Summary(ctx, Filter{Metric: "reviews", Company: "OVH"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Value != 2 || s.People != 1 || s.Companies != 1 || s.Projects != 1 {
		t.Errorf("summary: %+v", s)
	}

	tl, err := e.Timeline(ctx, Filter{Metric: "commits"}, "month")
	if err != nil {
		t.Fatal(err)
	}
	// Empty months are filled with zeros so bars stay evenly spaced.
	want := []Point{{"2025-01", 2}, {"2025-02", 1}, {"2025-03", 0}, {"2025-04", 0}, {"2025-05", 1}}
	if len(tl) != len(want) {
		t.Fatalf("timeline: %+v", tl)
	}
	for i := range want {
		if tl[i] != want[i] {
			t.Errorf("timeline[%d] = %+v, want %+v", i, tl[i], want[i])
		}
	}

	rels, err := e.Releases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 2 || rels[0].Name != "Flamingo" {
		t.Errorf("releases with events, most recent first: %+v", rels)
	}

	from, _ := time.Parse("2006-01-02", "2025-02-01")
	s, _ = e.Summary(ctx, Filter{Metric: "commits", From: from})
	if s.Value != 2 {
		t.Errorf("date filter: %+v", s)
	}
	if name := e.PersonName(ctx, "a:2"); name != "Bob" {
		t.Errorf("PersonName = %q", name)
	}
}

func TestTimeToMerge(t *testing.T) {
	s := newDB(t)
	// Ann's commits took 1 h and 3 h, Bob's 10 h (Epoxy) and 20 h (Flamingo).
	for loc, hours := range map[int]int{100: 1, 50: 3, 10: 10, 5: 20} {
		if _, err := s.DB.Exec(`UPDATE events SET ttm = ? WHERE kind = 'commit' AND loc = ?`, hours*3600, loc); err != nil {
			t.Fatal(err)
		}
	}
	e := New(s.DB)
	ctx := context.Background()

	if m := MetricByID("ttm"); !m.Median || m.Unit != "duration" {
		t.Fatalf("ttm metric: %+v", m)
	}
	h := func(hours float64) int64 { return int64(hours * 3600) }

	// Even count: the mean of the two middle values; odd: the middle one.
	for _, c := range []struct {
		f    Filter
		want int64
	}{
		{Filter{Metric: "ttm"}, h(6.5)},
		{Filter{Metric: "ttm", Releases: []string{"Epoxy"}}, h(3)},
		{Filter{Metric: "ttm", Company: "Nobody"}, 0},
	} {
		sum, err := e.Summary(ctx, c.f)
		if err != nil {
			t.Fatal(err)
		}
		if sum.Value != c.want {
			t.Errorf("median ttm for %+v = %d, want %d", c.f, sum.Value, c.want)
		}
	}

	// Fastest first.
	rows, err := e.Top(ctx, Filter{Metric: "ttm"}, ByPerson, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Key != "p:1" || rows[0].Value != h(2) || rows[0].Count != 2 ||
		rows[1].Value != h(15) || rows[1].Count != 2 || rows[0].Votes != nil {
		t.Errorf("ttm by person: %+v", rows)
	}
	rows, _ = e.Top(ctx, Filter{Metric: "ttm", Releases: []string{"Epoxy"}}, ByProject, 10)
	if len(rows) != 2 || rows[0].Key != "openstack/nova" || rows[0].Value != h(2) || rows[1].Value != h(10) {
		t.Errorf("ttm by project: %+v", rows)
	}

	tl, err := e.Timeline(ctx, Filter{Metric: "ttm"}, "month")
	if err != nil {
		t.Fatal(err)
	}
	if tl[0] != (Point{"2025-01", h(2)}) || tl[1] != (Point{"2025-02", h(10)}) || tl[len(tl)-1] != (Point{"2025-05", h(20)}) {
		t.Errorf("ttm timeline: %+v", tl)
	}

	changes, err := e.Changes(ctx, Filter{Metric: "ttm", Person: "p:1"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Value != h(2) {
		t.Errorf("ttm changes: %+v", changes)
	}
}

func TestCacheInvalidation(t *testing.T) {
	st := newDB(t)
	e := New(st.DB)
	ctx := context.Background()
	st.SetState(ctx, "data_version", "1")

	s1, _ := e.Summary(ctx, Filter{Metric: "commits"})
	st.DB.Exec(`DELETE FROM events WHERE kind = 'commit' AND person_key = 'a:2'`)
	s2, _ := e.Summary(ctx, Filter{Metric: "commits"})
	if s1 != s2 {
		t.Errorf("cache not used: %+v then %+v", s1, s2)
	}

	st.SetState(ctx, "data_version", "2")
	e.mu.Lock()
	e.checked = time.Time{} // skip the 10s version check delay
	e.mu.Unlock()
	s3, _ := e.Summary(ctx, Filter{Metric: "commits"})
	if s3.Value != 2 {
		t.Errorf("cache not invalidated by a new data version: %+v", s3)
	}
}

// bucketOf must label every day exactly like SQLite's strftime.
func TestBucketOfMatchesSQLite(t *testing.T) {
	db := newDB(t).DB
	start := time.Date(2023, 12, 20, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3*366; i++ {
		d := start.AddDate(0, 0, i)
		for bucket, format := range map[string]string{"day": "%Y-%m-%d", "week": "%Y-W%W", "month": "%Y-%m"} {
			var want string
			if err := db.QueryRow(`SELECT strftime(?, ?, 'unixepoch')`, format, d.Unix()).Scan(&want); err != nil {
				t.Fatal(err)
			}
			if got := bucketOf(d, bucket); got != want {
				t.Fatalf("bucketOf(%s, %s) = %q, SQLite says %q", d.Format("2006-01-02"), bucket, got, want)
			}
		}
	}
}

func TestFillGaps(t *testing.T) {
	got := fillGaps([]Point{{"2024-11", 3}, {"2025-02", 1}}, "month")
	want := []Point{{"2024-11", 3}, {"2024-12", 0}, {"2025-01", 0}, {"2025-02", 1}}
	if len(got) != len(want) {
		t.Fatalf("months: %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("months[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}

	// Across a year boundary, with SQLite's %W numbering: Mon 30 and Tue
	// 31 Dec 2024 form 2024-W53, Jan 1-5 2025 precede the first Monday
	// (2025-W00).
	got = fillGaps([]Point{{"2024-W51", 1}, {"2025-W02", 2}}, "week")
	var labels []string
	for _, p := range got {
		labels = append(labels, p.Bucket)
	}
	if strings.Join(labels, " ") != "2024-W51 2024-W52 2024-W53 2025-W00 2025-W01 2025-W02" {
		t.Errorf("weeks: %v", labels)
	}
	if got[0].Value != 1 || got[len(got)-1].Value != 2 || got[1].Value != 0 {
		t.Errorf("week values: %+v", got)
	}

	got = fillGaps([]Point{{"2025-02-27", 1}, {"2025-03-02", 1}}, "day")
	if len(got) != 4 || got[2].Bucket != "2025-03-01" {
		t.Errorf("days: %+v", got)
	}
}
