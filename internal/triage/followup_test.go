package triage

import (
	"strings"
	"testing"
	"time"
)

const errLine = "2026/11/27 10:05:00 [batch] upload failed: timeout"

func deploy(e *Engine, v string, at time.Time) {
	e.Probe(ProbeResult{Name: "health", Severity: "p1", OK: true, Version: v, At: at})
}

func TestStopsAfterDeployThenFixed(t *testing.T) {
	e, b := setup(t, "")
	deploy(e, "v1", base.Add(-time.Hour))
	for i := 0; i < 6; i++ { // every 10 min: a busy problem
		feed(e, base.Add(time.Duration(i)*10*time.Minute), "", errLine)
	}
	f := e.St.FPs[only(e)]
	if f.Status != StatusOpen || f.FirstVersion != "v1" {
		t.Fatalf("status %s first %q", f.Status, f.FirstVersion)
	}
	deploy(e, "v2", base.Add(time.Hour)) // and it never happens again
	e.Tick(base.Add(2 * time.Hour))      // hourly: open → pending
	if f.Status != StatusPending || f.FixedVersion != "v2" {
		t.Fatalf("after deploy: %s %q", f.Status, f.FixedVersion)
	}
	b.mails = nil
	e.Tick(base.Add(8 * time.Hour)) // quietFor = 6 h (min) → fixed
	if f.Status != StatusFixed {
		t.Fatalf("not fixed: %s", f.Status)
	}
	d := b.of("digest")
	if len(d) != 1 || !strings.Contains(d[0].Subject, "✓ 1 corrigido") || !strings.Contains(d[0].Text, "versão v2") {
		t.Fatalf("good-news digest: %v", b.mails)
	}
	if !hasEvent(e, f.ID, "fixed") {
		t.Error("no fixed event")
	}
}

func TestBackAfterFixIsUrgent(t *testing.T) {
	e, b := setup(t, "")
	deploy(e, "v1", base.Add(-time.Hour))
	for i := 0; i < 4; i++ {
		feed(e, base.Add(time.Duration(i)*10*time.Minute), "", errLine)
	}
	e.Tick(base.Add(time.Hour)) // digest: "novo"
	deploy(e, "v2", base.Add(90*time.Minute))
	e.Tick(base.Add(3 * time.Hour))
	e.Tick(base.Add(10 * time.Hour))
	f := e.St.FPs[only(e)]
	if f.Status != StatusFixed {
		t.Fatalf("setup: %s", f.Status)
	}
	b.mails = nil
	deploy(e, "v3", base.Add(11*time.Hour))
	feed(e, base.Add(12*time.Hour), "", errLine) // it is back
	e.Tick(base.Add(12*time.Hour + 30*time.Second))
	u := b.of("urgent")
	if len(u) != 1 || !strings.Contains(u[0].Text, "voltou depois de corrigido") {
		t.Fatalf("want urgent regression mail, got %v", b.kinds())
	}
	if f.Status != StatusOpen || f.Regressions != 1 || f.LastVersion != "v3" {
		t.Errorf("status %s regressions %d last %s", f.Status, f.Regressions, f.LastVersion)
	}
}

func TestMarkedFixedWaitsForDeploy(t *testing.T) {
	e, _ := setup(t, "")
	deploy(e, "v1", base.Add(-time.Hour))
	feed(e, base, "", errLine)
	f := e.St.FPs[only(e)]
	if err := e.Apply(Command{Problem: f.ID, Kind: "fixed", Note: "corrigido no PR 12", At: base.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if f.Status != StatusPending || !f.AwaitDeploy {
		t.Fatalf("%s await=%v", f.Status, f.AwaitDeploy)
	}
	feed(e, base.Add(5*time.Minute), "", errLine) // still happening before the deploy: not a regression
	if f.Status != StatusPending || f.Regressions != 0 {
		t.Fatalf("occurrence before deploy reopened it: %s", f.Status)
	}
	deploy(e, "v2", base.Add(time.Hour))
	if f.AwaitDeploy || f.FixedVersion != "v2" {
		t.Fatalf("deploy did not start the clock: %+v", f)
	}
	e.Tick(base.Add(time.Hour + 49*time.Hour)) // seen twice → 48 h
	if f.Status != StatusFixed || f.Note != "corrigido no PR 12" {
		t.Errorf("%s %q", f.Status, f.Note)
	}
}

func TestStoppedWithoutDeployIsQuietNotFixed(t *testing.T) {
	e, _ := setup(t, "")
	feed(e, base, "", errLine)
	e.Tick(base.Add(25 * time.Hour))
	f := e.St.FPs[only(e)]
	if f.Status != StatusQuiet {
		t.Fatalf("%s", f.Status)
	}
	feed(e, base.Add(26*time.Hour), "", errLine)
	if f.Status != StatusOpen || f.Regressions != 0 {
		t.Errorf("quiet → back should be open, not a regression: %s %d", f.Status, f.Regressions)
	}
}

func TestDailyHasFollowUp(t *testing.T) {
	e, b := setup(t, "")
	e.Tick(time.Date(2026, 11, 27, 6, 0, 0, 0, time.UTC))
	feed(e, time.Date(2026, 11, 27, 6, 10, 0, 0, time.UTC), "", errLine)
	e.Tick(time.Date(2026, 11, 27, 7, 31, 0, 0, time.UTC))
	d := b.of("daily")
	if len(d) != 1 || !strings.Contains(d[0].Text, "Acompanhamento — 1 em aberto") {
		t.Fatalf("%v", b.mails)
	}
}

func hasEvent(e *Engine, id, kind string) bool {
	for _, ev := range e.St.Events {
		if ev.Problem == id && ev.Kind == kind {
			return true
		}
	}
	return false
}
