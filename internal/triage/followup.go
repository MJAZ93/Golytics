package triage

import (
	"fmt"
	"sort"
	"time"
)

// Follow-up: every problem has a status. A problem that stops after a deploy (or after being
// marked fixed and deployed) is "pending", and becomes "fixed" once it stayed away long enough
// for its own rhythm. If it comes back after that, it is "back after fix": that goes out now.

func (e *Engine) event(id string, at time.Time, kind, detail string) {
	e.St.Events = append(e.St.Events, Event{Problem: id, At: at, Kind: kind, Detail: detail})
}

// seen is called for every occurrence before the counters move.
func (e *Engine) seen(f *FP, t time.Time, policy string) {
	v := e.St.Version
	switch f.Status {
	case StatusPending, StatusFixed:
		if f.AwaitDeploy {
			return // marked fixed, but the fix is not deployed yet: still expected
		}
		was := "depois do deploy de " + or(f.FixedVersion, "?")
		if f.Status == StatusFixed {
			was = "depois de confirmado como corrigido na versão " + or(f.FixedVersion, "?")
		}
		f.Regressions++
		f.BackAfterFix = policy == "p1" || policy == "p2"
		f.Reopened = true
		f.Status = StatusOpen
		e.event(f.ID, t, "back", fmt.Sprintf("voltou na versão %s, %s", or(v, "?"), was))
	case StatusQuiet:
		f.Status = StatusOpen
		f.Reopened = true
		e.event(f.ID, t, "back", "voltou depois de "+ago(t.Sub(f.LastSeen))+" sem ocorrências")
	case "":
		f.Status = StatusOpen
	}
	if v != "" {
		f.LastVersion = v
	}
}

// deployed records a new version and starts the clock for the problems marked fixed.
func (e *Engine) deployed(version string, at time.Time) {
	e.St.Deploys = append(e.St.Deploys, Deploy{Version: version, At: at})
	if len(e.St.Deploys) > 50 {
		e.St.Deploys = e.St.Deploys[len(e.St.Deploys)-50:]
	}
	for _, f := range e.St.FPs {
		if f.Status == StatusPending && f.AwaitDeploy {
			f.AwaitDeploy, f.FixedAt, f.FixedVersion = false, at, version
			e.event(f.ID, at, "deploy", "a correcção foi para produção na versão "+version+"; à espera de confirmar")
		}
	}
}

// quietFor is how long a problem must stay away to count as fixed: three of its usual gaps,
// between 6 hours and 7 days (two days for problems seen only once or twice).
func quietFor(f *FP) time.Duration {
	if f.Total < 3 {
		return 48 * time.Hour
	}
	gap := f.LastSeen.Sub(f.FirstSeen) / time.Duration(f.Total-1)
	q := 3 * gap
	if q < 6*time.Hour {
		q = 6 * time.Hour
	}
	if q > 7*24*time.Hour {
		q = 7 * 24 * time.Hour
	}
	return q
}

// followUp moves statuses on and returns the problems confirmed fixed now.
func (e *Engine) followUp(now time.Time) []*FP {
	var fixed []*FP
	for _, f := range e.St.FPs {
		switch f.Status {
		case StatusOpen, "":
			// a deploy came while it was still active, and it has not happened since
			for _, d := range e.St.Deploys {
				if d.At.After(f.LastSeen) && d.At.Sub(f.LastSeen) < quietFor(f) {
					f.Status, f.FixedVersion, f.FixedAt = StatusPending, d.Version, d.At
					e.event(f.ID, d.At, "deploy", "parou depois do deploy de "+d.Version+"; à espera de confirmar")
					break
				}
			}
		case StatusPending:
			if !f.AwaitDeploy && f.LastSeen.Before(f.FixedAt) && now.Sub(f.FixedAt) >= quietFor(f) {
				f.Status = StatusFixed
				f.Resolved = now
				e.event(f.ID, now, "fixed", fmt.Sprintf("corrigido na versão %s: %s sem ocorrências", or(f.FixedVersion, "?"), ago(now.Sub(f.FixedAt))))
				fixed = append(fixed, f)
			}
		}
	}
	sort.Slice(fixed, func(i, j int) bool { return fixed[i].ID < fixed[j].ID })
	return fixed
}

func (e *Engine) fixedLines(fs []*FP, now time.Time) []string {
	var out []string
	for _, f := range fs {
		out = append(out, fmt.Sprintf("  ✓ [%s] %s — versão %s, %d ocorrências antes, nenhuma há %s",
			f.ID, short(f.Title, 100), or(f.FixedVersion, "?"), f.Total, ago(now.Sub(f.LastSeen))))
	}
	return out
}

// Apply runs a command from the CLI.
func (e *Engine) Apply(c Command) error {
	f := e.St.FPs[c.Problem]
	if f == nil {
		return fmt.Errorf("problema %s não existe", c.Problem)
	}
	switch c.Kind {
	case "fixed":
		f.Status, f.Note = StatusPending, or(c.Note, f.Note)
		f.AwaitDeploy = e.St.Version != "" // with a version probe, wait for the deploy
		f.FixedAt, f.FixedVersion = c.At, e.St.Version
		detail := "marcado como corrigido"
		if f.AwaitDeploy {
			detail += "; o relógio começa no próximo deploy"
		}
		if c.Note != "" {
			detail += ": " + c.Note
		}
		e.event(f.ID, c.At, "marked_fixed", detail)
	case "reopen":
		f.Status, f.AwaitDeploy, f.Resolved = StatusOpen, false, time.Time{}
		e.event(f.ID, c.At, "reopened", c.Note)
	case "note":
		f.Note = c.Note
		e.event(f.ID, c.At, "note", c.Note)
	default:
		return fmt.Errorf("comando desconhecido %q", c.Kind)
	}
	return nil
}

// followUpSection is the daily report's "Acompanhamento".
func (e *Engine) followUpSection(from, now time.Time) []string {
	loc := e.cfg.Location
	var fixed, pending, back, open []*FP
	for _, f := range e.St.FPs {
		switch {
		case f.Status == StatusFixed && f.Resolved.After(from):
			fixed = append(fixed, f)
		case f.Status == StatusPending:
			pending = append(pending, f)
		case f.Status == StatusOpen && f.Regressions > 0 && f.LastSeen.After(from):
			back = append(back, f)
		case f.Status == StatusOpen && e.cfg.PolicyFor(f.Kind) != "daily":
			open = append(open, f)
		}
	}
	if len(fixed)+len(pending)+len(back)+len(open) == 0 {
		return nil
	}
	byID := func(fs []*FP) { sort.Slice(fs, func(i, j int) bool { return fs[i].ID < fs[j].ID }) }
	var l []string
	l = append(l, "", fmt.Sprintf("Acompanhamento — %d em aberto · %d à espera de confirmar · %d corrigidos (24 h) · %d voltaram",
		len(open), len(pending), len(fixed), len(back)))
	byID(fixed)
	l = append(l, e.fixedLines(fixed, now)...)
	byID(back)
	for _, f := range back {
		l = append(l, fmt.Sprintf("  ↺ [%s] %s — voltou (%d×), corrigido antes na versão %s", f.ID, short(f.Title, 90), f.Regressions, or(f.FixedVersion, "?")))
	}
	byID(pending)
	for _, f := range pending {
		if f.AwaitDeploy {
			l = append(l, fmt.Sprintf("  … [%s] %s — marcado como corrigido, à espera do deploy", f.ID, short(f.Title, 90)))
			continue
		}
		left := quietFor(f) - now.Sub(f.FixedAt)
		l = append(l, fmt.Sprintf("  … [%s] %s — versão %s, confirma dentro de ~%s se não voltar", f.ID, short(f.Title, 90), or(f.FixedVersion, "?"), ago(left)))
	}
	sort.Slice(open, func(i, j int) bool { return open[i].FirstSeen.Before(open[j].FirstSeen) })
	for i, f := range open {
		if i == 5 {
			l = append(l, fmt.Sprintf("  … e mais %d em aberto (alwaysdevops status)", len(open)-5))
			break
		}
		l = append(l, fmt.Sprintf("  • [%s] %s — aberto desde %s (%d×)", f.ID, short(f.Title, 90), f.FirstSeen.In(loc).Format("02/01"), f.Total))
	}
	return l
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
