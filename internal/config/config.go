// Package config reads the JSON file that describes one watched project:
// where its logs are, what to probe, what to ignore and who gets the e-mails.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// Duration is a time.Duration written as "30s", "6h", "7d" in JSON.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration must be a string like \"30s\": %w", err)
	}
	v, err := ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

// ParseDuration accepts Go durations plus a "d" (day) suffix: "7d", "1d12h".
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "d"); i > 0 {
		var days int
		if _, err := fmt.Sscanf(s[:i], "%d", &days); err != nil {
			return 0, fmt.Errorf("bad duration %q", s)
		}
		rest := time.Duration(0)
		if s[i+1:] != "" {
			r, err := time.ParseDuration(s[i+1:])
			if err != nil {
				return 0, fmt.Errorf("bad duration %q", s)
			}
			rest = r
		}
		return time.Duration(days)*24*time.Hour + rest, nil
	}
	return time.ParseDuration(s)
}

// Source is one log to read.
type Source struct {
	Name string `json:"name"`
	// Type: "journald" (Unit) or "file" (Path).
	Type string `json:"type"`
	Unit string `json:"unit,omitempty"`
	Path string `json:"path,omitempty"`
	// Format: "golog" (Go log package, gin, gorm, Go panics, systemd lines of the unit),
	// "nginx_access", "nginx_error", "postgres" or "plain".
	Format string `json:"format"`
	// Only keeps the lines that match (e.g. a shared nginx log: only this site's upstream).
	Only string `json:"only,omitempty"`

	OnlyRe *regexp.Regexp `json:"-"`
}

// Probe is a check run on a timer (live mode only).
type Probe struct {
	Name string `json:"name"`
	// Type: "http" (URL), "disk" (Path), "tls" (Host), "logfile" (Path, OK, Error, MaxAge).
	Type  string   `json:"type"`
	Every Duration `json:"every"`

	URL         string `json:"url,omitempty"`
	VersionPath string `json:"version_path,omitempty"` // dotted JSON path to the deployed version, e.g. "data.version"
	Fails       int    `json:"fails,omitempty"`        // consecutive failures before an incident (http)

	Path        string  `json:"path,omitempty"`
	WarnFreePct float64 `json:"warn_free_pct,omitempty"`
	MinFreePct  float64 `json:"min_free_pct,omitempty"`

	Host     string `json:"host,omitempty"`
	WarnDays int    `json:"warn_days,omitempty"`

	OK       string   `json:"ok,omitempty"`    // logfile: a line of a good run
	Error    string   `json:"error,omitempty"` // logfile: a line of a failed run
	MaxAge   Duration `json:"max_age,omitempty"`
	Severity string   `json:"severity,omitempty"` // "p1" or "p2" when it fails (default p2)

	OKRe    *regexp.Regexp `json:"-"`
	ErrorRe *regexp.Regexp `json:"-"`
}

// Ignore drops matching signals before triage. Match is a regexp over the raw text;
// Fingerprint silences one fingerprint id. Why is mandatory, so the list stays honest.
type Ignore struct {
	Match       string `json:"match,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Source      string `json:"source,omitempty"`
	Why         string `json:"why"`

	Re *regexp.Regexp `json:"-"`
}

type Repo struct {
	// Markers cut absolute build paths down to repository paths:
	// "/Users/me/x/backend/isup/a.go" with marker "backend/" → "backend/isup/a.go".
	Markers []string `json:"markers"`
	// Tags map a log tag ("[isup]", "r2-put:") to where to start looking.
	Tags map[string]string `json:"tags,omitempty"`
}

type Thresholds struct {
	Cooldown       Duration       `json:"cooldown"`         // same fingerprint mailed at most once per…
	EscalateFactor float64        `json:"escalate_factor"`  // …unless its count grew this many times
	SpikeFactor    float64        `json:"spike_factor"`     // hour count vs. the average hour of the last 7 days
	SpikeMin       int            `json:"spike_min"`        // and at least this many in the hour
	ResolvedAfter  Duration       `json:"resolved_after"`   // quiet this long → resolved
	RestartsP1     int            `json:"restarts_p1"`      // restarts within RestartWindow → crash loop
	RestartWindow  Duration       `json:"restart_window"`   //
	BurstPerMinute int            `json:"burst_per_minute"` // upstream/502/504 per minute → backend unreachable
	SlowHTTP       Duration       `json:"slow_http"`        // a request slower than this is "slow"
	SlowHTTPSkip   string         `json:"slow_http_skip"`   // routes that are long on purpose (streams)
	UrgentDelay    Duration       `json:"urgent_delay"`     // wait this long to gather context before a P1 mail
	ContextBefore  int            `json:"context_before"`   // lines kept before a sample
	ContextAfter   int            `json:"context_after"`    // lines kept after a sample
	ContextSkip    string         `json:"context_skip"`     // lines left out of the context (health checks…)
	ErrorWords     string         `json:"error_words"`      // golog/plain: a line is an error when it matches
	ContextNoise   string         `json:"context_noise"`    // also left out of the lines shown before a death
	ContextNoiseRe *regexp.Regexp `json:"-"`
	SlowHTTPSkipRe *regexp.Regexp `json:"-"`
	ContextSkipRe  *regexp.Regexp `json:"-"`
	ErrorWordsRe   *regexp.Regexp `json:"-"`
}

type Email struct {
	To            []string `json:"to"`
	SubjectPrefix string   `json:"subject_prefix"`
}

type Config struct {
	Project  string   `json:"project"`
	Timezone string   `json:"timezone"`
	DailyAt  string   `json:"daily_at"` // "07:30" local
	StateDir string   `json:"state_dir"`
	Email    Email    `json:"email"`
	Sources  []Source `json:"sources"`
	Probes   []Probe  `json:"probes"`
	Repo     Repo     `json:"repo"`
	Ignore   []Ignore `json:"ignore"`
	// Policy per signal kind: "p1" (mail now), "p2" (hourly digest when new or spiking),
	// "daily" (only in the daily report) or "ignore". Unset kinds use DefaultPolicy.
	Policy     map[string]string `json:"policy"`
	Thresholds Thresholds        `json:"thresholds"`

	Location *time.Location `json:"-"`
	DailyMin int            `json:"-"` // minutes after midnight
}

// DefaultPolicy — what each kind of signal does unless the config says otherwise.
var DefaultPolicy = map[string]string{
	"panic":     "p1",
	"oom":       "p1",
	"pg_fatal":  "p1",
	"error":     "p2",
	"http_5xx":  "p2",
	"exit":      "daily", // a crash loop is its own P1 incident; one exit is in the daily report
	"pg_error":  "p2",
	"upstream":  "daily",
	"slow_sql":  "daily",
	"slow_http": "daily",
	"probe":     "p2",
}

func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

func Parse(b []byte) (*Config, error) {
	c := &Config{}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return c, c.finish()
}

func (c *Config) finish() error {
	if c.Project == "" {
		return fmt.Errorf("config: project is required")
	}
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return fmt.Errorf("config: timezone: %w", err)
	}
	c.Location = loc
	if c.DailyAt == "" {
		c.DailyAt = "07:30"
	}
	var h, m int
	if _, err := fmt.Sscanf(c.DailyAt, "%d:%d", &h, &m); err != nil || h > 23 || m > 59 {
		return fmt.Errorf("config: daily_at must be HH:MM")
	}
	c.DailyMin = h*60 + m
	if c.StateDir == "" {
		c.StateDir = "/var/lib/golytics/" + strings.ToLower(c.Project)
	}
	if c.Email.SubjectPrefix == "" {
		c.Email.SubjectPrefix = "[" + c.Project + "]"
	}
	if c.Policy == nil {
		c.Policy = map[string]string{}
	}
	for k, v := range c.Policy {
		switch v {
		case "p1", "p2", "daily", "ignore":
		default:
			return fmt.Errorf("config: policy %s: %q is not p1/p2/daily/ignore", k, v)
		}
	}
	names := map[string]bool{}
	for i := range c.Sources {
		s := &c.Sources[i]
		if s.Name == "" || names[s.Name] {
			return fmt.Errorf("config: every source needs a unique name")
		}
		names[s.Name] = true
		switch s.Type {
		case "journald":
			if s.Unit == "" {
				return fmt.Errorf("config: source %s: unit is required", s.Name)
			}
		case "file":
			if s.Path == "" {
				return fmt.Errorf("config: source %s: path is required", s.Name)
			}
		default:
			return fmt.Errorf("config: source %s: type must be journald or file", s.Name)
		}
		switch s.Format {
		case "golog", "nginx_access", "nginx_error", "postgres", "plain":
		default:
			return fmt.Errorf("config: source %s: unknown format %q", s.Name, s.Format)
		}
		if s.OnlyRe, err = compile(s.Only); err != nil {
			return fmt.Errorf("config: source %s: only: %w", s.Name, err)
		}
	}
	for i := range c.Probes {
		p := &c.Probes[i]
		if p.Name == "" {
			return fmt.Errorf("config: every probe needs a name")
		}
		if p.Every.Duration == 0 {
			p.Every.Duration = map[string]time.Duration{"http": 30 * time.Second, "disk": 5 * time.Minute, "tls": 6 * time.Hour, "logfile": 30 * time.Minute}[p.Type]
		}
		if p.Fails == 0 {
			p.Fails = 3
		}
		if p.Severity == "" {
			p.Severity = "p2"
		}
		switch p.Type {
		case "http":
			if p.URL == "" {
				return fmt.Errorf("config: probe %s: url is required", p.Name)
			}
		case "disk":
			if p.Path == "" {
				p.Path = "/"
			}
			if p.WarnFreePct == 0 {
				p.WarnFreePct = 15
			}
			if p.MinFreePct == 0 {
				p.MinFreePct = 10
			}
		case "tls":
			if p.Host == "" {
				return fmt.Errorf("config: probe %s: host is required", p.Name)
			}
			if p.WarnDays == 0 {
				p.WarnDays = 14
			}
		case "logfile":
			if p.Path == "" || p.OK == "" && p.Error == "" {
				return fmt.Errorf("config: probe %s: path and ok or error are required", p.Name)
			}
			if p.OKRe, err = compile(p.OK); err != nil {
				return fmt.Errorf("config: probe %s: ok: %w", p.Name, err)
			}
			if p.ErrorRe, err = compile(p.Error); err != nil {
				return fmt.Errorf("config: probe %s: error: %w", p.Name, err)
			}
		default:
			return fmt.Errorf("config: probe %s: unknown type %q", p.Name, p.Type)
		}
	}
	for i := range c.Ignore {
		g := &c.Ignore[i]
		if g.Why == "" {
			return fmt.Errorf("config: ignore #%d: why is required", i+1)
		}
		if g.Match == "" && g.Fingerprint == "" {
			return fmt.Errorf("config: ignore #%d: match or fingerprint is required", i+1)
		}
		if g.Re, err = compile(g.Match); err != nil {
			return fmt.Errorf("config: ignore #%d: %w", i+1, err)
		}
	}
	t := &c.Thresholds
	def := func(d *Duration, v time.Duration) {
		if d.Duration == 0 {
			d.Duration = v
		}
	}
	def(&t.Cooldown, 6*time.Hour)
	def(&t.ResolvedAfter, 24*time.Hour)
	def(&t.RestartWindow, 10*time.Minute)
	def(&t.SlowHTTP, 5*time.Second)
	def(&t.UrgentDelay, 15*time.Second)
	if t.EscalateFactor == 0 {
		t.EscalateFactor = 10
	}
	if t.SpikeFactor == 0 {
		t.SpikeFactor = 5
	}
	if t.SpikeMin == 0 {
		t.SpikeMin = 10
	}
	if t.RestartsP1 == 0 {
		t.RestartsP1 = 3
	}
	if t.BurstPerMinute == 0 {
		t.BurstPerMinute = 5
	}
	if t.ContextBefore == 0 {
		t.ContextBefore = 15
	}
	if t.ContextAfter == 0 {
		t.ContextAfter = 10
	}
	if t.ErrorWords == "" {
		t.ErrorWords = `(?i)\b(error|errors|failed|failure|fail|fatal|panic|timeout|timed out|deadline exceeded|refused|denied|cannot|can't|unable|invalid|EOF|reset by peer|broken pipe|cut off|no such|violates)\b`
	}
	if t.SlowHTTPSkipRe, err = compile(t.SlowHTTPSkip); err != nil {
		return fmt.Errorf("config: slow_http_skip: %w", err)
	}
	if t.ContextSkipRe, err = compile(t.ContextSkip); err != nil {
		return fmt.Errorf("config: context_skip: %w", err)
	}
	if t.ContextNoiseRe, err = compile(t.ContextNoise); err != nil {
		return fmt.Errorf("config: context_noise: %w", err)
	}
	if t.ErrorWordsRe, err = compile(t.ErrorWords); err != nil {
		return fmt.Errorf("config: error_words: %w", err)
	}
	return nil
}

// PolicyFor returns what to do with a kind of signal.
func (c *Config) PolicyFor(kind string) string {
	if p, ok := c.Policy[kind]; ok {
		return p
	}
	if p, ok := DefaultPolicy[kind]; ok {
		return p
	}
	return "p2"
}

func compile(s string) (*regexp.Regexp, error) {
	if s == "" {
		return nil, nil
	}
	return regexp.Compile(s)
}
