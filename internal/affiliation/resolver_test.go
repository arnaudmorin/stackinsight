package affiliation

import (
	"os"
	"testing"
	"time"
)

func date(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

func mustParse(t *testing.T, s string) *DefaultData {
	t.Helper()
	d, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

const sample = `{
  "users": [
    {"user_name": "John Doe", "launchpad_id": "john_doe",
     "emails": ["johndoe@gmail.com", "JohnDoe@nec.co.jp"],
     "companies": [
       {"company_name": "*independent", "end_date": "2009-Feb-13"},
       {"company_name": "NEC", "end_date": null}
     ]},
    {"user_name": "Mover", "emails": ["mover@example.org"],
     "companies": [
       {"company_name": "Red Hat, Inc.", "end_date": "2020-Jan-01"},
       {"company_name": "RedHat", "end_date": "2021-Jan-01"},
       {"company_name": "OVH", "end_date": null}
     ]},
    {"user_name": "Zuul", "emails": ["zuul@opendev.org"],
     "companies": [{"company_name": "*robots", "end_date": null}]}
  ],
  "companies": [
    {"company_name": "NEC", "domains": ["nec.co.jp", "nec.com"]},
    {"company_name": "IBM", "domains": ["ibm.com"]},
    {"company_name": "Red Hat", "domains": ["redhat.com"], "aliases": ["RedHat"]},
    {"company_name": "OVH", "domains": ["ovhcloud.com", "corp.ovh.com"]},
    {"company_name": "OVH Telecom", "domains": ["ovh.com"]}
  ],
  "releases": [
    {"release_name": "prehistory", "end_date": "2010-Jan-01"},
    {"release_name": "Austin", "end_date": "2010-Oct-21"},
    {"release_name": "Bexar", "end_date": "2011-Feb-03"}
  ]
}`

// Cases ported from stackalytics/tests/unit/test_record_processor.py.
func TestCompanyByEmail(t *testing.T) {
	r := NewResolver(mustParse(t, sample))
	tests := map[string]string{
		"jdoe@ibm.com":           "IBM", // mapped
		"man@mxw.nes.nec.co.jp":  "NEC", // long suffix
		"man@mxw.nes.nec.com":    "NEC", // long suffix, second domain
		"foo@boo.com":            "",    // not mapped
		"someone@corp.ovh.com":   "OVH", // longest suffix wins over ovh.com
		"someone@ovh.com":        "OVH Telecom",
		"not-an-email":           "",
		"UPPER@IBM.COM":          "IBM",
		"x@com":                  "",
		"trailing@ibm.com.evil.": "",
	}
	for email, want := range tests {
		if got := r.CompanyByEmail(email); got != want {
			t.Errorf("CompanyByEmail(%q) = %q, want %q", email, got, want)
		}
	}
}

func TestCompanyAt(t *testing.T) {
	r := NewResolver(mustParse(t, sample))

	john := r.PersonByEmail("johndoe@nec.co.jp") // case-insensitive
	if john == nil || john.Name != "John Doe" {
		t.Fatalf("PersonByEmail: got %+v", john)
	}
	mover := r.PersonByEmail("unknown@x.org", "mover@example.org")
	if mover == nil || mover.Name != "Mover" {
		t.Fatalf("PersonByEmail fallback to second email: got %+v", mover)
	}

	tests := []struct {
		name   string
		p      *Person
		emails []string
		at     time.Time
		want   string
	}{
		{"before first end date", john, nil, date("2009-02-12"), "*independent"},
		{"on the end date, next stint", john, nil, date("2009-02-13"), "NEC"},
		{"open last stint", john, nil, date("2025-01-01"), "NEC"},
		// test_process_commit_existing_user_new_email_known_company_static:
		// a default_data profile wins over the email domain.
		{"profile wins over email domain", john, []string{"johndoe@ibm.com"}, date("2025-01-01"), "NEC"},
		{"alias normalised", mover, nil, date("2019-06-01"), "Red Hat"},
		{"merged consecutive alias stints", mover, nil, date("2020-06-01"), "Red Hat"},
		{"after all stints", mover, nil, date("2024-01-01"), "OVH"},
		{"no profile, domain", nil, []string{"a@gmail.com", "a@ibm.com"}, date("2024-01-01"), "IBM"},
		{"no profile, no domain", nil, []string{"a@gmail.com"}, date("2024-01-01"), Independent},
		{"robots", r.PersonByEmail("zuul@opendev.org"), nil, date("2024-01-01"), Robots},
	}
	for _, tt := range tests {
		if got := r.CompanyAt(tt.p, tt.emails, tt.at); got != tt.want {
			t.Errorf("%s: CompanyAt = %q, want %q", tt.name, got, tt.want)
		}
	}

	if n := len(mover.Stints); n != 2 {
		t.Errorf("mover stints = %+v, want Red Hat merged into one stint then OVH", mover.Stints)
	}
}

func TestReleaseAt(t *testing.T) {
	r := NewResolver(mustParse(t, sample))
	tests := map[string]string{
		"2009-06-01": "prehistory",
		"2010-10-20": "Austin",
		"2010-10-21": "Bexar", // end date belongs to the next release
		"2011-01-01": "Bexar",
		"2030-01-01": "Bexar", // beyond the last release
	}
	for d, want := range tests {
		if got := r.ReleaseAt(date(d)); got != want {
			t.Errorf("ReleaseAt(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestNormalizeCompanyName(t *testing.T) {
	tests := map[string]string{
		"Red Hat, Inc.":          "redhat",
		"Mirantis Inc":           "mirantis",
		"Telecom Italia S.p.A.":  "telecomitalia",
		"Société Générale":       "sociétégénérale",
		"Cisco Systems, Co.":     "ciscosystems",
		"Internet Initiative IT": "internetinitiative",
	}
	for in, want := range tests {
		if got := NormalizeCompanyName(in); got != want {
			t.Errorf("NormalizeCompanyName(%q) = %q, want %q", in, got, want)
		}
	}
}

// The real file from a stackalytics checkout next to this repository.
func TestRealDefaultData(t *testing.T) {
	b, err := os.ReadFile("../../../stackalytics/etc/default_data.json")
	if err != nil {
		t.Skip("stackalytics checkout not found:", err)
	}
	d, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	r := NewResolver(d)
	if len(r.People()) < 1000 || len(r.Releases()) < 30 {
		t.Fatalf("suspiciously small: %d people, %d releases", len(r.People()), len(r.Releases()))
	}
	// Any user of the file whose company changed: before the end date of
	// the first stint, the first company; on that date, the next one.
	var p *Person
	for _, candidate := range r.People() {
		if len(candidate.Stints) >= 2 && !candidate.Stints[0].End.IsZero() && len(candidate.Emails) > 0 {
			p = candidate
			break
		}
	}
	if p == nil {
		t.Fatal("no user with a company change")
	}
	if got := r.PersonByEmail(p.Emails[0]); got != p {
		t.Fatalf("PersonByEmail(%s) = %v", p.Emails[0], got)
	}
	end := p.Stints[0].End.Time
	if got := r.CompanyAt(p, nil, end.AddDate(0, 0, -1)); got != p.Stints[0].Company {
		t.Errorf("before the change: %q, want %q", got, p.Stints[0].Company)
	}
	if got := r.CompanyAt(p, nil, end); got != p.Stints[1].Company {
		t.Errorf("on the change date: %q, want %q", got, p.Stints[1].Company)
	}
	if got := r.ReleaseAt(date("2025-01-01")); got != "2025.1 Epoxy" {
		t.Errorf("ReleaseAt(2025-01-01) = %q", got)
	}
}
