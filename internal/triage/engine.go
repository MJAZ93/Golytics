// Package triage decides what deserves an e-mail: it groups signals by fingerprint, keeps
// counts per hour, opens and closes P1 incidents, and writes the urgent, hourly and daily mails.
package triage

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MJAZ93/Golytics/internal/config"
	fp "github.com/MJAZ93/Golytics/internal/fingerprint"
	"github.com/MJAZ93/Golytics/internal/parse"
	"github.com/MJAZ93/Golytics/internal/redact"
	"github.com/MJAZ93/Golytics/internal/source"
)

// Mail is one e-mail to send.
type Mail struct {
	Kind    string // "urgent", "digest", "daily", "test"
	Subject string
	Text    string
	HTML    string
	At      time.Time
	Files   []File // attachments
}

// File is a mail attachment.
type File struct {
	Name, Type string
	Body       []byte
}

// ProbeResult is what a probe reports after each check.
type ProbeResult struct {
	Name     string
	Severity string // "p1": incident while failing; "p2": a signal for the digest
	OK       bool
	Title    string // what is wrong (empty when OK)
	Detail   string
	Version  string // deployed version, when the probe can read it
	At       time.Time
}

type urgentItem struct {
	fpID     string
	incident string
	closed   bool
}

type capture struct {
	fpID      string
	source    string
	remaining int
}

type Engine struct {
	cfg    *config.Config
	St     *State
	parser *parse.Parser
	Send   func(Mail) error
	// Quiet: count and remember, never mail (first-run seeding from history).
	Quiet bool

	ring map[string][]string
	// deaths of the main process, per source (see death.go)
	dying       map[string]*Death
	deaths      map[string][]Death
	started     map[string]time.Time
	lastPanic   map[string]string
	lastPanicAt map[string]time.Time
	// Forensics reads the server's evidence about a death (nil: none, e.g. tests).
	Forensics func(unit string, from, to time.Time) *Evidence
	// Binary describes the executable that runs now ("" when unknown).
	Binary string
	// clock: the wall time of the last Tick and the newest record seen, to tell a backlog
	// being read late from things happening now
	wall, newest, newestAt time.Time
	captures               []capture
	urgent                 []urgentItem
	due                    time.Time
	burst                  []time.Time
}

func New(cfg *config.Config, st *State, send func(Mail) error) *Engine {
	return &Engine{cfg: cfg, St: st, parser: parse.New(cfg), Send: send, ring: map[string][]string{},
		dying: map[string]*Death{}, deaths: map[string][]Death{}, started: map[string]time.Time{},
		lastPanic: map[string]string{}, lastPanicAt: map[string]time.Time{}}
}

// SetConfig swaps the config (SIGHUP) without losing state.
func (e *Engine) SetConfig(cfg *config.Config) { e.cfg, e.parser = cfg, parse.New(cfg) }

// Observe takes one joined record.
func (e *Engine) Observe(en source.Entry) {
	e.St.Day.Lines++
	if en.Cursor != "" || en.Inode != 0 {
		e.St.Positions[en.Source] = source.Position{Cursor: en.Cursor, Inode: en.Inode, Offset: en.Offset}
	}
	// lines after a sample, for its context
	keep := e.captures[:0]
	for _, c := range e.captures {
		if c.source == en.Source {
			if f := e.St.FPs[c.fpID]; f != nil && !e.skipContext(en.Text) {
				f.Context = append(f.Context, e.contextLine(en.Text))
				c.remaining--
			}
		}
		if c.remaining > 0 {
			keep = append(keep, c)
		}
	}
	e.captures = keep
	if en.Time.After(e.newest) {
		e.newest = en.Time
	}
	e.newestAt = e.wall
	if en.Ident == "systemd" {
		first, _, _ := strings.Cut(en.Text, "\n")
		e.deathLine(en.Source, first, en.Time)
	}

	sig, ok := e.parser.Parse(en)
	if ok {
		e.Handle(sig)
	}
	if !e.skipContext(en.Text) {
		r := append(e.ring[en.Source], e.contextLine(en.Text))
		if len(r) > e.cfg.Thresholds.ContextBefore {
			r = r[len(r)-e.cfg.Thresholds.ContextBefore:]
		}
		e.ring[en.Source] = r
	}
}

func (e *Engine) skipContext(text string) bool {
	re := e.cfg.Thresholds.ContextSkipRe
	return re != nil && re.MatchString(text)
}

func (e *Engine) contextLine(text string) string {
	lines := strings.Split(text, "\n")
	if len(lines) > 4 {
		lines = append(lines[:4], fmt.Sprintf("  … (+%d linhas)", len(lines)-4))
	}
	return redact.Text(fp.StripPaths(strings.Join(lines, "\n"), e.cfg.Repo.Markers))
}

// Handle triages one signal.
func (e *Engine) Handle(s parse.Signal) {
	t := s.Entry.Time
	st := e.St
	switch s.Kind {
	case parse.Info:
		if s.Status > 0 {
			st.Day.HTTP[fmt.Sprintf("%dxx", s.Status/100)]++
		}
		return
	case parse.Start:
		st.StartedAt = t
		if in := st.Incidents["crash-loop:"+s.Entry.Source]; in != nil && in.Closed.IsZero() {
			in.StableSince = t
		}
		st.Day.Starts++
		return
	case parse.Restart:
		st.Day.Restarts++
		st.Restarts = append(pruneTimes(st.Restarts, t.Add(-e.cfg.Thresholds.RestartWindow.Duration)), t)
		id := "crash-loop:" + s.Entry.Source
		if in := st.Incidents[id]; in != nil && in.Closed.IsZero() {
			in.Restarts++
			in.LastRestart, in.Seen = t, t
			in.StableSince = time.Time{}
		} else if len(st.Restarts) >= e.cfg.Thresholds.RestartsP1 {
			unit := e.unitOf(s.Entry.Source)
			e.openIncident(id, unit+" está a reiniciar em ciclo", "", t)
			in := st.Incidents[id]
			in.Unit, in.Source, in.Restarts = unit, s.Entry.Source, len(st.Restarts)
			in.FirstRestart, in.LastRestart = st.Restarts[0], t
			in.Late = !e.wall.IsZero() && e.wall.Sub(t) > 30*time.Minute
		}
		return
	}
	if s.Status >= 500 {
		st.Day.HTTP["5xx"]++
	}
	if s.Kind == parse.Panic {
		lines := strings.Split(e.sampleText(s.Entry.Text), "\n")
		if len(lines) > 25 {
			lines = append(lines[:25], "…")
		}
		e.lastPanic[s.Entry.Source], e.lastPanicAt[s.Entry.Source] = strings.Join(lines, "\n"), t
	}
	id := fp.ID(s.Key)
	if e.ignored(s, id) {
		st.Day.Ignored++
		return
	}
	policy := e.cfg.PolicyFor(s.Kind)
	if policy == "ignore" {
		st.Day.Ignored++
		return
	}
	if s.Burst {
		e.burst = append(pruneTimes(e.burst, t.Add(-time.Minute)), t)
		if len(e.burst) >= e.cfg.Thresholds.BurstPerMinute {
			e.openIncident("unreachable", "O backend não está a responder",
				fmt.Sprintf("%d respostas 502/504 ou ligações recusadas no último minuto. Exemplo: %s", len(e.burst), redact.Line(s.Title)), t)
		}
	}

	f := st.FPs[id]
	if f == nil {
		f = &FP{ID: id, Kind: s.Kind, Source: s.Entry.Source, Title: redact.Line(s.Title), Tag: s.Tag, FirstSeen: t,
			Hours: map[int64]int{}, Status: StatusOpen, FirstVersion: st.Version}
		st.FPs[id] = f
		e.event(id, t, "new", f.Title)
	}
	e.seen(f, t, policy)
	if !f.Resolved.IsZero() {
		f.Resolved, f.Reopened = time.Time{}, true
	}
	if len(s.Paths) > 0 {
		f.Paths = uniq(append(s.Paths, f.Paths...), 6)
	}
	f.Total++
	if t.After(f.LastSeen) {
		f.LastSeen = t
	}
	f.Hours[t.Unix()/3600]++
	if len(f.Samples) < 3 {
		f.Samples = append(f.Samples, Sample{At: t, Text: e.sampleText(s.Entry.Text)})
		if len(f.Samples) == 1 {
			f.Context = append(append([]string{}, e.ring[s.Entry.Source]...), "» "+strings.ReplaceAll(e.contextLine(s.Entry.Text), "\n", "\n  "))
			e.captures = append(e.captures, capture{fpID: id, source: s.Entry.Source, remaining: e.cfg.Thresholds.ContextAfter})
		}
	}
	if (policy == "p1" || f.BackAfterFix && policy == "p2") && e.mailable(f, t) {
		e.queueUrgent(urgentItem{fpID: id}, t)
	}
}

func (e *Engine) sampleText(text string) string {
	lines := strings.Split(fp.StripPaths(text, e.cfg.Repo.Markers), "\n")
	if len(lines) > 60 {
		lines = append(lines[:60], fmt.Sprintf("… (+%d linhas)", len(lines)-60))
	}
	return redact.Text(strings.Join(lines, "\n"))
}

func (e *Engine) ignored(s parse.Signal, id string) bool {
	for _, g := range e.cfg.Ignore {
		if g.Source != "" && g.Source != s.Entry.Source {
			continue
		}
		if g.Fingerprint != "" && g.Fingerprint == id {
			return true
		}
		if g.Re != nil && g.Re.MatchString(s.Entry.Text) {
			return true
		}
	}
	return false
}

func (e *Engine) mailable(f *FP, now time.Time) bool {
	th := e.cfg.Thresholds
	if f.Mailed.IsZero() || f.Reopened || now.Sub(f.Mailed) >= th.Cooldown.Duration && f.Total > f.MailedAt {
		return true
	}
	return f.MailedAt > 0 && float64(f.Total) >= th.EscalateFactor*float64(f.MailedAt)
}

func (e *Engine) queueUrgent(it urgentItem, t time.Time) {
	for _, u := range e.urgent {
		if u == it {
			return
		}
	}
	e.urgent = append(e.urgent, it)
	if e.due.IsZero() {
		e.due = t.Add(e.cfg.Thresholds.UrgentDelay.Duration)
	}
}

func (e *Engine) openIncident(id, title, detail string, t time.Time) {
	if in := e.St.Incidents[id]; in != nil && in.Closed.IsZero() {
		in.Seen, in.Detail = t, detail
		return
	}
	e.St.Incidents[id] = &Incident{ID: id, Title: title, Detail: detail, Opened: t, Seen: t} // callers redact
	e.queueUrgent(urgentItem{incident: id}, t)
}

func (e *Engine) closeIncident(id string, t time.Time) {
	in := e.St.Incidents[id]
	if in == nil || !in.Closed.IsZero() {
		return
	}
	in.Closed = t
	e.queueUrgent(urgentItem{incident: id, closed: true}, t)
}

// Probe takes a probe result.
func (e *Engine) Probe(r ProbeResult) {
	if r.Version != "" && r.Version != e.St.Version {
		if e.St.Version != "" {
			e.deployed(r.Version, r.At)
		}
		e.St.Version = r.Version
	}
	ps := e.St.Probes[r.Name]
	if ps == nil || ps.OK != r.OK || ps.Title != r.Title {
		e.St.Probes[r.Name] = &ProbeState{OK: r.OK, Title: r.Title, Since: r.At, Detail: redact.Text(r.Detail)}
	}
	id := "probe:" + r.Name
	if r.Severity == "p1" && !r.OK {
		e.openIncident(id, r.Title, redact.Text(r.Detail), r.At)
		return
	}
	e.closeIncident(id, r.At) // OK, or back down to a warning
	if !r.OK {
		e.Handle(parse.Signal{
			Entry: source.Entry{Time: r.At, Source: "sonda " + r.Name, Text: r.Title + "\n" + r.Detail},
			Kind:  parse.Probe, Key: "probe|" + r.Name + "|" + fp.Template(r.Title), Title: r.Title,
		})
	}
}

// Tick runs the clock: urgent mails, incident closing, the hourly digest and the daily report.
// Live mode calls it every second with the wall clock; replay with each record's time.
func (e *Engine) Tick(now time.Time) {
	th := e.cfg.Thresholds
	e.wall = now
	// reading a backlog (records arriving now, but from long ago): incidents follow the
	// records' clock, so a crash loop from two days ago does not "last" two days
	clock := now
	if !e.newest.IsZero() && now.Sub(e.newestAt) < 5*time.Second && now.Sub(e.newest) > 2*time.Minute {
		clock = e.newest
	}
	// incidents that close by themselves
	for id, in := range e.St.Incidents {
		if !in.Closed.IsZero() {
			if now.Sub(in.Closed) > 8*24*time.Hour {
				delete(e.St.Incidents, id)
			}
			continue
		}
		switch {
		case id == "unreachable" && clock.Sub(in.Seen) > 5*time.Minute:
			e.closeIncident(id, clock)
		case strings.HasPrefix(id, "crash-loop:") && clock.Sub(in.LastRestart) > 2*th.RestartWindow.Duration:
			e.closeIncident(id, clock)
		}
	}
	if len(e.urgent) > 0 && !now.Before(e.due) {
		e.flushUrgent(now)
	}

	loc := e.cfg.Location
	hour := now.In(loc).Truncate(time.Hour)
	if e.St.LastDigest.IsZero() {
		e.St.LastDigest = hour
	} else if e.St.LastDigest.Before(hour) {
		e.digest(e.St.LastDigest, hour, now)
		e.St.LastDigest = hour
	}

	y, m, d := now.In(loc).Date()
	daily := time.Date(y, m, d, 0, e.cfg.DailyMin, 0, 0, loc)
	if e.St.LastDaily.IsZero() {
		e.St.LastDaily = daily
		if now.Before(daily) {
			e.St.LastDaily = daily.AddDate(0, 0, -1)
		}
		if e.St.Day.Since.IsZero() {
			e.St.Day.Since = now
		}
	} else if !now.Before(daily) && e.St.LastDaily.Before(daily) {
		e.daily(now)
		e.St.LastDaily = daily
	}

	// resolve and forget
	for id, f := range e.St.FPs {
		if now.Sub(f.LastSeen) > th.ResolvedAfter.Duration {
			if f.Resolved.IsZero() {
				f.Resolved = now
			}
			if f.Status == StatusOpen || f.Status == "" {
				f.Status = StatusQuiet
				e.event(f.ID, now, "quiet", "sem ocorrências há "+ago(now.Sub(f.LastSeen)))
			}
		}
		if now.Sub(f.LastSeen) > 30*24*time.Hour {
			delete(e.St.FPs, id)
			continue
		}
		cut := now.Add(-8*24*time.Hour).Unix() / 3600
		for h := range f.Hours {
			if h < cut {
				delete(f.Hours, h)
			}
		}
	}
}

func (e *Engine) flushUrgent(now time.Time) {
	items := e.urgent
	e.urgent, e.due = nil, time.Time{}
	closedNow := map[string]bool{}
	for _, it := range items {
		if it.incident != "" && it.closed {
			closedNow[it.incident] = true
		}
	}
	var blocks []block
	for _, it := range items {
		if it.incident != "" {
			in := e.St.Incidents[it.incident]
			if in == nil || !it.closed && closedNow[it.incident] {
				continue // opened and closed before the mail went: one block, already over
			}
			e.analyse(in)
			blocks = append(blocks, e.incidentBlock(in, it.closed))
			if !it.closed {
				in.Mailed = true
			}
			continue
		}
		f := e.St.FPs[it.fpID]
		if f == nil {
			continue
		}
		label := "P1"
		if f.BackAfterFix {
			label = "voltou depois de corrigido"
		}
		blocks = append(blocks, e.fpBlock(f, label, now.Add(-24*time.Hour), now))
		e.markMailed(f, now)
	}
	if len(blocks) == 0 {
		return
	}
	subject := blocks[0].title
	if blocks[0].closed {
		subject = "resolvido: " + subject
	}
	if len(blocks) > 1 {
		subject += fmt.Sprintf(" (e mais %d)", len(blocks)-1)
	}
	tag := " P1] "
	if allClosed(blocks) {
		tag = "] "
	}
	e.send(Mail{Kind: "urgent", At: now,
		Subject: strings.TrimSuffix(e.cfg.Email.SubjectPrefix, "]") + tag + subject,
		Text:    e.renderText("Precisa de atenção agora", "", blocks, nil),
		HTML:    e.renderHTML("Precisa de atenção agora", "", blocks, nil),
		Files:   e.attach("Precisa de atenção agora", "", blocks, nil, now)})
}

func allClosed(bs []block) bool {
	for _, b := range bs {
		if !b.closed {
			return false
		}
	}
	return true
}

func (e *Engine) markMailed(f *FP, now time.Time) {
	if !e.Quiet {
		e.event(f.ID, now, "mailed", "")
	}
	f.Mailed, f.MailedAt, f.Reopened, f.BackAfterFix = now, f.Total, false, false
}

// digest mails the P2 fingerprints of the hour that are new, back, spiking or growing.
func (e *Engine) digest(from, to, now time.Time) {
	th := e.cfg.Thresholds
	var blocks []block
	ids := e.sortedFPs(func(f *FP) int { return f.countSince(from, to) })
	for _, id := range ids {
		f := e.St.FPs[id]
		if e.cfg.PolicyFor(f.Kind) != "p2" {
			continue
		}
		c := f.countSince(from, to)
		if c == 0 {
			continue
		}
		reason := ""
		base := float64(f.countSince(to.Add(-7*24*time.Hour), from)) / (7*24 - to.Sub(from).Hours())
		switch {
		case !f.FirstSeen.Before(from):
			reason = "novo"
		case f.Reopened:
			reason = "voltou"
		case c >= th.SpikeMin && float64(c) >= th.SpikeFactor*base:
			reason = fmt.Sprintf("pico: %d nesta hora, normal ≈ %.1f/h", c, base)
		case f.MailedAt > 0 && float64(f.Total) >= th.EscalateFactor*float64(f.MailedAt):
			reason = fmt.Sprintf("a subir: %d no total, eram %d no último aviso", f.Total, f.MailedAt)
		}
		if reason == "" || !e.mailable(f, now) && !strings.HasPrefix(reason, "a subir") {
			continue
		}
		b := e.fpBlock(f, "P2 · "+reason, from, to)
		blocks = append(blocks, b)
		e.markMailed(f, now)
	}
	fixed := e.followUp(now)
	if len(blocks) == 0 && len(fixed) == 0 {
		return
	}
	loc := e.cfg.Location
	window := from.In(loc).Format("15:04") + "–" + to.In(loc).Format("15:04")
	var parts []string
	if len(blocks) > 0 {
		n := fmt.Sprintf("%d coisa", len(blocks))
		if len(blocks) > 1 {
			n += "s"
		}
		parts = append(parts, n+" para ver")
	}
	var intro *string
	if len(fixed) > 0 {
		parts = append(parts, fmt.Sprintf("✓ %d corrigido%s", len(fixed), plural(len(fixed))))
		txt := "Corrigidos ✓\n" + strings.Join(e.fixedLines(fixed, now), "\n")
		intro = &txt
	}
	title := "Para ver"
	if len(blocks) == 0 {
		title = "Acompanhamento"
	}
	e.send(Mail{Kind: "digest", At: now,
		Subject: e.cfg.Email.SubjectPrefix + " " + strings.Join(parts, " · ") + " (" + window + ")",
		Text:    e.renderText(title, window, blocks, intro),
		HTML:    e.renderHTML(title, window, blocks, intro),
		Files:   e.attach(title, window, blocks, intro, now)})
}

// daily is the morning report. It is always sent: if it does not arrive, the watcher is down.
func (e *Engine) daily(now time.Time) {
	from := now.Add(-24 * time.Hour)
	st := e.St
	loc := e.cfg.Location
	var lines []string
	add := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }

	add("Estado")
	if st.Version != "" {
		add("  Versão em produção: %s", st.Version)
	}
	if !st.StartedAt.IsZero() {
		add("  A correr desde: %s (%s)", st.StartedAt.In(loc).Format("02/01 15:04"), ago(now.Sub(st.StartedAt)))
	}
	add("  Arranques: %d · reinícios automáticos: %d", st.Day.Starts, st.Day.Restarts)
	if len(st.Day.HTTP) > 0 {
		var ks []string
		for k := range st.Day.HTTP {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		var parts []string
		for _, k := range ks {
			parts = append(parts, fmt.Sprintf("%s: %d", k, st.Day.HTTP[k]))
		}
		add("  Pedidos HTTP: %s", strings.Join(parts, " · "))
	}
	add("  Linhas lidas: %d · ignoradas pelas regras: %d · e-mails enviados: %d", st.Day.Lines, st.Day.Ignored, st.Day.Mails)
	if st.Day.MailFail > 0 {
		add("  ⚠ e-mails que falharam: %d (ficam na fila e são reenviados)", st.Day.MailFail)
	}

	var bad []string
	for name, p := range st.Probes {
		if !p.OK {
			bad = append(bad, fmt.Sprintf("  ✗ %s: %s (desde %s)", name, p.Title, p.Since.In(loc).Format("02/01 15:04")))
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		add("")
		add("Sondas com problema")
		lines = append(lines, bad...)
	}

	var inc []string
	for _, in := range st.Incidents {
		if in.Opened.After(from) || in.Closed.IsZero() {
			s := fmt.Sprintf("  • %s — aberto %s", in.Title, in.Opened.In(loc).Format("02/01 15:04"))
			if in.Closed.IsZero() {
				s += " · AINDA ABERTO"
			} else {
				s += " · durou " + ago(in.Closed.Sub(in.Opened))
			}
			inc = append(inc, s)
		}
	}
	sort.Strings(inc)
	if len(inc) > 0 {
		add("")
		add("Incidentes (24 h)")
		lines = append(lines, inc...)
	}

	lines = append(lines, e.followUpSection(from, now)...)

	var resolved []string
	for _, f := range st.FPs {
		if f.Status == StatusQuiet && f.Resolved.After(from) && e.cfg.PolicyFor(f.Kind) != "daily" {
			resolved = append(resolved, fmt.Sprintf("  ✓ [%s] %s (último %s)", f.ID, f.Title, f.LastSeen.In(loc).Format("02/01 15:04")))
		}
	}
	sort.Strings(resolved)
	if len(resolved) > 10 {
		resolved = append(resolved[:10], fmt.Sprintf("  … e mais %d", len(resolved)-10))
	}
	if len(resolved) > 0 {
		add("")
		add("Pararam sozinhos (sem deploy, sem ocorrências há %s)", ago(e.cfg.Thresholds.ResolvedAfter.Duration))
		lines = append(lines, resolved...)
	}

	// top of the day as one line each; full blocks only for new "daily" items, which get no
	// mail of their own (p1/p2 ones were already mailed when they appeared)
	ids := e.sortedFPs(func(f *FP) int { return f.countSince(from, now) })
	var top []string
	var blocks []block
	for _, id := range ids {
		f := st.FPs[id]
		c := f.countSince(from, now)
		if c == 0 {
			continue
		}
		policy := e.cfg.PolicyFor(f.Kind)
		isNew := !f.FirstSeen.Before(from)
		if len(top) < 12 {
			mark := ""
			if isNew {
				mark = " · novo"
			}
			where := ""
			if len(f.Paths) > 0 {
				where = " — " + f.Paths[0]
			}
			top = append(top, fmt.Sprintf("  %4d×  [%s] %s (%s%s)%s", c, f.ID, short(f.Title, 110), policy, mark, where))
		}
		if isNew && policy == "daily" && len(blocks) < 5 {
			blocks = append(blocks, e.fpBlock(f, "novo · daily", from, now))
		}
	}
	if len(top) > 0 {
		add("")
		add("Mais frequentes nas últimas 24 h")
		lines = append(lines, top...)
	}
	intro := strings.Join(lines, "\n")
	title := fmt.Sprintf("Relatório diário %s", now.In(loc).Format("02/01"))
	summary := "tudo calmo"
	if len(top) > 0 || len(inc) > 0 || len(bad) > 0 {
		var parts []string
		if len(inc) > 0 {
			parts = append(parts, fmt.Sprintf("%d incidentes", len(inc)))
		}
		if len(bad) > 0 {
			parts = append(parts, fmt.Sprintf("%d sondas em falha", len(bad)))
		}
		parts = append(parts, fmt.Sprintf("%d tipos de erro", len(top)))
		summary = strings.Join(parts, ", ")
	}
	e.send(Mail{Kind: "daily", At: now,
		Subject: e.cfg.Email.SubjectPrefix + " " + title + " — " + summary,
		Text:    e.renderText(title, "", blocks, &intro),
		HTML:    e.renderHTML(title, "", blocks, &intro),
		Files:   e.attach(title, "", blocks, &intro, now)})
	st.Day = Day{Since: now, HTTP: map[string]int{}}
}

// FinishSeed ends the silent first pass over history: everything seen so far counts as known
// (so it is not "new" in the next digest), incidents from the past are closed without mail.
func (e *Engine) FinishSeed(now time.Time) {
	e.urgent, e.due, e.captures = nil, time.Time{}, nil
	for _, f := range e.St.FPs {
		e.markMailed(f, now)
	}
	for _, in := range e.St.Incidents {
		if in.Closed.IsZero() {
			in.Closed = now
		}
	}
	e.St.Restarts, e.burst = nil, nil
	e.St.LastDigest, e.St.LastDaily = time.Time{}, time.Time{}
	e.St.Day = Day{Since: now, HTTP: map[string]int{}}
	e.St.Seeded = true
}

// Inventory mails everything found in history once: the backlog of what there is to do.
func (e *Engine) Inventory(from, now time.Time) {
	ids := e.sortedFPs(func(f *FP) int { return f.countSince(from, now) })
	var blocks []block
	var closed []string
	loc := e.cfg.Location
	for _, in := range e.St.Incidents {
		if in.Opened.After(from) {
			closed = append(closed, fmt.Sprintf("  • %s — %s, durou %s", in.Title, in.Opened.In(loc).Format("02/01 15:04"), ago(in.Closed.Sub(in.Opened))))
		}
	}
	sort.Strings(closed)
	for _, id := range ids {
		f := e.St.FPs[id]
		if f.countSince(from, now) == 0 || len(blocks) >= 25 {
			continue
		}
		blocks = append(blocks, e.fpBlock(f, e.cfg.PolicyFor(f.Kind), from, now))
	}
	intro := fmt.Sprintf("Primeira leitura dos logs desde %s. Isto é o que já lá estava, do mais frequente para o menos frequente. "+
		"Daqui para a frente só recebe o que for novo, voltar ou disparar.", from.In(loc).Format("02/01 15:04"))
	if len(closed) > 0 {
		intro += "\n\nIncidentes nesse período (já passaram):\n" + strings.Join(closed, "\n")
	}
	title := "Inventário inicial"
	subject := fmt.Sprintf("%s %s — %d problemas encontrados", e.cfg.Email.SubjectPrefix, title, len(blocks))
	if len(blocks) == 0 {
		subject = e.cfg.Email.SubjectPrefix + " Golytics ligado — nada para fazer no histórico"
	}
	e.send(Mail{Kind: "inventory", At: now,
		Subject: subject,
		Text:    e.renderText(title, "", blocks, &intro),
		HTML:    e.renderHTML(title, "", blocks, &intro),
		Files:   e.attach(title, "", blocks, &intro, now)})
}

func (e *Engine) send(m Mail) {
	if e.Quiet {
		return
	}
	if err := e.Send(m); err != nil {
		e.St.Day.MailFail++
		return
	}
	e.St.Day.Mails++
}

func (e *Engine) sortedFPs(count func(*FP) int) []string {
	ids := make([]string, 0, len(e.St.FPs))
	cs := map[string]int{}
	for id, f := range e.St.FPs {
		ids = append(ids, id)
		cs[id] = count(f)
	}
	sort.Slice(ids, func(i, j int) bool {
		if cs[ids[i]] != cs[ids[j]] {
			return cs[ids[i]] > cs[ids[j]]
		}
		return ids[i] < ids[j]
	})
	return ids
}

func short(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n] + "…"
}

func pruneTimes(ts []time.Time, after time.Time) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if t.After(after) {
			out = append(out, t)
		}
	}
	return out
}

func uniq(xs []string, max int) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if x != "" && !seen[x] && len(out) < max {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.0f h", d.Hours())
	}
	return fmt.Sprintf("%.0f dias", d.Hours()/24)
}

// unitOf is the systemd unit behind a source ("app" → "bo_2").
func (e *Engine) unitOf(src string) string {
	for _, s := range e.cfg.Sources {
		if s.Name == src && s.Unit != "" {
			return s.Unit
		}
	}
	return src
}

// analyse puts together, once, how the process died and what the server says about it.
func (e *Engine) analyse(in *Incident) {
	if in.Analysed || in.Source == "" {
		return
	}
	in.Analysed = true
	d := e.lastDeath(in.Source)
	if d != nil {
		c := *d
		in.Death = &c
	}
	var ev *Evidence
	if e.Forensics != nil {
		ev = e.Forensics(in.Unit, in.FirstRestart.Add(-2*time.Minute), in.LastRestart.Add(time.Minute))
		if ev != nil && in.Late {
			ev.Live, ev.Systemd, ev.MemEvents = false, nil, nil // now is not then
		}
	}
	v := diagnose(in.Death, ev)
	in.Verdict = &v
	in.Evidence = evidenceLines(ev, e.cfg.Location)
	if ev != nil && ev.Binary != "" {
		in.Binary = ev.Binary
	} else {
		in.Binary = e.Binary
	}
}
