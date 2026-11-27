package triage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/MJAZ93/AlwaysDevOPS/internal/source"
)

// Sample is one occurrence, already redacted.
type Sample struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// FP is everything known about one fingerprint (one kind of problem).
type FP struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind"`
	Source    string        `json:"source"`
	Title     string        `json:"title"`
	Tag       string        `json:"tag,omitempty"`
	Paths     []string      `json:"paths,omitempty"`
	FirstSeen time.Time     `json:"first_seen"`
	LastSeen  time.Time     `json:"last_seen"`
	Total     int           `json:"total"`
	Hours     map[int64]int `json:"hours"` // unix hour → count, 8 days
	Samples   []Sample      `json:"samples,omitempty"`
	Context   []string      `json:"context,omitempty"`
	Mailed    time.Time     `json:"mailed,omitempty"`
	MailedAt  int           `json:"mailed_total,omitempty"` // Total when last mailed
	Resolved  time.Time     `json:"resolved,omitempty"`     // zero while open
	Reopened  bool          `json:"reopened,omitempty"`
}

func (f *FP) countSince(from, to time.Time) int {
	n := 0
	for h, c := range f.Hours {
		t := time.Unix(h*3600, 0)
		if !t.Before(from.Truncate(time.Hour)) && t.Before(to) {
			n += c
		}
	}
	return n
}

// Incident is an ongoing P1 condition (service down, crash loop…): one mail when it opens,
// one when it closes.
type Incident struct {
	ID     string    `json:"id"`
	Title  string    `json:"title"`
	Detail string    `json:"detail,omitempty"`
	Opened time.Time `json:"opened"`
	Seen   time.Time `json:"seen"`
	Closed time.Time `json:"closed,omitempty"`
}

type ProbeState struct {
	OK     bool      `json:"ok"`
	Title  string    `json:"title,omitempty"`
	Since  time.Time `json:"since"`
	Detail string    `json:"detail,omitempty"`
}

// Day collects counters for the daily report; reset after each report.
type Day struct {
	Since    time.Time      `json:"since"`
	Lines    int            `json:"lines"`
	Ignored  int            `json:"ignored"`
	HTTP     map[string]int `json:"http"` // "2xx" → n
	Starts   int            `json:"starts"`
	Restarts int            `json:"restarts"`
	Mails    int            `json:"mails"`
	MailFail int            `json:"mail_fail"`
}

type State struct {
	FPs        map[string]*FP             `json:"fps"`
	Positions  map[string]source.Position `json:"positions"`
	Incidents  map[string]*Incident       `json:"incidents"`
	Probes     map[string]*ProbeState     `json:"probes"`
	LastDigest time.Time                  `json:"last_digest"`
	LastDaily  time.Time                  `json:"last_daily"`
	Seeded     bool                       `json:"seeded"` // history read once, silently
	Version    string                     `json:"version,omitempty"`
	StartedAt  time.Time                  `json:"started_at,omitempty"`
	Restarts   []time.Time                `json:"restarts,omitempty"`
	Day        Day                        `json:"day"`
}

func NewState() *State {
	return &State{
		FPs:       map[string]*FP{},
		Positions: map[string]source.Position{},
		Incidents: map[string]*Incident{},
		Probes:    map[string]*ProbeState{},
		Day:       Day{HTTP: map[string]int{}},
	}
}

func LoadState(dir string) (*State, error) {
	st := NewState()
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, err
	}
	if st.FPs == nil {
		st.FPs = map[string]*FP{}
	}
	if st.Positions == nil {
		st.Positions = map[string]source.Position{}
	}
	if st.Incidents == nil {
		st.Incidents = map[string]*Incident{}
	}
	if st.Probes == nil {
		st.Probes = map[string]*ProbeState{}
	}
	if st.Day.HTTP == nil {
		st.Day.HTTP = map[string]int{}
	}
	return st, nil
}

// Save writes atomically (temp file + rename), so a crash never leaves half a file.
func (st *State) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "state.json.tmp")
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "state.json"))
}
