package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"stackinsight/internal/gerrit"
)

// SaveProjects upserts projects.
func (s *Store) SaveProjects(ctx context.Context, projects []gerrit.Project) error {
	now := time.Now().Unix()
	return s.InTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO projects (name, namespace, state, description, seen_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (name) DO UPDATE SET
				state = excluded.state, description = excluded.description,
				seen_at = excluded.seen_at`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, p := range projects {
			if _, err := stmt.ExecContext(ctx, p.Name, gerrit.Namespace(p.Name), p.State, p.Description, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// ProjectNames returns the known project names, sorted.
func (s *Store) ProjectNames(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT name FROM projects ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}
	return names, rows.Err()
}

func unix(t gerrit.Timestamp) any {
	if t.IsZero() {
		return nil
	}
	return t.Unix()
}

// SaveChanges upserts changes with their patch sets, votes, co-authors and
// accounts. A change's children are replaced, so saving it again is safe.
// stateKey/stateValue, when set, are stored in the same transaction (a
// sync watermark).
func (s *Store) SaveChanges(ctx context.Context, changes []gerrit.Change, stateKey, stateValue string) error {
	return s.InTx(ctx, func(tx *sql.Tx) error {
		w, err := newChangeWriter(ctx, tx)
		if err != nil {
			return err
		}
		defer w.close()
		for i := range changes {
			if err := w.save(ctx, &changes[i]); err != nil {
				return err
			}
		}
		if stateKey != "" {
			return setStateTx(ctx, tx, stateKey, stateValue)
		}
		return nil
	})
}

type changeWriter struct {
	account, accountEmail, change, patchset, vote, coauthor, msgStats *sql.Stmt
	deletes                                                           []*sql.Stmt
}

func newChangeWriter(ctx context.Context, tx *sql.Tx) (*changeWriter, error) {
	w := &changeWriter{}
	prep := func(dst **sql.Stmt, q string) error {
		st, err := tx.PrepareContext(ctx, q)
		*dst = st
		return err
	}
	queries := []struct {
		dst **sql.Stmt
		q   string
	}{
		{&w.account, `
			INSERT INTO accounts (id, username, name, email, service_user) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET
				username = CASE WHEN excluded.username != '' THEN excluded.username ELSE username END,
				name = CASE WHEN excluded.name != '' THEN excluded.name ELSE name END,
				email = CASE WHEN excluded.email != '' THEN excluded.email ELSE email END,
				service_user = MAX(service_user, excluded.service_user)`},
		{&w.accountEmail, `INSERT OR IGNORE INTO account_emails (email, account_id) VALUES (?, ?)`},
		{&w.change, `
			INSERT INTO changes (number, project, branch, change_id, subject, status, owner_id,
				created, updated, submitted, insertions, deletions, author_name, author_email)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (number) DO UPDATE SET
				project = excluded.project, branch = excluded.branch, subject = excluded.subject,
				status = excluded.status, owner_id = excluded.owner_id, updated = excluded.updated,
				submitted = excluded.submitted, insertions = excluded.insertions,
				deletions = excluded.deletions, author_name = excluded.author_name,
				author_email = excluded.author_email`},
		{&w.patchset, `INSERT INTO patchsets (change, number, uploader_id, created) VALUES (?, ?, ?, ?)`},
		{&w.vote, `INSERT OR IGNORE INTO votes (change, message_id, label, patchset, account_id, value, date)
			VALUES (?, ?, ?, ?, ?, ?, ?)`},
		{&w.coauthor, `INSERT OR IGNORE INTO coauthors (change, email, name) VALUES (?, ?, ?)`},
		{&w.msgStats, `INSERT INTO message_stats (change, account_id, messages, ci_reports) VALUES (?, ?, ?, ?)`},
	}
	for _, q := range queries {
		if err := prep(q.dst, q.q); err != nil {
			w.close()
			return nil, err
		}
	}
	for _, table := range []string{"patchsets", "votes", "coauthors", "message_stats"} {
		st, err := tx.PrepareContext(ctx, `DELETE FROM `+table+` WHERE change = ?`)
		if err != nil {
			w.close()
			return nil, err
		}
		w.deletes = append(w.deletes, st)
	}
	return w, nil
}

func (w *changeWriter) close() {
	for _, st := range append([]*sql.Stmt{w.account, w.accountEmail, w.change, w.patchset,
		w.vote, w.coauthor, w.msgStats}, w.deletes...) {
		if st != nil {
			st.Close()
		}
	}
}

func (w *changeWriter) saveAccount(ctx context.Context, a *gerrit.Account) error {
	if a == nil || a.ID == 0 {
		return nil
	}
	name := a.Name
	if name == "" {
		name = a.DisplayName
	}
	email := strings.ToLower(a.Email)
	service := 0
	if a.IsServiceUser() {
		service = 1
	}
	if _, err := w.account.ExecContext(ctx, a.ID, a.Username, name, email, service); err != nil {
		return err
	}
	if email != "" {
		if _, err := w.accountEmail.ExecContext(ctx, email, a.ID); err != nil {
			return err
		}
	}
	return nil
}

func (w *changeWriter) save(ctx context.Context, c *gerrit.Change) error {
	accounts := []*gerrit.Account{&c.Owner}
	for _, r := range c.Revisions {
		accounts = append(accounts, &r.Uploader)
	}
	for i := range c.Messages {
		accounts = append(accounts, c.Messages[i].Author)
	}
	for _, l := range c.Labels {
		for i := range l.All {
			accounts = append(accounts, &l.All[i].Account)
		}
	}
	for _, a := range accounts {
		if err := w.saveAccount(ctx, a); err != nil {
			return err
		}
	}

	var authorName, authorEmail, message string
	if commit := c.CurrentCommit(); commit != nil {
		authorName = commit.Author.Name
		authorEmail = strings.ToLower(commit.Author.Email)
		message = commit.Message
		// The git author is usually the owner, possibly with another email
		// (e.g. a work email in git, a personal one in Gerrit): link the
		// email to the account when the names match.
		if authorEmail != "" && sameName(authorName, c.Owner.Name, c.Owner.DisplayName) {
			if _, err := w.accountEmail.ExecContext(ctx, authorEmail, c.Owner.ID); err != nil {
				return err
			}
		}
	}

	if _, err := w.change.ExecContext(ctx, c.Number, c.Project, c.Branch, c.ChangeID, c.Subject,
		c.Status, c.Owner.ID, c.Created.Unix(), c.Updated.Unix(), unix(c.Submitted),
		c.Insertions, c.Deletions, authorName, authorEmail); err != nil {
		return err
	}
	for _, d := range w.deletes {
		if _, err := d.ExecContext(ctx, c.Number); err != nil {
			return err
		}
	}
	for _, r := range c.Revisions {
		if _, err := w.patchset.ExecContext(ctx, c.Number, r.Number, r.Uploader.ID, r.Created.Unix()); err != nil {
			return err
		}
	}

	type stat struct{ messages, ci int }
	stats := map[int]*stat{}
	for _, m := range c.Messages {
		if m.Author == nil || m.Author.ID == 0 {
			continue
		}
		st := stats[m.Author.ID]
		if st == nil {
			st = &stat{}
			stats[m.Author.ID] = st
		}
		st.messages++
		if gerrit.IsCIReport(m.Message) {
			st.ci++
		}
		ps, votes := gerrit.ParseVotes(m.Message)
		if ps == 0 {
			ps = m.RevisionNumber
		}
		for _, v := range votes {
			if _, err := w.vote.ExecContext(ctx, c.Number, m.ID, v.Label, ps, m.Author.ID, v.Value, m.Date.Unix()); err != nil {
				return err
			}
		}
	}
	for id, st := range stats {
		if _, err := w.msgStats.ExecContext(ctx, c.Number, id, st.messages, st.ci); err != nil {
			return err
		}
	}
	for _, ca := range gerrit.ParseCoAuthors(message) {
		if _, err := w.coauthor.ExecContext(ctx, c.Number, ca.Email, ca.Name); err != nil {
			return err
		}
	}
	return nil
}

func sameName(name string, candidates ...string) bool {
	n := strings.ToLower(strings.Join(strings.Fields(name), " "))
	if n == "" {
		return false
	}
	for _, c := range candidates {
		if strings.ToLower(strings.Join(strings.Fields(c), " ")) == n {
			return true
		}
	}
	return false
}
