// Package parse classifies a log record into a Signal: what kind of problem it is (if any)
// and the template that identifies it.
package parse

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/MJAZ93/AlwaysDevOPS/internal/config"
	fp "github.com/MJAZ93/AlwaysDevOPS/internal/fingerprint"
	"github.com/MJAZ93/AlwaysDevOPS/internal/source"
)

// Kinds. "info" is counted, never reported on its own; "start" and "restart" feed the
// restart-loop rule and the daily report; "burst" feeds the backend-unreachable rule.
const (
	Info     = "info"
	Start    = "start"
	Restart  = "restart"
	Exit     = "exit"
	OOM      = "oom"
	Panic    = "panic"
	Error    = "error"
	HTTP5xx  = "http_5xx"
	SlowHTTP = "slow_http"
	SlowSQL  = "slow_sql"
	Upstream = "upstream"
	PgError  = "pg_error"
	PgFatal  = "pg_fatal"
	Probe    = "probe"
)

type Signal struct {
	Entry  source.Entry
	Kind   string
	Key    string   // fingerprint key: kind | source | template
	Title  string   // one line for humans
	Tag    string   // "isup", "r2-put"…
	Paths  []string // repository files mentioned (stack first)
	Status int      // HTTP status (http kinds, info)
	Route  string
	Burst  bool // counts towards the backend-unreachable rule (502/504/upstream refused)
}

type Parser struct{ cfg *config.Config }

func New(cfg *config.Config) *Parser { return &Parser{cfg: cfg} }

var (
	reGoDate   = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(\.\d+)? ?`)
	reTag      = regexp.MustCompile(`^\[([\w.\-]+)\]|^([\w.\-]+):\s`)
	reGin      = regexp.MustCompile(`^\[GIN\] \S+ - \S+ \|\s*(\d{3})\s*\|\s*(\S+)\s*\|\s*\S+\s*\|\s*(\w+)\s+"([^"]*)"`)
	reRestart  = regexp.MustCompile(`Scheduled restart job, restart counter is at (\d+)`)
	reExited   = regexp.MustCompile(`Main process exited, code=(\w+), status=([^\s,]+)`)
	reGorm     = regexp.MustCompile(`^(\S+\.go:\d+) (SLOW SQL >= \S+|ERROR: .*|record not found|.*)$`)
	reNgErr    = regexp.MustCompile(`^\S+ \S+ \[(\w+)\] \d+#\d+: (?:\*\d+ )?(.*?)(?:, client: .*)?$`)
	reNgReq    = regexp.MustCompile(`request: "(\w+) (\S+)`)
	reNgAcc    = regexp.MustCompile(`^\S+ \S+ \S+ \[[^\]]+\] "(\w+) (\S+)[^"]*" (\d{3}) \S+ "[^"]*" "[^"]*"(?: (\S+))?`)
	rePg       = regexp.MustCompile(`^\S+ \S+ \w+ \[\d+\] (?:\S+@\S+ )?(LOG|ERROR|FATAL|PANIC|WARNING):\s+(.*)$`)
	reStackHdr = regexp.MustCompile(`(?m)^(panic: .*|fatal error: .*)$`)
)

// Parse returns the signal for a record, or ok=false for lines that are not worth counting.
func (p *Parser) Parse(e source.Entry) (Signal, bool) {
	s := Signal{Entry: e, Kind: Info}
	switch e.Format {
	case "golog":
		p.golog(&s)
	case "nginx_error":
		p.nginxError(&s)
	case "nginx_access":
		p.nginxAccess(&s)
	case "postgres":
		p.postgres(&s)
	default:
		first := firstLine(e.Text)
		if p.cfg.Thresholds.ErrorWordsRe.MatchString(first) {
			s.Kind, s.Title = Error, first
			s.Key = key(s.Kind, e.Source, fp.Template(fp.StripPaths(first, p.cfg.Repo.Markers)))
		}
	}
	if s.Kind != Info && s.Kind != Start && s.Kind != Restart {
		if len(s.Paths) == 0 {
			s.Paths = fp.Paths(e.Text, p.cfg.Repo.Markers)
		}
		if t, ok := p.cfg.Repo.Tags[s.Tag]; ok && s.Tag != "" {
			s.Paths = append(s.Paths, t)
		}
	}
	if s.Title == "" {
		s.Title = firstLine(e.Text)
	}
	s.Title = fp.StripPaths(s.Title, p.cfg.Repo.Markers)
	if len(s.Title) > 160 {
		s.Title = s.Title[:160] + "…"
	}
	return s, true
}

func (p *Parser) golog(s *Signal) {
	e := s.Entry
	text := e.Text
	first := firstLine(text)
	markers := p.cfg.Repo.Markers

	if e.Ident == "systemd" {
		switch {
		case strings.HasPrefix(first, "Started "):
			s.Kind = Start
		case reRestart.MatchString(first):
			s.Kind = Restart
		case strings.Contains(first, "oom-kill") || strings.Contains(first, "OOM killer"):
			s.Kind, s.Title = OOM, "o sistema matou o processo por falta de memória (OOM)"
			s.Key = key(OOM, e.Source, "oom")
		case reExited.MatchString(first):
			m := reExited.FindStringSubmatch(first)
			if m[1] == "exited" && m[2] == "0/SUCCESS" {
				return
			}
			s.Kind, s.Title = Exit, first
			s.Key = key(Exit, e.Source, "exited "+m[1]+" "+m[2])
		}
		return
	}

	// a Go panic (unrecovered) or gin's [Recovery] (recovered, the request got a 500)
	if strings.HasPrefix(first, "panic: ") || strings.HasPrefix(first, "fatal error: ") || strings.Contains(first, "[Recovery]") {
		s.Kind = Panic
		msg := first
		if m := reStackHdr.FindString(text); m != "" {
			msg = m
		} else if strings.Contains(first, "[Recovery]") {
			msg = recoveredError(text)
		}
		frames := fp.Paths(text, markers)
		s.Paths = frames
		top := frames
		if len(top) > 3 {
			top = top[:3]
		}
		// the frames identify a panic better than its message (which often carries values)
		s.Key = key(Panic, e.Source, fp.Template(msg)+" @ "+fp.Template(strings.Join(stripLines(top), " ")))
		s.Title = "panic: " + strings.TrimPrefix(strings.TrimPrefix(msg, "panic: "), "fatal error: ")
		return
	}

	if m := reGin.FindStringSubmatch(first); m != nil {
		status, _ := strconv.Atoi(m[1])
		lat := ginDuration(m[2])
		path := m[4]
		s.Status, s.Route = status, fp.Route(path)
		switch {
		case status >= 500:
			s.Kind = HTTP5xx
			s.Title = m[3] + " " + s.Route + " → " + m[1]
			s.Key = key(HTTP5xx, e.Source, m[3]+" "+s.Route+" "+m[1])
			s.Burst = status == 502 || status == 504
		case lat >= p.cfg.Thresholds.SlowHTTP.Duration && (p.cfg.Thresholds.SlowHTTPSkipRe == nil || !p.cfg.Thresholds.SlowHTTPSkipRe.MatchString(path)):
			s.Kind = SlowHTTP
			s.Title = m[3] + " " + s.Route + " lento (" + m[2] + ")"
			s.Key = key(SlowHTTP, e.Source, m[3]+" "+s.Route)
		}
		return
	}

	body := reGoDate.ReplaceAllString(first, "")
	if m := reGorm.FindStringSubmatch(body); m != nil && (strings.HasPrefix(m[2], "SLOW SQL") || strings.HasPrefix(m[2], "ERROR:")) {
		where, _ := fp.RepoPath(m[1], markers)
		s.Paths = []string{where}
		whereFile := where
		if i := strings.LastIndex(whereFile, ":"); i > 0 {
			whereFile = whereFile[:i] // the line moves with every edit; the file is the identity
		}
		if strings.HasPrefix(m[2], "SLOW SQL") {
			s.Kind = SlowSQL
			s.Title = "SQL lento em " + where
			s.Key = key(SlowSQL, e.Source, whereFile) // one per file: the statement shape varies too much
		} else {
			s.Kind = Error
			s.Title = strings.TrimSpace(m[2]) + " (" + where + ")"
			s.Key = key(Error, e.Source, whereFile+" "+fp.Template(m[2]))
		}
		return
	}

	if m := reTag.FindStringSubmatch(body); m != nil {
		s.Tag = m[1] + m[2]
	}
	if p.cfg.Thresholds.ErrorWordsRe.MatchString(body) {
		s.Kind = Error
		s.Title = fp.StripPaths(body, markers)
		s.Key = key(Error, e.Source, fp.Template(fp.StripPaths(body, markers)))
	}
}

func (p *Parser) nginxError(s *Signal) {
	first := firstLine(s.Entry.Text)
	m := reNgErr.FindStringSubmatch(first)
	if m == nil {
		return
	}
	level, msg := m[1], m[2]
	if level != "error" && level != "crit" && level != "alert" && level != "emerg" {
		return
	}
	route := ""
	if r := reNgReq.FindStringSubmatch(first); r != nil {
		route = r[1] + " " + fp.Route(r[2])
	}
	tmpl := fp.Template(msg)
	s.Route = route
	if strings.Contains(msg, "upstream") || strings.Contains(first, "upstream:") {
		s.Kind = Upstream
		s.Burst = strings.Contains(msg, "Connection refused") || strings.Contains(msg, "no live upstreams") ||
			strings.Contains(msg, "timed out") && strings.Contains(msg, "connecting to upstream")
	} else {
		s.Kind = Error
	}
	s.Title = msg
	if route != "" {
		s.Title += " (" + route + ")"
	}
	s.Key = key(s.Kind, s.Entry.Source, tmpl+" "+route)
}

func (p *Parser) nginxAccess(s *Signal) {
	m := reNgAcc.FindStringSubmatch(s.Entry.Text)
	if m == nil {
		return
	}
	status, _ := strconv.Atoi(m[3])
	s.Status, s.Route = status, fp.Route(m[2])
	if status >= 500 {
		s.Kind = HTTP5xx
		s.Title = m[1] + " " + s.Route + " → " + m[3]
		s.Key = key(HTTP5xx, s.Entry.Source, m[1]+" "+s.Route+" "+m[3])
		s.Burst = status == 502 || status == 504
		return
	}
	if m[4] != "" && m[4] != "-" {
		if sec, err := strconv.ParseFloat(m[4], 64); err == nil {
			lat := time.Duration(sec * float64(time.Second))
			skip := p.cfg.Thresholds.SlowHTTPSkipRe
			if lat >= p.cfg.Thresholds.SlowHTTP.Duration && (skip == nil || !skip.MatchString(m[2])) {
				s.Kind = SlowHTTP
				s.Title = m[1] + " " + s.Route + " lento (" + m[4] + " s)"
				s.Key = key(SlowHTTP, s.Entry.Source, m[1]+" "+s.Route)
			}
		}
	}
}

func (p *Parser) postgres(s *Signal) {
	first := firstLine(s.Entry.Text)
	m := rePg.FindStringSubmatch(first)
	if m == nil {
		return
	}
	switch m[1] {
	case "ERROR":
		s.Kind = PgError
	case "FATAL", "PANIC":
		s.Kind = PgFatal
	default:
		return
	}
	s.Title = m[1] + ": " + m[2]
	s.Key = key(s.Kind, s.Entry.Source, fp.Template(m[2]))
}

func key(kind, source, tmpl string) string { return kind + "|" + source + "|" + tmpl }

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

// recoveredError picks the error line out of gin's [Recovery] dump (after the request headers).
func recoveredError(text string) string {
	lines := strings.Split(text, "\n")
	for i := 1; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		if l == "" || isHeader(l) || reReqLine.MatchString(l) {
			continue
		}
		if strings.HasPrefix(l, "/") || strings.HasPrefix(l, "goroutine ") {
			break
		}
		return l
	}
	return firstLine(text)
}

var reReqLine = regexp.MustCompile(`^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS) \S+ HTTP/`)

var reHeader = regexp.MustCompile(`^[A-Z][A-Za-z0-9-]*: `)

func isHeader(l string) bool { return reHeader.MatchString(l) }

func stripLines(ps []string) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		if j := strings.LastIndex(p, ":"); j > 0 {
			p = p[:j]
		}
		out[i] = p
	}
	return out
}

func ginDuration(s string) time.Duration {
	s = strings.Replace(s, "µs", "us", 1)
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0
	}
	return d
}
