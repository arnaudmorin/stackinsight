// Package affiliation reads Stackalytics' default_data.json and decides
// which person and company an activity belongs to, following the rules of
// stackalytics/processor/user_processor.py so numbers stay comparable.
package affiliation

import (
	"encoding/json"
	"fmt"
	"time"
)

// Date is a default_data.json date ("2021-May-14"); null means "no end".
type Date struct{ time.Time }

func (d *Date) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		d.Time = time.Time{}
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s == "" {
		d.Time = time.Time{}
		return nil
	}
	t, err := time.ParseInLocation("2006-Jan-02", s, time.UTC)
	if err != nil {
		return fmt.Errorf("default_data date %q: %w", s, err)
	}
	d.Time = t
	return nil
}

// Stint is one company in a user's history. A zero End means "until now".
type Stint struct {
	Company string `json:"company_name"`
	End     Date   `json:"end_date"`
}

type User struct {
	Name        string   `json:"user_name"`
	LaunchpadID string   `json:"launchpad_id"`
	Emails      []string `json:"emails"`
	Stints      []Stint  `json:"companies"`
}

type Company struct {
	Name    string   `json:"company_name"`
	Domains []string `json:"domains"`
	Aliases []string `json:"aliases"`
}

type Release struct {
	Name    string `json:"release_name"`
	End     Date   `json:"end_date"`
	Project string `json:"project"`
}

// DefaultData is the subset of default_data.json used here.
type DefaultData struct {
	Users     []User    `json:"users"`
	Companies []Company `json:"companies"`
	Releases  []Release `json:"releases"`
}

// Parse decodes default_data.json.
func Parse(b []byte) (*DefaultData, error) {
	var d DefaultData
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("parsing default data: %w", err)
	}
	if len(d.Releases) == 0 {
		return nil, fmt.Errorf("parsing default data: no releases")
	}
	return &d, nil
}
