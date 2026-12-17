package events

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stackinsight/internal/affiliation"
	"stackinsight/internal/gerrit"
	"stackinsight/internal/store"
)

func fixture(t *testing.T, name string) []gerrit.Change {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gerrit", name))
	if err != nil {
		t.Fatal(err)
	}
	var changes []gerrit.Change
	if err := json.Unmarshal(bytes.TrimPrefix(b, []byte(")]}'")), &changes); err != nil {
		t.Fatal(err)
	}
	return changes
}

const defaultData = `{
  "users": [
    {"user_name": "Dev08 Example", "emails": ["dev08@redhat.com"],
     "companies": [{"company_name": "Red Hat", "end_date": null}]}
  ],
  "companies": [
    {"company_name": "Red Hat", "domains": ["redhat.com"]},
    {"company_name": "Canonical", "domains": ["canonical.com"]}
  ],
  "releases": [
    {"release_name": "old", "end_date": "2020-Jan-01"},
    {"release_name": "2026.2 Hibiscus", "end_date": "2026-Sep-30"},
    {"release_name": "2027.1 Indri", "end_date": "2027-Mar-24"}
  ]
}`

func setup(t *testing.T) (*store.Store, *affiliation.Resolver) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ctx := context.Background()
	for _, f := range []string{"changes_merged.json", "changes_coauthor.json", "changes_abandoned_x.json"} {
		changes := fixture(t, f)
		if err := s.SaveChanges(ctx, changes, "", ""); err != nil {
			t.Fatal(err)
		}
		// Saving the same changes again must not duplicate anything.
		if err := s.SaveChanges(ctx, changes, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	d, err := affiliation.Parse([]byte(defaultData))
	if err != nil {
		t.Fatal(err)
	}
	return s, affiliation.NewResolver(d)
}

func count(t *testing.T, s *store.Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestRebuild(t *testing.T) {
	s, r := setup(t)
	ctx := context.Background()

	stats, err := Rebuild(ctx, s, r, Options{Robots: []string{"sf-project-io", "openstack_lightbits"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("events: %v, robots: %d", stats.Events, stats.Robots)

	// 3 merged changes; the co-authored one credits each author.
	merged := count(t, s, `SELECT COUNT(*) FROM changes WHERE status = 'MERGED'`)
	coauthored := count(t, s, `SELECT COUNT(DISTINCT change) FROM coauthors`)
	if merged != 3 || coauthored != 1 {
		t.Fatalf("merged=%d coauthored=%d", merged, coauthored)
	}
	commitChanges := count(t, s, `SELECT COUNT(DISTINCT change) FROM events WHERE kind = 'commit'`)
	commitEvents := count(t, s, `SELECT COUNT(*) FROM events WHERE kind = 'commit'`)
	if commitChanges != 3 || commitEvents <= 3 {
		t.Errorf("commits: %d changes, %d events; want 3 changes and more events (co-authors)", commitChanges, commitEvents)
	}

	// Time to merge: from creation to merge, on commit events only.
	if n := count(t, s, `SELECT COUNT(*) FROM events e JOIN changes c ON c.number = e.change
		WHERE e.kind = 'commit' AND e.ttm != c.submitted - c.created`); n != 0 {
		t.Errorf("%d commit events with a wrong ttm", n)
	}
	if count(t, s, `SELECT COUNT(*) FROM events WHERE kind = 'commit' AND ttm > 0`) == 0 {
		t.Error("no time to merge on commits")
	}
	if n := count(t, s, `SELECT COUNT(*) FROM events WHERE kind != 'commit' AND ttm != 0`); n != 0 {
		t.Errorf("%d non-commit events with a ttm", n)
	}

	// Patch sets: one event per revision of every change.
	if got, want := count(t, s, `SELECT COUNT(*) FROM events WHERE kind = 'patchset'`),
		count(t, s, `SELECT COUNT(*) FROM patchsets`); got != want {
		t.Errorf("patchset events = %d, want %d", got, want)
	}

	// Robots never appear: service users (zuul, quobyteci) and listed CIs.
	for _, user := range []string{"zuul", "quobyteci", "sf-project-io", "openstack_lightbits"} {
		n := count(t, s, `SELECT COUNT(*) FROM events e JOIN accounts a ON e.person_key = 'a:' || a.id
			WHERE a.username = ?`, user)
		if n != 0 {
			t.Errorf("%d events attributed to robot %s", n, user)
		}
	}

	// No self-review: owners' Code-Review votes on their own change are skipped.
	selfReviews := count(t, s, `SELECT COUNT(*) FROM events e JOIN changes c ON c.number = e.change
		JOIN accounts a ON a.id = c.owner_id
		WHERE e.kind = 'review' AND (e.person_key = 'a:' || a.id)`)
	if selfReviews != 0 {
		t.Errorf("%d self reviews", selfReviews)
	}
	if count(t, s, `SELECT COUNT(*) FROM events WHERE kind = 'review'`) == 0 {
		t.Error("no review events")
	}
	if count(t, s, `SELECT COUNT(*) FROM events WHERE kind = 'approve'`) == 0 {
		t.Error("no approve events")
	}

	// dev08 (pseudonymised fixture): Gerrit email dev08@gmail.com, git email
	// dev08@redhat.com, which default_data maps to a Red Hat profile. All
	// their activity must land on that profile, including reviews made with
	// the Gerrit account.
	var keys, companies int
	if err := s.DB.QueryRow(`SELECT COUNT(DISTINCT person_key), COUNT(DISTINCT company)
		FROM events WHERE person_name = 'Dev08 Example'`).Scan(&keys, &companies); err != nil {
		t.Fatal(err)
	}
	if keys != 1 || companies != 1 {
		t.Errorf("dev08: %d person keys, %d companies; want 1 and 1", keys, companies)
	}
	if got := count(t, s, `SELECT COUNT(*) FROM events WHERE person_key = 'p:1' AND company = 'Red Hat'
		AND kind IN ('commit', 'review', 'patchset')`); got == 0 {
		t.Error("dev08 has no Red Hat activity")
	}
	// The person index knows both of dev08's addresses, and covers
	// exactly the people of the events.
	var emails, company string
	var n int
	if err := s.DB.QueryRow(`SELECT emails, company, events FROM persons WHERE person_key = 'p:1'`).
		Scan(&emails, &company, &n); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(emails, "dev08@redhat.com") || !strings.Contains(emails, "dev08@gmail.com") ||
		company != "Red Hat" || n != count(t, s, `SELECT COUNT(*) FROM events WHERE person_key = 'p:1'`) {
		t.Errorf("persons row for dev08: emails %q, company %q, events %d", emails, company, n)
	}
	if got, want := count(t, s, `SELECT COUNT(*) FROM persons`),
		count(t, s, `SELECT COUNT(DISTINCT person_key) FROM events`); got != want {
		t.Errorf("persons: %d rows, want %d", got, want)
	}

	// Unknown people fall back to their email domain.
	if count(t, s, `SELECT COUNT(*) FROM events WHERE company = 'Canonical'`) == 0 {
		t.Error("no activity attributed by email domain (canonical.com)")
	}
	// Releases come from default_data dates.
	if got := count(t, s, `SELECT COUNT(*) FROM events WHERE release NOT IN ('2026.2 Hibiscus', '2027.1 Indri')`); got != 0 {
		t.Errorf("%d events outside the expected releases", got)
	}
	if v, _ := s.DataVersion(ctx); v == "" {
		t.Error("data version not set")
	}
	if got := count(t, s, `SELECT COUNT(*) FROM releases`); got != 3 {
		t.Errorf("releases = %d", got)
	}

	// Rebuilding again gives the same result.
	before := count(t, s, `SELECT COUNT(*) FROM events`)
	if _, err := Rebuild(ctx, s, r, Options{Robots: []string{"sf-project-io", "openstack_lightbits"}}); err != nil {
		t.Fatal(err)
	}
	if after := count(t, s, `SELECT COUNT(*) FROM events`); after != before {
		t.Errorf("rebuild not idempotent: %d then %d events", before, after)
	}
}

func TestCIHeuristic(t *testing.T) {
	s, r := setup(t)
	// With a low threshold, sf-project-io (no SERVICE_USER tag) is caught by
	// its build reports, without being listed.
	if _, err := Rebuild(context.Background(), s, r, Options{CIMinMessages: 2, CIRatio: 0.5}); err != nil {
		t.Fatal(err)
	}
	n := count(t, s, `SELECT COUNT(*) FROM events e JOIN accounts a ON e.person_key = 'a:' || a.id
		WHERE a.username = 'sf-project-io'`)
	if n != 0 {
		t.Errorf("sf-project-io not detected as CI: %d events", n)
	}
}
