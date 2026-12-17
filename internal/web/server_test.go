package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stackinsight/internal/metrics"
	"stackinsight/internal/store"
)

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Now().UTC()
	for i, e := range []struct{ kind, person, name, company, project string }{
		{"commit", "p:1", "Ann <script>", "Red Hat", "openstack/nova"},
		{"commit", "a:2", "Bob", "OVH", "x/tool"},
		{"review", "a:2", "Bob", "OVH", "openstack/nova"},
	} {
		ns := strings.SplitN(e.project, "/", 2)[0]
		if _, err := s.DB.Exec(`INSERT INTO events (kind, date, release, project, namespace, branch,
			person_key, person_name, company, change, value, loc, ttm) VALUES (?, ?, 'Current', ?, ?, 'master', ?, ?, ?, ?, 2, 10, 3 * 86400)`,
			e.kind, now.Add(-time.Duration(i)*time.Hour).Unix(), e.project, ns, e.person, e.name, e.company, i); err != nil {
			t.Fatal(err)
		}
	}
	s.DB.Exec(`INSERT INTO releases (name, end_date) VALUES ('Current', ?), ('Old', 0)`, now.AddDate(0, 3, 0).Unix())
	s.DB.Exec(`INSERT INTO people (id, name) VALUES (1, 'Ann')`)
	s.DB.Exec(`INSERT INTO changes (number, project, branch, change_id, subject, status, owner_id, created, updated,
		insertions, deletions) VALUES (0, 'openstack/nova', 'master', 'I0', 'Fix <the> bug', 'MERGED', 1, 0, 0, 1, 1)`)
	s.DB.Exec(`INSERT INTO persons (person_key, name, emails, company, events) VALUES
		('p:1', 'Ann <script>', 'ann@redhat.com ann@gmail.com', 'Red Hat', 1),
		('a:2', 'Bob', 'bob@ovh.net', 'OVH', 2),
		('a:3', 'Annabel', 'annabel@example.com', 'IBM', 9)`)
	s.DB.Exec(`INSERT INTO stints (person_id, seq, company, end_date) VALUES (1, 0, 'IBM', 1500000000), (1, 1, 'Red Hat', NULL)`)

	srv, err := New(metrics.New(s.DB))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

func get(t *testing.T, url string) (int, string, http.Header) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestIndex(t *testing.T) {
	ts := newServer(t)
	code, body, h := get(t, ts.URL+"/")
	if code != 200 {
		t.Fatalf("GET / = %d: %s", code, body)
	}
	for _, want := range []string{"OpenStack contributions", "Red Hat", "OVH", "openstack/nova", "chart-data",
		`value="Current" checked>`, `<span id="releases-summary">Current</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / does not contain %q", want)
		}
	}
	if strings.Contains(body, "Ann <script>") {
		t.Error("person name not escaped")
	}
	if !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Error("missing CSP")
	}

	// Filtered views: company, person, metric.
	_, body, _ = get(t, ts.URL+"/?company=OVH&metric=reviews")
	if !strings.Contains(body, "company: OVH") || !strings.Contains(body, "<h1>OVH</h1>") {
		t.Error("company filter not shown")
	}
	if !strings.Contains(body, ">+%</th>") || !strings.Contains(body, `card wide`) {
		t.Error("review vote breakdown not shown")
	}
	if _, body, _ = get(t, ts.URL+"/"); strings.Contains(body, ">+%</th>") || !strings.Contains(body, "% of total") {
		t.Error("vote breakdown shown outside review metrics")
	}
	_, body, _ = get(t, ts.URL+"/?person=p:1&release=all")
	if !strings.Contains(body, "person: Ann") || !strings.Contains(body, `id="person-q" type="search" name="q" value="Ann &lt;script&gt;"`) {
		t.Error("person filter not shown")
	}
	if !strings.Contains(body, `href="https://review.opendev.org/c/openstack/nova/&#43;/0"`) ||
		!strings.Contains(body, "Fix &lt;the&gt; bug") {
		t.Error("person view: no link to the change")
	}
	// Links keep the other filters.
	if !strings.Contains(body, "release=all") {
		t.Error("links lose the release filter")
	}
	if _, body, _ = get(t, ts.URL+"/"); strings.Contains(body, "review.opendev.org/c/") {
		t.Error("unfiltered view lists changes")
	}
	// Time to merge: durations, and change counts instead of shares.
	_, body, _ = get(t, ts.URL+"/?metric=ttm")
	if !strings.Contains(body, "3.0 d") || !strings.Contains(body, ">Changes</th>") ||
		strings.Contains(body, "% of total") || !strings.Contains(body, `"unit":"duration"`) {
		t.Error("time to merge not shown as durations with change counts")
	}
	code, _, _ = get(t, ts.URL+"/?from=not-a-date")
	if code != 400 {
		t.Errorf("bad date: %d", code)
	}
	code, body, _ = get(t, ts.URL+"/?company=Nobody")
	if code != 200 || !strings.Contains(body, "No activity matches") {
		t.Errorf("empty result: %d", code)
	}
}

func TestMultipleReleases(t *testing.T) {
	ts := newServer(t)
	// Two releases: both checked, both filtered on.
	_, body, _ := get(t, ts.URL+"/?release=Current&release=Old")
	for _, want := range []string{`value="Current" checked>`, // "Old" has no events: not listed
		`<span id="releases-summary">Current, Old</span>`, `<input type="hidden" name="release" value="" disabled>`} {
		if !strings.Contains(body, want) {
			t.Errorf("two releases: missing %q", want)
		}
	}
	_, body, _ = get(t, ts.URL+"/api/v1/summary?release=Current&release=Old&release=Current")
	if !strings.Contains(body, `"release":["Current","Old"]`) || !strings.Contains(body, `"value":2`) {
		t.Errorf("two releases summary: %s", body)
	}
	// Only "Old": no commit in it.
	_, body, _ = get(t, ts.URL+"/api/v1/summary?release=Old")
	if !strings.Contains(body, `"value":0`) {
		t.Errorf("Old summary: %s", body)
	}
	// An empty release value (no box checked) means every release.
	_, body, _ = get(t, ts.URL+"/?release=")
	if !strings.Contains(body, `<span id="releases-summary">All releases</span>`) || strings.Contains(body, `" checked>`) {
		t.Error("empty release: not all releases")
	}
}

func TestPeopleSearch(t *testing.T) {
	ts := newServer(t)
	// By name: substring, case-insensitive, prefix matches first.
	_, body, _ := get(t, ts.URL+"/api/v1/people?q=ANN")
	var res struct {
		People []metrics.Person `json:"people"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err, body)
	}
	if len(res.People) != 2 || res.People[0].Key != "a:3" || res.People[1].Key != "p:1" || res.People[0].Email != "" {
		t.Errorf("by name: %+v", res.People)
	}
	// By email: the matching address is returned.
	_, body, _ = get(t, ts.URL+"/api/v1/people?q=ann@gmail")
	res.People = nil
	json.Unmarshal([]byte(body), &res)
	if len(res.People) != 1 || res.People[0].Key != "p:1" || res.People[0].Email != "ann@gmail.com" {
		t.Errorf("by email: %+v", res.People)
	}
	// LIKE wildcards are literal.
	_, body, _ = get(t, ts.URL+"/api/v1/people?q=%25")
	if !strings.Contains(body, `"people":[]`) {
		t.Errorf("wildcard: %s", body)
	}
	// HTML suggestions keep the other filters and escape names.
	_, body, _ = get(t, ts.URL+"/people?q=bob@ovh&release=Current&metric=reviews")
	if !strings.Contains(body, "metric=reviews") || !strings.Contains(body, "person=a%3A2") ||
		!strings.Contains(body, "release=Current") || strings.Contains(body, "q=bob@ovh") || !strings.Contains(body, "bob@ovh.net") {
		t.Errorf("suggestions: %s", body)
	}
	_, body, _ = get(t, ts.URL+"/people?q=ann")
	if strings.Contains(body, "<script>") {
		t.Error("suggestion not escaped")
	}
	if strings.Contains(body, "ann@") {
		t.Error("emails shown for a name match")
	}
	_, body, _ = get(t, ts.URL+"/people?q=zzz")
	if !strings.Contains(body, "No one matches") {
		t.Errorf("no match: %s", body)
	}
}

func TestAPI(t *testing.T) {
	ts := newServer(t)
	_, body, _ := get(t, ts.URL+"/api/v1/top?by=company&metric=commits")
	var top struct {
		Rows []metrics.Row `json:"rows"`
	}
	if err := json.Unmarshal([]byte(body), &top); err != nil {
		t.Fatal(err, body)
	}
	if len(top.Rows) != 2 {
		t.Errorf("top companies: %+v", top.Rows)
	}

	_, body, _ = get(t, ts.URL+"/api/v1/summary?metric=reviews")
	if !strings.Contains(body, `"value":1`) {
		t.Errorf("summary: %s", body)
	}
	_, body, _ = get(t, ts.URL+"/api/v1/timeline?bucket=day&release=all")
	if !strings.Contains(body, `"points":[{`) {
		t.Errorf("timeline: %s", body)
	}
	_, body, _ = get(t, ts.URL+"/api/v1/changes?person=a:2&metric=reviews")
	if !strings.Contains(body, `"changes":[{"number":2,"project":"openstack/nova","subject":"",`) {
		t.Errorf("changes: %s", body)
	}
	code, _, _ := get(t, ts.URL+"/api/v1/top?by=nonsense")
	if code != 400 {
		t.Errorf("bad grouping: %d", code)
	}
}

func TestAffiliationsAndStatic(t *testing.T) {
	ts := newServer(t)
	code, body, _ := get(t, ts.URL+"/affiliations")
	if code != 200 || !strings.Contains(body, "IBM") || !strings.Contains(body, "person=p%3a1") {
		t.Errorf("affiliations: %d\n%s", code, body[strings.Index(body, "<tbody>"):])
	}
	for _, p := range []string{"/static/app.css", "/static/app.js", "/static/vendor/htmx.min.js", "/static/vendor/echarts.min.js", "/healthz"} {
		if code, _, _ := get(t, ts.URL+p); code != 200 {
			t.Errorf("GET %s = %d", p, code)
		}
	}
	if code, _, _ := get(t, ts.URL+"/nope"); code != 404 {
		t.Errorf("GET /nope = %d", code)
	}
}
