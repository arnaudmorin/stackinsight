// Package web serves the dashboard and the JSON API.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"stackinsight/internal/metrics"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Server is the HTTP handler.
type Server struct {
	m    *metrics.Engine
	tmpl *template.Template
	mux  *http.ServeMux
	log  *slog.Logger
}

func New(m *metrics.Engine) (*Server, error) {
	tmpl, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	s := &Server{m: m, tmpl: tmpl, mux: http.NewServeMux(), log: slog.Default()}
	static, _ := fs.Sub(staticFS, "static")
	s.mux.Handle("GET /static/", cacheStatic(http.StripPrefix("/static/", http.FileServerFS(static))))
	s.mux.HandleFunc("GET /{$}", s.index)
	s.mux.HandleFunc("GET /affiliations", s.affiliations)
	s.mux.HandleFunc("GET /people", s.people)
	s.mux.HandleFunc("GET /api/v1/people", s.apiPeople)
	s.mux.HandleFunc("GET /api/v1/summary", s.apiSummary)
	s.mux.HandleFunc("GET /api/v1/top", s.apiTop)
	s.mux.HandleFunc("GET /api/v1/timeline", s.apiTimeline)
	s.mux.HandleFunc("GET /api/v1/changes", s.apiChanges)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'")
	s.mux.ServeHTTP(w, r)
}

func cacheStatic(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		h.ServeHTTP(w, r)
	})
}

// filterFromQuery reads filters from the query string. The release
// parameter can be repeated. Absent, it means the current release; present
// with no release name (empty or "all"), every release.
func (s *Server) filterFromQuery(ctx context.Context, q url.Values) (metrics.Filter, error) {
	f := metrics.Filter{
		Metric:    metrics.MetricByID(q.Get("metric")).ID,
		Namespace: q.Get("namespace"),
		Project:   q.Get("project"),
		Branch:    q.Get("branch"),
		Company:   q.Get("company"),
		Person:    q.Get("person"),
	}
	seen := map[string]bool{}
	for _, r := range q["release"] {
		if r != "" && r != "all" && !seen[r] {
			seen[r] = true
			f.Releases = append(f.Releases, r)
		}
	}
	if !q.Has("release") {
		cur, err := s.m.CurrentRelease(ctx)
		if err != nil {
			return f, err
		}
		if cur != "" {
			f.Releases = []string{cur}
		}
	}
	for name, dst := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse("2006-01-02", v)
			if err != nil {
				return f, fmt.Errorf("bad %s date %q, want YYYY-MM-DD", name, v)
			}
			*dst = t
		}
	}
	if !f.To.IsZero() {
		f.To = f.To.AddDate(0, 0, 1) // the "to" date is inclusive
	}
	return f, nil
}

func (s *Server) bucket(f metrics.Filter) string {
	if len(f.Releases) == 0 {
		if !f.From.IsZero() && (f.To.IsZero() || f.To.Sub(f.From) < 400*24*time.Hour) {
			return "week"
		}
		return "month"
	}
	if len(f.Releases) > 2 {
		return "month"
	}
	return "week"
}

type pageData struct {
	Title        string
	Filter       metrics.Filter
	Query        url.Values
	Metric       metrics.Metric
	Metrics      []metrics.Metric
	Releases     []metrics.Release
	Companies    []string
	Projects     []string
	Summary      metrics.Summary
	TopCompanies []metrics.Row
	TopPeople    []metrics.Row
	TopProjects  []metrics.Row
	Changes      []metrics.Change
	ChartJSON    template.JS
	PersonName   string
	Version      string
	Error        string
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	f, err := s.filterFromQuery(ctx, q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d := pageData{Filter: f, Query: q, Metric: metrics.MetricByID(f.Metric), Metrics: metrics.Metrics}
	d.Version = s.m.Version(ctx)

	fail := func(err error) {
		s.log.Error("page", "url", r.URL.String(), "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
	if d.Releases, err = s.m.Releases(ctx); err != nil {
		fail(err)
		return
	}
	if d.Companies, err = s.m.Names(ctx, "company"); err != nil {
		fail(err)
		return
	}
	if d.Projects, err = s.m.Names(ctx, "project"); err != nil {
		fail(err)
		return
	}
	if d.Summary, err = s.m.Summary(ctx, f); err != nil {
		fail(err)
		return
	}
	if d.TopCompanies, err = s.m.Top(ctx, f, metrics.ByCompany, 0); err != nil {
		fail(err)
		return
	}
	if d.TopPeople, err = s.m.Top(ctx, f, metrics.ByPerson, 100); err != nil {
		fail(err)
		return
	}
	if d.TopProjects, err = s.m.Top(ctx, f, metrics.ByProject, 50); err != nil {
		fail(err)
		return
	}
	if f.Person != "" || f.Company != "" || f.Project != "" {
		if d.Changes, err = s.m.Changes(ctx, f, 100); err != nil {
			fail(err)
			return
		}
	}
	timeline, err := s.m.Timeline(ctx, f, s.bucket(f))
	if err != nil {
		fail(err)
		return
	}

	switch {
	case f.Person != "":
		d.PersonName = s.m.PersonName(ctx, f.Person)
		d.Title = d.PersonName
	case f.Company != "":
		d.Title = f.Company
	case f.Project != "":
		d.Title = f.Project
	default:
		d.Title = "OpenStack contributions"
	}

	chart := map[string]any{
		"metric":    d.Metric.Label,
		"unit":      d.Metric.Unit,
		"timeline":  timeline,
		"companies": topN(d.TopCompanies, 12, d.Metric.Median),
	}
	b, _ := json.Marshal(chart)
	d.ChartJSON = template.JS(b)

	s.render(w, r, "index.html", d)
}

// topN keeps the first n rows and sums the rest into "Others" (dropped
// for medians, which do not add up).
func topN(rows []metrics.Row, n int, median bool) []metrics.Row {
	if len(rows) <= n {
		return rows
	}
	if median {
		return rows[:n]
	}
	out := append([]metrics.Row{}, rows[:n]...)
	var rest int64
	for _, r := range rows[n:] {
		rest += r.Value
	}
	return append(out, metrics.Row{Key: "", Name: fmt.Sprintf("Others (%d)", len(rows)-n), Value: rest})
}

func (s *Server) affiliations(w http.ResponseWriter, r *http.Request) {
	changes, err := s.m.AffiliationChanges(r.Context(), 300)
	if err != nil {
		s.log.Error("affiliations", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.render(w, r, "affiliations.html", map[string]any{
		"Title":   "Affiliation changes",
		"Changes": changes,
		"Version": s.m.Version(r.Context()),
	})
}

// people renders person search suggestions; their links keep the other
// filters of the query.
func (s *Server) people(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	term := q.Get("q")
	q.Del("q")
	found, err := s.m.SearchPeople(r.Context(), term, 15)
	if err != nil {
		s.log.Error("people", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.render(w, r, "people.html", map[string]any{"Query": q, "Term": term, "People": found})
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		s.log.Error("render", "template", name, "error", err)
	}
}

// API ------------------------------------------------------------------------

func (s *Server) writeJSON(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(v)
}

func (s *Server) apiSummary(w http.ResponseWriter, r *http.Request) {
	f, err := s.filterFromQuery(r.Context(), r.URL.Query())
	if err != nil {
		s.writeJSON(w, nil, err)
		return
	}
	sum, err := s.m.Summary(r.Context(), f)
	s.writeJSON(w, map[string]any{"filter": f, "summary": sum}, err)
}

func (s *Server) apiTop(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := s.filterFromQuery(r.Context(), q)
	if err != nil {
		s.writeJSON(w, nil, err)
		return
	}
	by := q.Get("by")
	if by == "" {
		by = metrics.ByCompany
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	rows, err := s.m.Top(r.Context(), f, by, limit)
	s.writeJSON(w, map[string]any{"filter": f, "by": by, "rows": rows}, err)
}

func (s *Server) apiPeople(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	found, err := s.m.SearchPeople(r.Context(), r.URL.Query().Get("q"), limit)
	s.writeJSON(w, map[string]any{"people": found}, err)
}

func (s *Server) apiTimeline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := s.filterFromQuery(r.Context(), q)
	if err != nil {
		s.writeJSON(w, nil, err)
		return
	}
	bucket := q.Get("bucket")
	if bucket == "" {
		bucket = s.bucket(f)
	}
	points, err := s.m.Timeline(r.Context(), f, bucket)
	s.writeJSON(w, map[string]any{"filter": f, "bucket": bucket, "points": points}, err)
}

func (s *Server) apiChanges(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := s.filterFromQuery(r.Context(), q)
	if err != nil {
		s.writeJSON(w, nil, err)
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	changes, err := s.m.Changes(r.Context(), f, limit)
	s.writeJSON(w, map[string]any{"filter": f, "changes": changes}, err)
}

// Template helpers -------------------------------------------------------------

var funcs = template.FuncMap{
	"num": num,
	"pct": func(v, total int64) string {
		if total == 0 {
			return "–"
		}
		return strconv.FormatFloat(float64(v)*100/float64(total), 'f', 1, 64) + "%"
	},
	"bar": func(v, max int64) string {
		if max == 0 {
			return "0"
		}
		return strconv.FormatFloat(float64(v)*100/float64(max), 'f', 1, 64)
	},
	// set returns the current query string with each key set to its
	// value; an empty value removes the key.
	"set": func(q url.Values, kv ...string) template.URL {
		n := url.Values{}
		for k, v := range q {
			n[k] = append([]string(nil), v...)
		}
		for i := 0; i+1 < len(kv); i += 2 {
			if kv[i+1] == "" {
				n.Del(kv[i])
			} else {
				n.Set(kv[i], kv[i+1])
			}
		}
		return template.URL("/?" + n.Encode())
	},
	"inc": func(i int) int { return i + 1 },
	"changeURL": func(c metrics.Change) string {
		return fmt.Sprintf("https://review.opendev.org/c/%s/+/%d", c.Project, c.Number)
	},
	// dict3 bundles the arguments of the "table" template.
	"dict3": func(q url.Values, param string, m metrics.Metric, rows []metrics.Row, total int64) map[string]any {
		return map[string]any{"Query": q, "Param": param, "Metric": m, "Rows": rows, "Total": total}
	},
	// val formats a value of metric m.
	"val": func(m metrics.Metric, v int64) string {
		if m.Unit == "duration" {
			return duration(v)
		}
		return num(v)
	},
	// maxValue is the largest value of the rows, for their meters.
	"maxValue": func(rows []metrics.Row) int64 {
		var m int64
		for _, r := range rows {
			m = max(m, r.Value)
		}
		return m
	},
	"releaseLabel": func(f metrics.Filter) string {
		if len(f.Releases) == 0 {
			return "all releases"
		}
		return strings.Join(f.Releases, ", ")
	},
	"releaseSummary": func(f metrics.Filter) string {
		switch n := len(f.Releases); {
		case n == 0:
			return "All releases"
		case n <= 2:
			return strings.Join(f.Releases, ", ")
		default:
			return strconv.Itoa(n) + " releases"
		}
	},
	"has": func(list []string, s string) bool {
		for _, v := range list {
			if v == s {
				return true
			}
		}
		return false
	},
}

// num formats an integer with its digits in groups of three.
func num(v int64) string {
	s := strconv.FormatInt(v, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteRune(' ')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// duration formats seconds as minutes, hours or days.
func duration(sec int64) string {
	switch h := float64(sec) / 3600; {
	case sec < 3600:
		return strconv.FormatInt(sec/60, 10) + " min"
	case h < 48:
		return strconv.FormatFloat(h, 'f', 1, 64) + " h"
	default:
		return strconv.FormatFloat(h/24, 'f', 1, 64) + " d"
	}
}
