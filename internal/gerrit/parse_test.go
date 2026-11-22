package gerrit

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseVotes(t *testing.T) {
	tests := []struct {
		msg   string
		ps    int
		votes []Vote
	}{
		{"Patch Set 3: Code-Review+2 Workflow+1", 3, []Vote{{"Code-Review", 2}, {"Workflow", 1}}},
		{"Patch Set 1: Code-Review-1\n\n(2 comments)", 1, []Vote{{"Code-Review", -1}}},
		{"Patch Set 12: Verified-1\n\nBuild failed (check pipeline).", 12, []Vote{{"Verified", -1}}},
		{"Patch Set 2: Code-Review-2 Review-Priority+1", 2, []Vote{{"Code-Review", -2}, {"Review-Priority", 1}}},
		{"Patch Set 4: -Code-Review\n\nremoving my vote", 4, nil},
		{"Patch Set 1:\n\n(1 comment)", 1, nil},
		{"Uploaded patch set 2.", 0, nil},
		{"Change has been successfully merged by Zuul", 0, nil},
	}
	for _, tt := range tests {
		ps, votes := ParseVotes(tt.msg)
		if ps != tt.ps || !reflect.DeepEqual(votes, tt.votes) {
			t.Errorf("ParseVotes(%q) = %d, %v; want %d, %v", tt.msg, ps, votes, tt.ps, tt.votes)
		}
	}
}

func TestIsCIReport(t *testing.T) {
	ci := []string{
		"Patch Set 1: Verified+1\n\nBuild succeeded (check pipeline).\nhttps://zuul.opendev.org/...",
		"Patch Set 1:\n\nBuild Successful \n\n* quobyteci:  nova_quobyteci : SUCCESS",
		"Patch Set 2: Code-Review+1\n\nBuild failed (check pipeline).",
	}
	human := []string{
		"Patch Set 1: Code-Review+1\n\nLooks good, thanks",
		"Patch Set 1:\n\n(1 comment)",
		"Uploaded patch set 2.",
		"Patch Set 3:\n\nThe build failed on my laptop, can you check?",
	}
	for _, m := range ci {
		if !IsCIReport(m) {
			t.Errorf("IsCIReport(%q) = false, want true", m)
		}
	}
	for _, m := range human {
		if IsCIReport(m) {
			t.Errorf("IsCIReport(%q) = true, want false", m)
		}
	}
}

func TestParseCoAuthors(t *testing.T) {
	msg := `Fix the thing

Change-Id: I0123
Co-Authored-By: Jane Doe <Jane@Example.com>
co-authored-by: John Roe <john@example.org>
Co-Authored-By: Jane Doe <jane@example.com>
Co-Authored-By: no email here
`
	got := ParseCoAuthors(msg)
	want := []CoAuthor{{"Jane Doe", "jane@example.com"}, {"John Roe", "john@example.org"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseCoAuthors = %v, want %v", got, want)
	}
}

func loadFixture(t *testing.T, name string) []Change {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "testdata", "gerrit", name))
	if err != nil {
		t.Fatal(err)
	}
	var changes []Change
	if err := decode(body, &changes); err != nil {
		t.Fatal(err)
	}
	return changes
}

// For every voter, the last vote parsed from the review messages must match
// the vote Gerrit reports in the labels of the change.
func TestVotesMatchLabelsOnRealChanges(t *testing.T) {
	for _, fixture := range []string{"changes_merged.json", "changes_coauthor.json", "changes_abandoned_x.json"} {
		for _, c := range loadFixture(t, fixture) {
			last := map[[2]any]int{} // (account, label) -> value
			for _, m := range c.Messages {
				if m.Author == nil {
					continue
				}
				_, votes := ParseVotes(m.Message)
				for _, v := range votes {
					last[[2]any{m.Author.ID, v.Label}] = v.Value
				}
			}
			checked := 0
			for label, l := range c.Labels {
				for _, a := range l.All {
					if a.Value == 0 {
						continue // no vote, or vote removed
					}
					checked++
					got, ok := last[[2]any{a.ID, label}]
					if !ok || got != a.Value {
						t.Errorf("%s change %d: %s by %s: parsed %d (found %v), labels say %d",
							fixture, c.Number, label, a.Username, got, ok, a.Value)
					}
				}
			}
			if checked == 0 {
				t.Errorf("%s change %d: no label vote to check", fixture, c.Number)
			}
		}
	}
}

func TestDecodeRealChanges(t *testing.T) {
	changes := loadFixture(t, "changes_coauthor.json")
	if len(changes) != 1 {
		t.Fatalf("got %d changes", len(changes))
	}
	c := changes[0]
	if c.Project != "openstack/nova" || c.Status != "MERGED" || c.Submitted.IsZero() {
		t.Errorf("unexpected change: %s %s %v", c.Project, c.Status, c.Submitted)
	}
	if c.Owner.Email == "" || c.Owner.Username == "" {
		t.Errorf("owner has no email/username: %+v", c.Owner)
	}
	if len(c.Revisions) < 2 {
		t.Errorf("expected all revisions, got %d", len(c.Revisions))
	}
	commit := c.CurrentCommit()
	if commit == nil || commit.Author.Email == "" {
		t.Fatalf("no current commit author")
	}
	if len(ParseCoAuthors(commit.Message)) == 0 {
		t.Errorf("no co-author parsed from %q", commit.Message)
	}
	if !c.MoreChanges {
		t.Errorf("_more_changes not decoded")
	}
	for _, r := range c.Revisions {
		if r.Number == 0 || r.Created.IsZero() || r.Uploader.ID == 0 {
			t.Errorf("incomplete revision: %+v", r)
		}
	}
}
