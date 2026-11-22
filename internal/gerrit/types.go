// Package gerrit is a small client for the anonymous Gerrit REST API, as
// served by review.opendev.org, plus parsers for review messages.
package gerrit

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Timestamp is a Gerrit timestamp ("2006-01-02 15:04:05.000000000", UTC).
type Timestamp struct{ time.Time }

const timestampLayout = "2006-01-02 15:04:05.999999999"

func (t *Timestamp) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s == "" {
		t.Time = time.Time{}
		return nil
	}
	parsed, err := time.ParseInLocation(timestampLayout, s, time.UTC)
	if err != nil {
		return fmt.Errorf("gerrit timestamp %q: %w", s, err)
	}
	t.Time = parsed
	return nil
}

func (t Timestamp) MarshalJSON() ([]byte, error) {
	if t.IsZero() {
		return []byte(`""`), nil
	}
	return json.Marshal(t.UTC().Format(timestampLayout))
}

// Account is an AccountInfo with DETAILED_ACCOUNTS.
type Account struct {
	ID          int      `json:"_account_id"`
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name"`
	Email       string   `json:"email"`
	Username    string   `json:"username"`
	Tags        []string `json:"tags"`
}

// IsServiceUser reports whether Gerrit tags the account as a service user.
func (a Account) IsServiceUser() bool {
	for _, t := range a.Tags {
		if t == "SERVICE_USER" {
			return true
		}
	}
	return false
}

// GitPerson is the author or committer of a commit.
type GitPerson struct {
	Name  string    `json:"name"`
	Email string    `json:"email"`
	Date  Timestamp `json:"date"`
}

type Commit struct {
	Author    GitPerson `json:"author"`
	Committer GitPerson `json:"committer"`
	Subject   string    `json:"subject"`
	Message   string    `json:"message"`
}

type Revision struct {
	Number   int       `json:"_number"`
	Kind     string    `json:"kind"`
	Created  Timestamp `json:"created"`
	Uploader Account   `json:"uploader"`
	// Only set for the current revision (CURRENT_COMMIT).
	Commit *Commit `json:"commit"`
}

type Message struct {
	ID             string    `json:"id"`
	Author         *Account  `json:"author"`
	RealAuthor     *Account  `json:"real_author"`
	Date           Timestamp `json:"date"`
	Message        string    `json:"message"`
	Tag            string    `json:"tag"`
	RevisionNumber int       `json:"_revision_number"`
}

type Approval struct {
	Account
	Value int       `json:"value"`
	Date  Timestamp `json:"date"`
}

type Label struct {
	All []Approval `json:"all"`
}

// Change is a ChangeInfo with DETAILED_ACCOUNTS, ALL_REVISIONS,
// CURRENT_COMMIT, MESSAGES and DETAILED_LABELS.
type Change struct {
	ID              string              `json:"id"`
	Number          int                 `json:"_number"`
	Project         string              `json:"project"`
	Branch          string              `json:"branch"`
	Topic           string              `json:"topic"`
	ChangeID        string              `json:"change_id"`
	Subject         string              `json:"subject"`
	Status          string              `json:"status"`
	Created         Timestamp           `json:"created"`
	Updated         Timestamp           `json:"updated"`
	Submitted       Timestamp           `json:"submitted"`
	Insertions      int                 `json:"insertions"`
	Deletions       int                 `json:"deletions"`
	Owner           Account             `json:"owner"`
	CurrentRevision string              `json:"current_revision"`
	Revisions       map[string]Revision `json:"revisions"`
	Messages        []Message           `json:"messages"`
	Labels          map[string]Label    `json:"labels"`
	MoreChanges     bool                `json:"_more_changes"`
}

// CurrentCommit returns the commit of the current revision, if present.
func (c Change) CurrentCommit() *Commit {
	if rev, ok := c.Revisions[c.CurrentRevision]; ok {
		return rev.Commit
	}
	return nil
}

// Project is a ProjectInfo from the project list.
type Project struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	State       string `json:"state"`
	Description string `json:"description"`
}

// Namespace returns the part of a project name before the first "/".
func Namespace(project string) string {
	if i := strings.IndexByte(project, '/'); i >= 0 {
		return project[:i]
	}
	return ""
}
