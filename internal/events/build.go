// Package events turns the raw Gerrit tables into attributed facts (who,
// for which company, in which release), stored in the events table.
package events

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"stackinsight/internal/affiliation"
	"stackinsight/internal/gerrit"
	"stackinsight/internal/store"
)

// Event kinds.
const (
	KindCommit   = "commit"   // a merged change, credited to its author and each co-author
	KindPatchSet = "patchset" // an uploaded patch set
	KindReview   = "review"   // a Code-Review vote on someone else's change
	KindApprove  = "approve"  // a Workflow+1 vote
)

// Options tune robot detection.
type Options struct {
	// Usernames always treated as robots (CI systems without the
	// SERVICE_USER tag and without enough history for the heuristic).
	Robots []string
	// An account is a CI robot when at least CIMinMessages of its review
	// messages exist and at least CIRatio of them are build reports.
	CIMinMessages int
	CIRatio       float64
}

// DefaultOptions are used when Options is zero.
var DefaultOptions = Options{CIMinMessages: 20, CIRatio: 0.5}

type account struct {
	username, name string
	emails         []string // preferred email first
	service        bool
	ciRobot        bool
}

type identity struct {
	key, name string
	person    *affiliation.Person
	emails    []string
	robot     bool
}

type builder struct {
	r          *affiliation.Resolver
	opts       Options
	accounts   map[int]*account
	byEmail    map[string]int // email -> account id, only when unambiguous
	accountIDs map[int]*identity
	emailIDs   map[string]*identity
	robots     map[string]bool
}

// Stats summarises a rebuild.
type Stats struct {
	Events   map[string]int
	Robots   int
	Duration time.Duration
}

// Rebuild recomputes the events table and the affiliation tables, then
// bumps the data version. Readers keep seeing the previous events until the
// transaction commits.
func Rebuild(ctx context.Context, s *store.Store, r *affiliation.Resolver, opts Options) (*Stats, error) {
	start := time.Now()
	if opts.CIMinMessages == 0 {
		opts.CIMinMessages = DefaultOptions.CIMinMessages
	}
	if opts.CIRatio == 0 {
		opts.CIRatio = DefaultOptions.CIRatio
	}
	b := &builder{
		r:          r,
		opts:       opts,
		accounts:   map[int]*account{},
		byEmail:    map[string]int{},
		accountIDs: map[int]*identity{},
		emailIDs:   map[string]*identity{},
		robots:     map[string]bool{},
	}
	for _, u := range opts.Robots {
		b.robots[strings.ToLower(u)] = true
	}
	if err := b.loadAccounts(ctx, s.DB); err != nil {
		return nil, err
	}
	stats := &Stats{Events: map[string]int{}}
	for _, a := range b.accounts {
		if a.service || a.ciRobot || b.robots[strings.ToLower(a.username)] {
			stats.Robots++
		}
	}

	err := s.InTx(ctx, func(tx *sql.Tx) error {
		if err := writeAffiliation(ctx, tx, r); err != nil {
			return err
		}
		for _, q := range []string{
			`DROP TABLE IF EXISTS events_new`,
			`CREATE TABLE events_new AS SELECT * FROM events WHERE 0`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		ins, err := tx.PrepareContext(ctx, `INSERT INTO events_new
			(kind, date, release, project, namespace, branch, person_key, person_name, company, change, value, loc, ttm)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer ins.Close()
		persons := map[string]*personEntry{}
		emit := func(kind string, id *identity, at int64, project, branch string, change, value, loc int, ttm int64) error {
			if id.robot {
				return nil
			}
			t := time.Unix(at, 0).UTC()
			company := r.CompanyAt(id.person, id.emails, t)
			if company == affiliation.Robots {
				return nil
			}
			stats.Events[kind]++
			persons[id.key] = persons[id.key].add(id, company, at)
			_, err := ins.ExecContext(ctx, kind, at, r.ReleaseAt(t), project, gerrit.Namespace(project),
				branch, id.key, id.name, company, change, value, loc, ttm)
			return err
		}
		if err := b.commits(ctx, tx, emit); err != nil {
			return err
		}
		if err := b.patchSets(ctx, tx, emit); err != nil {
			return err
		}
		if err := b.votes(ctx, tx, emit); err != nil {
			return err
		}
		if err := writePersons(ctx, tx, persons); err != nil {
			return err
		}
		for _, q := range []string{
			`DROP TABLE events`,
			`ALTER TABLE events_new RENAME TO events`,
			`CREATE INDEX events_kind_date ON events (kind, date)`,
			`CREATE INDEX events_company ON events (company, kind, date)`,
			`CREATE INDEX events_project ON events (project, kind, date)`,
			`CREATE INDEX events_person ON events (person_key, kind, date)`,
			`CREATE INDEX events_release ON events (release, kind)`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO sync_state (key, value) VALUES ('data_version', ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, strconv.FormatInt(time.Now().UnixNano(), 10))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("rebuilding events: %w", err)
	}
	if _, err := s.DB.ExecContext(ctx, `ANALYZE events`); err != nil {
		slog.Warn("analyze events", "error", err)
	}
	stats.Duration = time.Since(start)
	return stats, nil
}

func (b *builder) loadAccounts(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT id, username, name, email, service_user FROM accounts`)
	if err != nil {
		return err
	}
	for rows.Next() {
		a := &account{}
		var id int
		var email string
		if err := rows.Scan(&id, &a.username, &a.name, &email, &a.service); err != nil {
			rows.Close()
			return err
		}
		if email != "" {
			a.emails = append(a.emails, email)
		}
		b.accounts[id] = a
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	rows, err = db.QueryContext(ctx, `SELECT email, account_id FROM account_emails ORDER BY email`)
	if err != nil {
		return err
	}
	ambiguous := map[string]bool{}
	for rows.Next() {
		var email string
		var id int
		if err := rows.Scan(&email, &id); err != nil {
			rows.Close()
			return err
		}
		a := b.accounts[id]
		if a == nil {
			continue
		}
		if len(a.emails) == 0 || a.emails[0] != email {
			a.emails = append(a.emails, email)
		}
		if prev, ok := b.byEmail[email]; ok && prev != id {
			ambiguous[email] = true
		}
		b.byEmail[email] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for e := range ambiguous {
		delete(b.byEmail, e)
	}

	rows, err = db.QueryContext(ctx, `SELECT account_id, SUM(messages), SUM(ci_reports)
		FROM message_stats GROUP BY account_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, messages, ci int
		if err := rows.Scan(&id, &messages, &ci); err != nil {
			return err
		}
		if a := b.accounts[id]; a != nil && messages >= b.opts.CIMinMessages &&
			float64(ci) >= b.opts.CIRatio*float64(messages) {
			a.ciRobot = true
		}
	}
	return rows.Err()
}

func (b *builder) forAccount(id int) *identity {
	if ident, ok := b.accountIDs[id]; ok {
		return ident
	}
	a := b.accounts[id]
	if a == nil {
		a = &account{}
	}
	ident := &identity{
		key:    "a:" + strconv.Itoa(id),
		emails: a.emails,
		robot:  a.service || a.ciRobot || b.robots[strings.ToLower(a.username)],
		person: b.r.PersonByEmail(a.emails...),
	}
	switch {
	case ident.person != nil:
		ident.key = "p:" + strconv.Itoa(ident.person.ID)
		ident.name = ident.person.Name
	case a.name != "":
		ident.name = a.name
	case a.username != "":
		ident.name = a.username
	default:
		ident.name = ident.key
	}
	b.accountIDs[id] = ident
	return ident
}

func (b *builder) forEmail(email, name string) *identity {
	email = strings.ToLower(strings.TrimSpace(email))
	if ident, ok := b.emailIDs[email]; ok {
		return ident
	}
	var ident *identity
	if p := b.r.PersonByEmail(email); p != nil {
		ident = &identity{key: "p:" + strconv.Itoa(p.ID), name: p.Name, person: p, emails: []string{email}}
		if id, ok := b.byEmail[email]; ok {
			ident.robot = b.forAccount(id).robot
		}
	} else if id, ok := b.byEmail[email]; ok {
		acct := b.forAccount(id)
		// Keep the git email first for the domain fallback.
		ident = &identity{key: acct.key, name: acct.name, person: acct.person,
			emails: append([]string{email}, acct.emails...), robot: acct.robot}
	} else {
		if name == "" {
			name = email
		}
		ident = &identity{key: "e:" + email, name: name, emails: []string{email}}
	}
	b.emailIDs[email] = ident
	return ident
}

type emitFunc func(kind string, id *identity, at int64, project, branch string, change, value, loc int, ttm int64) error

func (b *builder) commits(ctx context.Context, tx *sql.Tx, emit emitFunc) error {
	coauthors := map[int][][2]string{}
	rows, err := tx.QueryContext(ctx, `SELECT change, email, name FROM coauthors`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var change int
		var email, name string
		if err := rows.Scan(&change, &email, &name); err != nil {
			rows.Close()
			return err
		}
		coauthors[change] = append(coauthors[change], [2]string{email, name})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	rows, err = tx.QueryContext(ctx, `SELECT number, project, branch, created, submitted, insertions, deletions,
		author_name, author_email, owner_id FROM changes WHERE status = 'MERGED' AND submitted IS NOT NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type commit struct {
		number, insertions, deletions, owner int
		project, branch, authorName, email   string
		created, submitted                   int64
	}
	var all []commit
	for rows.Next() {
		var c commit
		if err := rows.Scan(&c.number, &c.project, &c.branch, &c.created, &c.submitted, &c.insertions, &c.deletions,
			&c.authorName, &c.email, &c.owner); err != nil {
			return err
		}
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	for _, c := range all {
		loc := c.insertions + c.deletions
		// Time to merge: from the first patch set to the merge.
		ttm := max(c.submitted-c.created, 0)
		var authors []*identity
		if c.email != "" {
			authors = append(authors, b.forEmail(c.email, c.authorName))
		} else {
			authors = append(authors, b.forAccount(c.owner))
		}
		seen := map[string]bool{authors[0].key: true}
		for _, ca := range coauthors[c.number] {
			id := b.forEmail(ca[0], ca[1])
			if !seen[id.key] {
				seen[id.key] = true
				authors = append(authors, id)
			}
		}
		// Like Stackalytics, every author gets the full commit and its LOC.
		for _, id := range authors {
			if err := emit(KindCommit, id, c.submitted, c.project, c.branch, c.number, 0, loc, ttm); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *builder) patchSets(ctx context.Context, tx *sql.Tx, emit emitFunc) error {
	rows, err := tx.QueryContext(ctx, `SELECT p.change, p.uploader_id, p.created, c.project, c.branch
		FROM patchsets p JOIN changes c ON c.number = p.change`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var change, uploader int
		var created int64
		var project, branch string
		if err := rows.Scan(&change, &uploader, &created, &project, &branch); err != nil {
			return err
		}
		if err := emit(KindPatchSet, b.forAccount(uploader), created, project, branch, change, 0, 0, 0); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (b *builder) votes(ctx context.Context, tx *sql.Tx, emit emitFunc) error {
	rows, err := tx.QueryContext(ctx, `SELECT v.change, v.label, v.value, v.account_id, v.date,
		c.project, c.branch, c.owner_id
		FROM votes v JOIN changes c ON c.number = v.change
		WHERE v.label IN ('Code-Review', 'Workflow')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var change, value, voter, owner int
		var label, project, branch string
		var date int64
		if err := rows.Scan(&change, &label, &value, &voter, &date, &project, &branch, &owner); err != nil {
			return err
		}
		switch {
		case label == "Code-Review" && voter != owner:
			err = emit(KindReview, b.forAccount(voter), date, project, branch, change, value, 0, 0)
		case label == "Workflow" && value > 0:
			err = emit(KindApprove, b.forAccount(voter), date, project, branch, change, value, 0, 0)
		}
		if err != nil {
			return err
		}
	}
	return rows.Err()
}

func writeAffiliation(ctx context.Context, tx *sql.Tx, r *affiliation.Resolver) error {
	for _, q := range []string{`DELETE FROM people`, `DELETE FROM stints`, `DELETE FROM releases`} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	person, err := tx.PrepareContext(ctx, `INSERT INTO people (id, name, launchpad_id) VALUES (?, ?, ?)`)
	if err != nil {
		return err
	}
	defer person.Close()
	stint, err := tx.PrepareContext(ctx, `INSERT INTO stints (person_id, seq, company, end_date) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stint.Close()
	for _, p := range r.People() {
		if _, err := person.ExecContext(ctx, p.ID, p.Name, p.LaunchpadID); err != nil {
			return err
		}
		for i, s := range p.Stints {
			var end any
			if !s.End.IsZero() {
				end = s.End.Unix()
			}
			if _, err := stint.ExecContext(ctx, p.ID, i, s.Company, end); err != nil {
				return err
			}
		}
	}
	for _, rel := range r.Releases() {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO releases (name, end_date) VALUES (?, ?)`,
			rel.Name, rel.End.Unix()); err != nil {
			return err
		}
	}
	return nil
}

// personEntry accumulates what the person search needs about one person.
type personEntry struct {
	name    string
	emails  map[string]bool
	company string
	lastAt  int64
	events  int
}

func (p *personEntry) add(id *identity, company string, at int64) *personEntry {
	if p == nil {
		p = &personEntry{name: id.name, emails: map[string]bool{}}
		if id.person != nil {
			for _, e := range id.person.Emails {
				p.emails[strings.ToLower(e)] = true
			}
		}
	}
	for _, e := range id.emails {
		p.emails[strings.ToLower(e)] = true
	}
	if at >= p.lastAt {
		p.lastAt, p.company = at, company
	}
	p.events++
	return p
}

func writePersons(ctx context.Context, tx *sql.Tx, persons map[string]*personEntry) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM persons`); err != nil {
		return err
	}
	ins, err := tx.PrepareContext(ctx, `INSERT INTO persons (person_key, name, emails, company, last_at, events)
		VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer ins.Close()
	for key, p := range persons {
		emails := make([]string, 0, len(p.emails))
		for e := range p.emails {
			emails = append(emails, e)
		}
		sort.Strings(emails)
		if _, err := ins.ExecContext(ctx, key, p.name, strings.Join(emails, " "), p.company, p.lastAt, p.events); err != nil {
			return err
		}
	}
	return nil
}
