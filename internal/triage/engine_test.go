package triage

import (
	"strings"
	"testing"
	"time"

	"github.com/MJAZ93/Golytics/internal/config"
	"github.com/MJAZ93/Golytics/internal/source"
)

type box struct{ mails []Mail }

func (b *box) send(m Mail) error { b.mails = append(b.mails, m); return nil }

func (b *box) of(kind string) []Mail {
	var out []Mail
	for _, m := range b.mails {
		if m.Kind == kind {
			out = append(out, m)
		}
	}
	return out
}

func (b *box) kinds() []string {
	var k []string
	for _, m := range b.mails {
		k = append(k, m.Kind)
	}
	return k
}

func setup(t *testing.T, extra string) (*Engine, *box) {
	t.Helper()
	c, err := config.Parse([]byte(`{"project":"Test","timezone":"UTC","daily_at":"07:30",
		"repo":{"markers":["backend/"]},
		"ignore":[{"match":"\\[camera\\]","why":"customer cameras"}]` + extra + `}`))
	if err != nil {
		t.Fatal(err)
	}
	b := &box{}
	e := New(c, NewState(), b.send)
	return e, b
}

// at runs the clock to t and feeds lines at t.
func feed(e *Engine, t time.Time, ident string, texts ...string) {
	e.Tick(t)
	for _, s := range texts {
		e.Observe(source.Entry{Time: t, Source: "app", Format: "golog", Ident: ident, Text: s})
	}
}

var base = time.Date(2026, 11, 27, 10, 5, 0, 0, time.UTC)

func TestNewErrorGoesToHourlyDigestOnce(t *testing.T) {
	e, b := setup(t, "")
	feed(e, base, "", "2026/11/27 10:05:00 [batch] camera 1: upload failed: timeout")
	feed(e, base.Add(10*time.Minute), "", "2026/11/27 10:15:00 [batch] camera 2: upload failed: timeout")
	if len(b.mails) != 0 {
		t.Fatalf("P2 must wait for the digest, got %v", b.kinds())
	}
	e.Tick(base.Add(time.Hour)) // 11:05 → digest of 10:00–11:00
	if len(b.mails) != 1 || b.mails[0].Kind != "digest" {
		t.Fatalf("want one digest, got %v", b.kinds())
	}
	m := b.mails[0]
	if !strings.Contains(m.Subject, "1 coisa") || !strings.Contains(m.Text, "novo") || !strings.Contains(m.Text, pasteStart) {
		t.Errorf("digest:\n%s\n%s", m.Subject, m.Text)
	}
	// same error the next hour: known, inside cooldown → no mail
	feed(e, base.Add(70*time.Minute), "", "2026/11/27 11:15:00 [batch] camera 3: upload failed: timeout")
	e.Tick(base.Add(2 * time.Hour))
	if len(b.mails) != 1 {
		t.Errorf("cooldown broken: %v", b.kinds())
	}
}

func TestIgnoredNeverMails(t *testing.T) {
	e, b := setup(t, "")
	feed(e, base, "", "2026/11/27 10:05:00 [camera] ZT1 · canal 3: failed → offline")
	e.Tick(base.Add(time.Hour))
	if len(b.mails) != 0 || e.St.Day.Ignored != 1 {
		t.Errorf("mails %v ignored %d", b.kinds(), e.St.Day.Ignored)
	}
}

func TestPanicIsUrgentAfterDelay(t *testing.T) {
	e, b := setup(t, "")
	feed(e, base, "", "panic: runtime error: index out of range [3] with length 3\n\ngoroutine 1 [running]:\n\t/x/backend/isup/s.go:2 +0x1")
	e.Tick(base.Add(5 * time.Second))
	if len(b.mails) != 0 {
		t.Fatal("should wait urgent_delay for context")
	}
	feed(e, base.Add(6*time.Second), "", "2026/11/27 10:05:06 Mavonela API on :8105")
	e.Tick(base.Add(20 * time.Second))
	if len(b.mails) != 1 || b.mails[0].Kind != "urgent" || !strings.Contains(b.mails[0].Subject, "P1") {
		t.Fatalf("want urgent mail, got %v", b.kinds())
	}
	if !strings.Contains(b.mails[0].Text, "Mavonela API on") {
		t.Error("context after the panic is missing")
	}
	if f := b.mails[0].Files; len(f) != 1 || !strings.HasSuffix(f[0].Name, ".md") || !strings.Contains(string(f[0].Body), "Mavonela API on") {
		t.Errorf("want the .md attachment with the context, got %v", f)
	}
	// again 10 minutes later: cooldown
	feed(e, base.Add(10*time.Minute), "", "panic: runtime error: index out of range [4] with length 4\n\ngoroutine 1 [running]:\n\t/x/backend/isup/s.go:2 +0x1")
	e.Tick(base.Add(11 * time.Minute))
	if len(b.mails) != 1 {
		t.Errorf("second panic within cooldown mailed again: %v", b.kinds())
	}
}

func TestCrashLoopOpensAndCloses(t *testing.T) {
	e, b := setup(t, "")
	for i := 1; i <= 3; i++ {
		feed(e, base.Add(time.Duration(i)*time.Minute), "systemd",
			"mavonela.service: Main process exited, code=exited, status=226/NAMESPACE",
			"mavonela.service: Scheduled restart job, restart counter is at "+string(rune('0'+i))+".")
	}
	e.Tick(base.Add(4 * time.Minute))
	if len(b.mails) != 1 || !strings.Contains(b.mails[0].Subject, "ciclo") {
		t.Fatalf("want crash-loop mail, got %v %v", b.kinds(), b.mails)
	}
	e.Tick(base.Add(40 * time.Minute)) // quiet for 2 × restart window
	e.Tick(base.Add(41 * time.Minute))
	if len(b.mails) != 2 || !strings.Contains(b.mails[1].Subject, "resolvido") {
		t.Fatalf("want resolved mail, got %v", b.kinds())
	}
}

func TestBurstOpensUnreachable(t *testing.T) {
	e, b := setup(t, "")
	for i := 0; i < 5; i++ {
		e.Observe(source.Entry{Time: base.Add(time.Duration(i) * time.Second), Source: "nginx", Format: "nginx_error",
			Text: `2026/11/27 10:05:0` + string(rune('0'+i)) + ` [error] 1#1: *1 connect() failed (111: Connection refused) while connecting to upstream, client: 1.2.3.4, server: x, request: "GET / HTTP/2.0", upstream: "http://127.0.0.1:8105/", host: "x"`})
	}
	e.Tick(base.Add(30 * time.Second))
	if len(b.mails) != 1 || !strings.Contains(b.mails[0].Subject, "não está a responder") {
		t.Fatalf("got %v", b.kinds())
	}
}

func TestSpike(t *testing.T) {
	e, b := setup(t, "")
	// one a day for a week: known and quiet
	for d := 7; d >= 1; d-- {
		feed(e, base.Add(-time.Duration(d)*24*time.Hour), "", "2026/11/20 10:05:00 [push] send failed: timeout")
	}
	b.mails = nil
	e.St.FPs[only(e)].Mailed = base.Add(-24 * time.Hour)
	for i := 0; i < 20; i++ {
		feed(e, base.Add(time.Duration(i)*time.Second), "", "2026/11/27 10:05:00 [push] send failed: timeout")
	}
	e.Tick(base.Add(time.Hour))
	d := b.of("digest")
	if len(d) != 1 || !strings.Contains(d[0].Text, "pico") {
		t.Fatalf("want spike digest, got %v", b.kinds())
	}
}

func only(e *Engine) string {
	for id := range e.St.FPs {
		return id
	}
	return ""
}

func TestDailyAlwaysSentAndResets(t *testing.T) {
	e, b := setup(t, "")
	e.Tick(time.Date(2026, 11, 27, 6, 0, 0, 0, time.UTC))
	feed(e, time.Date(2026, 11, 27, 6, 10, 0, 0, time.UTC), "", `[GIN] 2026/11/27 - 06:10:00 | 200 | 1ms | 1.2.3.4 | GET "/"`)
	e.Tick(time.Date(2026, 11, 27, 7, 31, 0, 0, time.UTC))
	var daily *Mail
	for i := range b.mails {
		if b.mails[i].Kind == "daily" {
			daily = &b.mails[i]
		}
	}
	if daily == nil || !strings.Contains(daily.Subject, "tudo calmo") || !strings.Contains(daily.Text, "2xx: 1") {
		t.Fatalf("daily: %v", b.mails)
	}
	if e.St.Day.HTTP["2xx"] != 0 {
		t.Error("day counters not reset")
	}
}

func TestSeedThenInventory(t *testing.T) {
	e, b := setup(t, "")
	e.Quiet = true
	feed(e, base, "", "2026/11/27 10:05:00 [batch] upload failed: timeout")
	feed(e, base.Add(2*time.Hour), "", "panic: boom\ngoroutine 1 [running]:\n\t/x/backend/a.go:1 +0x1")
	e.Tick(base.Add(3 * time.Hour))
	if len(b.mails) != 0 {
		t.Fatal("quiet mode mailed")
	}
	now := base.Add(3 * time.Hour)
	e.FinishSeed(now)
	e.Quiet = false
	e.Inventory(base.Add(-time.Hour), now)
	if len(b.mails) != 1 || b.mails[0].Kind != "inventory" || !strings.Contains(b.mails[0].Subject, "2 problemas") {
		t.Fatalf("inventory: %v", b.mails)
	}
	// known now: the same error later is not "new"
	feed(e, now.Add(10*time.Minute), "", "2026/11/27 13:15:00 [batch] upload failed: timeout")
	e.Tick(now.Add(2 * time.Hour))
	for _, m := range b.mails[1:] {
		if m.Kind == "digest" {
			t.Errorf("seeded error came back as new: %s", m.Subject)
		}
	}
}

func TestProbeIncident(t *testing.T) {
	e, b := setup(t, "")
	e.Tick(base)
	e.Probe(ProbeResult{Name: "health", Severity: "p1", OK: false, Title: "O serviço não responde", At: base})
	e.Tick(base.Add(20 * time.Second))
	e.Probe(ProbeResult{Name: "health", Severity: "p1", OK: true, Version: "abc", At: base.Add(2 * time.Minute)})
	e.Tick(base.Add(3 * time.Minute))
	if len(b.mails) != 2 || !strings.Contains(b.mails[1].Subject, "resolvido") || e.St.Version != "abc" {
		t.Fatalf("got %v version %q", b.kinds(), e.St.Version)
	}
}

func TestStateRoundTrip(t *testing.T) {
	e, _ := setup(t, "")
	feed(e, base, "", "2026/11/27 10:05:00 [batch] upload failed: timeout")
	dir := t.TempDir()
	if err := e.St.Save(dir); err != nil {
		t.Fatal(err)
	}
	st, err := LoadState(dir)
	if err != nil || len(st.FPs) != 1 {
		t.Fatalf("load: %v %d", err, len(st.FPs))
	}
}

func TestFenceOutgrowsBackticks(t *testing.T) {
	f := fence("a ```` b")
	if !strings.HasPrefix(f, "`````text\n") || !strings.HasSuffix(f, "\n`````\n") {
		t.Fatalf("fence %q", f)
	}
	if slug("Mavonela Staging!") != "mavonela-staging" {
		t.Fatal(slug("Mavonela Staging!"))
	}
}
