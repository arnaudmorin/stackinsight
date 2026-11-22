package affiliation

import (
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	Independent = "*independent"
	Robots      = "*robots"
)

// Person is a user profile from default_data.json.
type Person struct {
	ID          int // 1-based index in default_data users
	Name        string
	LaunchpadID string
	Emails      []string
	Stints      []Stint // company names normalised through aliases
}

// Resolver maps emails to people and companies, and dates to releases.
type Resolver struct {
	people   []*Person
	byEmail  map[string]*Person
	domains  map[string]string // email domain -> company
	names    map[string]string // normalised name or alias -> company
	releases []Release         // sorted by end date
}

// NewResolver indexes default data.
func NewResolver(d *DefaultData) *Resolver {
	r := &Resolver{
		byEmail: map[string]*Person{},
		domains: map[string]string{},
		names:   map[string]string{},
	}
	for _, c := range d.Companies {
		for _, dom := range c.Domains {
			if dom = strings.ToLower(strings.TrimSpace(dom)); dom != "" {
				r.domains[dom] = c.Name
			}
		}
		for _, a := range c.Aliases {
			r.names[NormalizeCompanyName(a)] = c.Name
		}
		r.names[NormalizeCompanyName(c.Name)] = c.Name
	}
	for i, u := range d.Users {
		p := &Person{
			ID:          i + 1,
			Name:        u.Name,
			LaunchpadID: u.LaunchpadID,
			Stints:      r.resolveAliases(u.Stints),
		}
		for _, e := range u.Emails {
			e = strings.ToLower(strings.TrimSpace(e))
			if e == "" {
				continue
			}
			p.Emails = append(p.Emails, e)
			if _, dup := r.byEmail[e]; !dup {
				r.byEmail[e] = p
			}
		}
		r.people = append(r.people, p)
	}
	r.releases = append(r.releases, d.Releases...)
	sort.SliceStable(r.releases, func(i, j int) bool { return r.releases[i].End.Before(r.releases[j].End.Time) })
	return r
}

// People returns every profile, in default_data order.
func (r *Resolver) People() []*Person { return r.people }

// Releases returns the releases sorted by end date.
func (r *Resolver) Releases() []Release { return r.releases }

// PersonByEmail returns the profile owning one of the emails (checked in
// order), or nil.
func (r *Resolver) PersonByEmail(emails ...string) *Person {
	for _, e := range emails {
		if p := r.byEmail[strings.ToLower(strings.TrimSpace(e))]; p != nil {
			return p
		}
	}
	return nil
}

// CompanyAt returns the company an activity at time t belongs to.
//
// Profiles from default_data are authoritative ("static" in Stackalytics):
// the first stint ending after t wins, otherwise the last stint, even if
// the email belongs to another company's domain. Without a profile, the
// email domain decides (longest suffix first), then *independent.
func (r *Resolver) CompanyAt(p *Person, emails []string, t time.Time) string {
	if p != nil && len(p.Stints) > 0 {
		for _, s := range p.Stints {
			if !s.End.IsZero() && t.Before(s.End.Time) {
				return s.Company
			}
		}
		return p.Stints[len(p.Stints)-1].Company
	}
	for _, e := range emails {
		if c := r.CompanyByEmail(e); c != "" {
			return c
		}
	}
	return Independent
}

// CompanyByEmail maps an email domain to a company, preferring the longest
// matching suffix ("mxw.nes.nec.co.jp" matches "nec.co.jp"); "" if none.
func (r *Resolver) CompanyByEmail(email string) string {
	_, domain, ok := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	if !ok || domain == "" {
		return ""
	}
	parts := strings.Split(domain, ".")
	for i := 0; i < len(parts)-1; i++ {
		if c, ok := r.domains[strings.Join(parts[i:], ".")]; ok {
			return c
		}
	}
	return ""
}

// ReleaseAt returns the release an activity at time t belongs to: the first
// release ending strictly after t (an activity on the end date counts for
// the next release), or the last release.
func (r *Resolver) ReleaseAt(t time.Time) string {
	i := sort.Search(len(r.releases), func(i int) bool { return r.releases[i].End.After(t) })
	if i >= len(r.releases) {
		i = len(r.releases) - 1
	}
	return r.releases[i].Name
}

// resolveAliases maps company names of a user history to canonical
// company names and merges consecutive stints at the same company
// (user_processor.resolve_companies_aliases).
func (r *Resolver) resolveAliases(stints []Stint) []Stint {
	var out []Stint
	for i := len(stints) - 1; i >= 0; i-- {
		s := stints[i]
		name, ok := r.names[NormalizeCompanyName(s.Company)]
		if !ok {
			name = normalizeDraft(s.Company)
		}
		if len(out) > 0 && out[len(out)-1].Company == name {
			continue
		}
		s.Company = name
		out = append(out, s)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

var (
	badSuffixes = regexp.MustCompile(
		`(?i)(\b(Ltd|Pvt|Inc|GmbH|AG|Corporation|Corp|Company|Co|Group|Srl|Limited|LLC|IT)\b)` +
			`|((^|\s)(S\.p\.A\.|s\.r\.o\.|L\.P\.|B\.V\.|K\.K\.|d\.o\.o\.))`)
	spaces = regexp.MustCompile(`\s+`)
)

// NormalizeCompanyName mirrors utils.normalize_company_name: drop legal
// suffixes, keep lower-cased letters and digits.
func NormalizeCompanyName(name string) string {
	name = badSuffixes.ReplaceAllString(name, "")
	var b strings.Builder
	for _, c := range name {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			b.WriteRune(unicode.ToLower(c))
		}
	}
	return b.String()
}

func normalizeDraft(name string) string {
	return spaces.ReplaceAllString(strings.ReplaceAll(name, ",", " "), " ")
}
