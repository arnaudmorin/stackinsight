// Package metrics answers aggregate questions over the events table.
package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Metric is one measurable quantity.
type Metric struct {
	ID    string
	Label string
	// Unit is "" for counts and "duration" for seconds.
	Unit string
	// Median is true for medians: they do not add up, so rankings show how
	// many events each value is based on instead of a share of the total,
	// and put the lowest value first.
	Median bool
	kind   string
	expr   string
	where  string
}

// Metrics, in display order. The first one is the default.
var Metrics = []Metric{
	{ID: "commits", Label: "Commits", kind: "commit", expr: "COUNT(*)"},
	{ID: "loc", Label: "Lines of code", kind: "commit", expr: "COALESCE(SUM(loc), 0)"},
	{ID: "reviews", Label: "Reviews", kind: "review", expr: "COUNT(*)"},
	{ID: "core_reviews", Label: "Core reviews (±2)", kind: "review", expr: "COUNT(*)", where: "ABS(value) = 2"},
	{ID: "approvals", Label: "Approvals", kind: "approve", expr: "COUNT(*)"},
	{ID: "patchsets", Label: "Patch sets", kind: "patchset", expr: "COUNT(*)"},
	// The median of ttm: the middle row, or the mean of the two middle rows,
	// with rn and n numbering the rows of each group (see Filter.source).
	{ID: "ttm", Label: "Time to merge (median)", Unit: "duration", Median: true, kind: "commit",
		expr: "CAST(COALESCE(ROUND(AVG(CASE WHEN rn IN ((n + 1) / 2, (n + 2) / 2) THEN ttm END)), 0) AS INTEGER)"},
}

// MetricByID returns the metric, or the default one.
func MetricByID(id string) Metric {
	for _, m := range Metrics {
		if m.ID == id {
			return m
		}
	}
	return Metrics[0]
}

// Filter restricts the events taken into account.
type Filter struct {
	Metric    string
	Releases  []string // none for every release
	From, To  time.Time
	Namespace string
	Project   string
	Branch    string
	Company   string
	Person    string // person_key
}

// MarshalJSON outputs only the filters that are set.
func (f Filter) MarshalJSON() ([]byte, error) {
	m := map[string]any{"metric": MetricByID(f.Metric).ID}
	if len(f.Releases) > 0 {
		m["release"] = f.Releases
	}
	for k, v := range map[string]string{"namespace": f.Namespace,
		"project": f.Project, "branch": f.Branch, "company": f.Company, "person": f.Person} {
		if v != "" {
			m[k] = v
		}
	}
	if !f.From.IsZero() {
		m["from"] = f.From.Format("2006-01-02")
	}
	if !f.To.IsZero() {
		m["to"] = f.To.Format("2006-01-02")
	}
	return json.Marshal(m)
}

// source returns the rows matching the filter, for a FROM clause. For
// median metrics, the rows also carry rn, their rank by ttm within their
// group (partition, an SQL expression; "" for a single group), and n, the
// size of that group.
func (f Filter) source(partition string) (string, []any) {
	where, args := f.where()
	if !MetricByID(f.Metric).Median {
		return "events WHERE " + where, args
	}
	if partition != "" {
		partition = "PARTITION BY " + partition
	}
	return fmt.Sprintf(`(SELECT *, ROW_NUMBER() OVER (%[1]s ORDER BY ttm) AS rn, COUNT(*) OVER (%[1]s) AS n
		FROM events WHERE %[2]s)`, partition, where), args
}

func (f Filter) where() (string, []any) {
	m := MetricByID(f.Metric)
	conds := []string{"kind = ?"}
	args := []any{m.kind}
	if m.where != "" {
		conds = append(conds, m.where)
	}
	add := func(cond string, v any) {
		conds = append(conds, cond)
		args = append(args, v)
	}
	if len(f.Releases) > 0 {
		conds = append(conds, "release IN (?"+strings.Repeat(", ?", len(f.Releases)-1)+")")
		for _, r := range f.Releases {
			args = append(args, r)
		}
	}
	if !f.From.IsZero() {
		add("date >= ?", f.From.Unix())
	}
	if !f.To.IsZero() {
		add("date < ?", f.To.Unix())
	}
	if f.Namespace != "" {
		add("namespace = ?", f.Namespace)
	}
	if f.Project != "" {
		add("project = ?", f.Project)
	}
	if f.Branch != "" {
		add("branch = ?", f.Branch)
	}
	if f.Company != "" {
		add("company = ?", f.Company)
	}
	if f.Person != "" {
		add("person_key = ?", f.Person)
	}
	return strings.Join(conds, " AND "), args
}

// Engine runs queries and caches their results until the data changes.
type Engine struct {
	db *sql.DB

	mu      sync.Mutex
	version string
	checked time.Time
	cache   map[string][]byte
}

func New(db *sql.DB) *Engine {
	return &Engine{db: db, cache: map[string][]byte{}}
}

// Version returns the current data version (checked at most every 10s).
func (e *Engine) Version(ctx context.Context) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if time.Since(e.checked) < 10*time.Second {
		return e.version
	}
	var v string
	if err := e.db.QueryRowContext(ctx, `SELECT value FROM sync_state WHERE key = 'data_version'`).Scan(&v); err != nil {
		v = ""
	}
	if v != e.version {
		e.cache = map[string][]byte{}
		e.version = v
	}
	e.checked = time.Now()
	return v
}

func cached[T any](ctx context.Context, e *Engine, key string, fn func() (T, error)) (T, error) {
	e.Version(ctx)
	e.mu.Lock()
	b, ok := e.cache[key]
	e.mu.Unlock()
	var out T
	if ok && json.Unmarshal(b, &out) == nil {
		return out, nil
	}
	out, err := fn()
	if err != nil {
		return out, err
	}
	if b, err := json.Marshal(out); err == nil {
		e.mu.Lock()
		if len(e.cache) > 5000 {
			e.cache = map[string][]byte{}
		}
		e.cache[key] = b
		e.mu.Unlock()
	}
	return out, nil
}

func cacheKey(parts ...any) string {
	b, _ := json.Marshal(parts)
	return string(b)
}

// Row is one line of a ranking.
type Row struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Value int64  `json:"value"`
	// Count is the number of events behind Value, for median metrics.
	Count int64  `json:"count,omitempty"`
	Votes *Votes `json:"votes,omitempty"`
}

// Votes breaks review votes down by value.
type Votes struct {
	M2 int64 `json:"-2"`
	M1 int64 `json:"-1"`
	P1 int64 `json:"+1"`
	P2 int64 `json:"+2"`
}

// Positive returns the share of +1 and +2 votes, from 0 to 100.
func (v Votes) Positive() float64 {
	total := v.M2 + v.M1 + v.P1 + v.P2
	if total == 0 {
		return 0
	}
	return float64(v.P1+v.P2) * 100 / float64(total)
}

// Groupings for Top.
const (
	ByCompany = "company"
	ByPerson  = "person"
	ByProject = "project"
	ByRelease = "release"
)

// Top ranks companies, people, projects or releases by the filter's metric.
// limit <= 0 returns every row.
func (e *Engine) Top(ctx context.Context, f Filter, by string, limit int) ([]Row, error) {
	return cached(ctx, e, cacheKey("top", f, by, limit), func() ([]Row, error) {
		var key, name string
		switch by {
		case ByCompany:
			key, name = "company", "company"
		case ByPerson:
			key, name = "person_key", "MAX(person_name)"
		case ByProject:
			key, name = "project", "project"
		case ByRelease:
			key, name = "release", "release"
		default:
			return nil, fmt.Errorf("unknown grouping %q", by)
		}
		from, args := f.source(key)
		m := MetricByID(f.Metric)
		votes := m.kind == "review" && (by == ByPerson || by == ByCompany || by == ByProject && f.Person != "")
		extra := ""
		if votes {
			extra += ", SUM(value = -2), SUM(value = -1), SUM(value = 1), SUM(value = 2)"
		}
		order := "v DESC"
		if m.Median {
			extra += ", COUNT(*)"
			order = "v"
		}
		q := fmt.Sprintf(`SELECT %s, %s, %s AS v%s FROM %s GROUP BY %s HAVING v > 0 ORDER BY %s, 1`,
			key, name, m.expr, extra, from, key, order)
		if limit > 0 {
			q += fmt.Sprintf(" LIMIT %d", limit)
		}
		rows, err := e.db.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []Row{}
		for rows.Next() {
			var r Row
			dest := []any{&r.Key, &r.Name, &r.Value}
			if votes {
				r.Votes = &Votes{}
				dest = append(dest, &r.Votes.M2, &r.Votes.M1, &r.Votes.P1, &r.Votes.P2)
			}
			if m.Median {
				dest = append(dest, &r.Count)
			}
			if err := rows.Scan(dest...); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	})
}

// Change is one Gerrit change and the filter's metric on it.
type Change struct {
	Number  int64     `json:"number"`
	Project string    `json:"project"`
	Subject string    `json:"subject"`
	Date    time.Time `json:"date"`
	Value   int64     `json:"value"`
}

// Changes lists the changes behind the filter's metric, most recent first.
func (e *Engine) Changes(ctx context.Context, f Filter, limit int) ([]Change, error) {
	return cached(ctx, e, cacheKey("changes", f, limit), func() ([]Change, error) {
		from, args := f.source("change")
		rows, err := e.db.QueryContext(ctx, fmt.Sprintf(`SELECT x.change, x.project, COALESCE(c.subject, ''), x.d, x.v
			FROM (SELECT change, MAX(project) AS project, MAX(date) AS d, %s AS v FROM %s
				GROUP BY change ORDER BY d DESC, change DESC LIMIT %d) x
			LEFT JOIN changes c ON c.number = x.change
			ORDER BY x.d DESC, x.change DESC`, MetricByID(f.Metric).expr, from, limit), args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []Change{}
		for rows.Next() {
			var c Change
			var d int64
			if err := rows.Scan(&c.Number, &c.Project, &c.Subject, &d, &c.Value); err != nil {
				return nil, err
			}
			c.Date = time.Unix(d, 0).UTC()
			out = append(out, c)
		}
		return out, rows.Err()
	})
}

// Summary gives the headline numbers for a filter.
type Summary struct {
	Value     int64 `json:"value"`
	People    int64 `json:"people"`
	Companies int64 `json:"companies"`
	Projects  int64 `json:"projects"`
}

func (e *Engine) Summary(ctx context.Context, f Filter) (Summary, error) {
	return cached(ctx, e, cacheKey("summary", f), func() (Summary, error) {
		from, args := f.source("")
		var s Summary
		err := e.db.QueryRowContext(ctx, fmt.Sprintf(`SELECT %s, COUNT(DISTINCT person_key),
			COUNT(DISTINCT company), COUNT(DISTINCT project) FROM %s`,
			MetricByID(f.Metric).expr, from), args...).Scan(&s.Value, &s.People, &s.Companies, &s.Projects)
		return s, err
	})
}

// Point is one bucket of a timeline.
type Point struct {
	Bucket string `json:"bucket"`
	Value  int64  `json:"value"`
}

// Timeline buckets the metric by "day", "week" or "month".
func (e *Engine) Timeline(ctx context.Context, f Filter, bucket string) ([]Point, error) {
	return cached(ctx, e, cacheKey("timeline", f, bucket), func() ([]Point, error) {
		format := "%Y-%m"
		switch bucket {
		case "day":
			format = "%Y-%m-%d"
		case "week":
			format = "%Y-W%W"
		}
		b := fmt.Sprintf("strftime('%s', date, 'unixepoch')", format)
		from, args := f.source(b)
		rows, err := e.db.QueryContext(ctx, fmt.Sprintf(`SELECT %s AS b, %s
			FROM %s GROUP BY b ORDER BY b`, b, MetricByID(f.Metric).expr, from), args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		got := []Point{}
		for rows.Next() {
			var p Point
			if err := rows.Scan(&p.Bucket, &p.Value); err != nil {
				return nil, err
			}
			got = append(got, p)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return fillGaps(got, bucket), nil
	})
}

// bucketOf formats t like the SQLite strftime used for each bucket size
// (%W: week of the year, weeks start on Monday, days before the first
// Monday are in week 00).
func bucketOf(t time.Time, bucket string) string {
	switch bucket {
	case "day":
		return t.Format("2006-01-02")
	case "week":
		monday0 := (int(t.Weekday()) + 6) % 7
		return fmt.Sprintf("%d-W%02d", t.Year(), (t.YearDay()-1+7-monday0)/7)
	default:
		return t.Format("2006-01")
	}
}

// fillGaps adds zero points for empty buckets between the first and the
// last one, so that bars stay evenly spaced in time.
func fillGaps(points []Point, bucket string) []Point {
	if len(points) < 2 {
		return points
	}
	layout, step := "2006-01", func(t time.Time) time.Time { return t.AddDate(0, 1, 0) }
	switch bucket {
	case "day":
		layout, step = "2006-01-02", func(t time.Time) time.Time { return t.AddDate(0, 0, 1) }
	case "week":
		step = func(t time.Time) time.Time { return t.AddDate(0, 0, 1) }
	}
	values := map[string]int64{}
	for _, p := range points {
		values[p.Bucket] = p.Value
	}
	var start time.Time
	if bucket == "week" {
		// Walk days and emit each new week label once.
		var y, w int
		fmt.Sscanf(points[0].Bucket, "%d-W%d", &y, &w)
		start = time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 7*w-7)
	} else {
		var err error
		if start, err = time.Parse(layout, points[0].Bucket); err != nil {
			return points
		}
	}
	last := points[len(points)-1].Bucket
	out := []Point{}
	seen := map[string]bool{}
	for t := start; len(out) < 100000; t = step(t) {
		b := bucketOf(t, bucket)
		if b < points[0].Bucket || seen[b] {
			continue
		}
		seen[b] = true
		out = append(out, Point{Bucket: b, Value: values[b]})
		if b == last {
			break
		}
	}
	return out
}

// Release is a release name with its end date.
type Release struct {
	Name string    `json:"name"`
	End  time.Time `json:"end"`
}

// Releases returns releases that have events, most recent first.
func (e *Engine) Releases(ctx context.Context) ([]Release, error) {
	return cached(ctx, e, "releases", func() ([]Release, error) {
		rows, err := e.db.QueryContext(ctx, `SELECT name, end_date FROM releases
			WHERE name IN (SELECT DISTINCT release FROM events) ORDER BY end_date DESC`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []Release{}
		for rows.Next() {
			var r Release
			var end int64
			if err := rows.Scan(&r.Name, &end); err != nil {
				return nil, err
			}
			r.End = time.Unix(end, 0).UTC()
			out = append(out, r)
		}
		return out, rows.Err()
	})
}

// CurrentRelease is the release containing now, or the latest with events.
func (e *Engine) CurrentRelease(ctx context.Context) (string, error) {
	rels, err := e.Releases(ctx)
	if err != nil || len(rels) == 0 {
		return "", err
	}
	now := time.Now()
	current := rels[0].Name
	for _, r := range rels {
		if r.End.After(now) {
			current = r.Name
		}
	}
	return current, nil
}

// Names lists distinct values of a column for filter suggestions.
func (e *Engine) Names(ctx context.Context, column string) ([]string, error) {
	switch column {
	case "company", "project", "namespace", "branch":
	default:
		return nil, fmt.Errorf("unknown column %q", column)
	}
	return cached(ctx, e, cacheKey("names", column), func() ([]string, error) {
		rows, err := e.db.QueryContext(ctx, fmt.Sprintf(`SELECT DISTINCT %s FROM events ORDER BY 1`, column))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rows.Err()
	})
}

// PersonName returns the display name of a person key ("" if unknown).
func (e *Engine) PersonName(ctx context.Context, key string) string {
	name, _ := cached(ctx, e, cacheKey("person", key), func() (string, error) {
		var n string
		err := e.db.QueryRowContext(ctx, `SELECT person_name FROM events WHERE person_key = ? LIMIT 1`, key).Scan(&n)
		if err == sql.ErrNoRows {
			return "", nil
		}
		return n, err
	})
	return name
}

// Person is a person search result.
type Person struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Company string `json:"company"`
	// Email is the address that matched the query, if the query matched
	// an address rather than the name.
	Email  string `json:"email,omitempty"`
	Events int64  `json:"events"`
}

// SearchPeople finds people by name or email (case-insensitive substring),
// most active first.
func (e *Engine) SearchPeople(ctx context.Context, q string, limit int) ([]Person, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return []Person{}, nil
	}
	return cached(ctx, e, cacheKey("people", q, limit), func() ([]Person, error) {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%"
		rows, err := e.db.QueryContext(ctx, `SELECT person_key, name, company, emails, events FROM persons
			WHERE name LIKE ?1 ESCAPE '\' OR emails LIKE ?1 ESCAPE '\'
			ORDER BY (lower(name) = ?2) DESC, (lower(name) LIKE ?3 ESCAPE '\') DESC, events DESC, name
			LIMIT ?4`, like, q, strings.TrimPrefix(like, "%"), limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []Person{}
		for rows.Next() {
			var p Person
			var emails string
			if err := rows.Scan(&p.Key, &p.Name, &p.Company, &emails, &p.Events); err != nil {
				return nil, err
			}
			if !strings.Contains(strings.ToLower(p.Name), q) {
				for _, m := range strings.Fields(emails) {
					if strings.Contains(m, q) {
						p.Email = m
						break
					}
				}
			}
			out = append(out, p)
		}
		return out, rows.Err()
	})
}

// AffiliationChange is a company change from default_data.
type AffiliationChange struct {
	Person string    `json:"person"`
	Key    string    `json:"key"`
	From   string    `json:"from"`
	To     string    `json:"to"`
	Date   time.Time `json:"date"`
}

// AffiliationChanges lists company changes, most recent first.
func (e *Engine) AffiliationChanges(ctx context.Context, limit int) ([]AffiliationChange, error) {
	return cached(ctx, e, cacheKey("affiliation", limit), func() ([]AffiliationChange, error) {
		rows, err := e.db.QueryContext(ctx, `
			SELECT p.name, p.id, a.company, b.company, a.end_date
			FROM stints a
			JOIN stints b ON b.person_id = a.person_id AND b.seq = a.seq + 1
			JOIN people p ON p.id = a.person_id
			WHERE a.end_date IS NOT NULL AND a.company != b.company
			ORDER BY a.end_date DESC LIMIT ?`, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []AffiliationChange{}
		for rows.Next() {
			var c AffiliationChange
			var id, end int64
			if err := rows.Scan(&c.Person, &id, &c.From, &c.To, &end); err != nil {
				return nil, err
			}
			c.Key = fmt.Sprintf("p:%d", id)
			c.Date = time.Unix(end, 0).UTC()
			out = append(out, c)
		}
		return out, rows.Err()
	})
}
