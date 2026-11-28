package triage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MJAZ93/Golytics/internal/source"
)

// The EDM IDA case of 26/11: bo_2 killed with SIGKILL three times in a few minutes while the
// app was answering 200s and logging GORM's harmless «record not found».
func edmLoop(e *Engine, t0 time.Time, stopTimeout bool) time.Time {
	app := func(t time.Time, text string) {
		e.Observe(source.Entry{Time: t, Source: "app", Format: "golog", Text: text})
	}
	sys := func(t time.Time, text string) {
		e.Observe(source.Entry{Time: t, Source: "app", Format: "golog", Ident: "systemd", Text: text})
	}
	t := t0
	for i := 1; i <= 3; i++ {
		e.Tick(t)
		app(t, "2026/11/26 14:24:44 /build/edm/backend/dao/inspeccao_completar_dao.go:151 record not found\n[11.951ms] [rows:0] SELECT (btrim(COALESCE(ponto_fornecimento, '')) = '') AS ponto_fornecimento FROM inspeccoes WHERE id = 42")
		app(t, "[GIN] 2026/11/26 - 14:24:44 | 200 |  398.289071ms |     172.25.0.4 | POST    \"/api/v1/pub/inspeccoes/completar-dados\"")
		for j := 0; j < 6; j++ {
			app(t.Add(time.Duration(j)*time.Second), fmt.Sprintf("[GIN] 2026/11/26 - 14:24:45 | 200 |     721.591µs |     172.25.0.4 | GET     \"/v1/inspeccoes/status?codigoSincronizacao=%d\"", j))
		}
		t = t.Add(7 * time.Second)
		if stopTimeout {
			sys(t, "Stopping bo_2.service - EDM BO...")
			t = t.Add(90 * time.Second)
			sys(t, "bo_2.service: State 'stop-sigterm' timed out. Killing.")
			sys(t, "bo_2.service: Killing process 4242 (bo_2) with signal SIGKILL.")
		}
		sys(t, "bo_2.service: Main process exited, code=killed, status=9/KILL")
		sys(t, "bo_2.service: Failed with result 'signal'.")
		t = t.Add(5 * time.Second)
		sys(t, fmt.Sprintf("bo_2.service: Scheduled restart job, restart counter is at %d.", i))
		sys(t, "Stopped bo_2.service - EDM BO.")
		sys(t, "Started bo_2.service - EDM BO.")
		t = t.Add(40 * time.Second)
	}
	return t
}

func edmSetup(t *testing.T, ev *Evidence) (*Engine, *box) {
	e, b := setup(t, `,"project":"EDM IDA","sources":[{"name":"app","type":"journald","unit":"bo_2","format":"golog"}]`)
	e.Forensics = func(unit string, from, to time.Time) *Evidence {
		if unit != "bo_2" {
			t.Errorf("forensics for %q", unit)
		}
		return ev
	}
	e.Binary = "/opt/edm/bo_2 · 31 MB · modificado 25/11/2026 18:02 · sha256 3fa9c1d2e4b7"
	return e, b
}

var t26 = time.Date(2026, 11, 26, 14, 20, 0, 0, time.UTC)

func urgentText(t *testing.T, b *box) string {
	t.Helper()
	u := b.of("urgent")
	if len(u) == 0 {
		t.Fatalf("no urgent mail: %v", b.kinds())
	}
	return u[0].Subject + "\n" + u[0].Text
}

func TestDeathOOM(t *testing.T) {
	ev := &Evidence{KernelChecked: true, KernelFrom: t26, KernelTo: t26.Add(10 * time.Minute), Live: true,
		Kernel: []string{
			"2026-11-26T14:24:52+0200 edm kernel: bo_2 invoked oom-killer: gfp_mask=0xcc0(GFP_KERNEL), order=0, oom_score_adj=0",
			"2026-11-26T14:24:52+0200 edm kernel: oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=/,mems_allowed=0,oom_memcg=/system.slice/bo_2.service,task_memcg=/system.slice/bo_2.service,task=bo_2,pid=4242,uid=1001",
			"2026-11-26T14:24:52+0200 edm kernel: Memory cgroup out of memory: Killed process 4242 (bo_2) total-vm:3001234kB, anon-rss:2043904kB, file-rss:0kB",
		},
		Systemd:   map[string]string{"NRestarts": "3", "MemoryMax": "2147483648", "MemoryPeak": "2147221504", "TimeoutStopUSec": "1min 30s"},
		MemEvents: map[string]int{"oom": 3, "oom_kill": 3}}
	e, b := edmSetup(t, ev)
	end := edmLoop(e, t26, false)
	e.Tick(end.Add(20 * time.Second))
	txt := urgentText(t, b)
	for _, want := range []string{"morto pelo OOM killer", "RSS 1.9 GB", "limite do serviço 2.0 GB", "cgroup do serviço", "Confiança: alta", "3 reinícios", "sha256 3fa9c1d2e4b7"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in\n%s", want, txt)
		}
	}
	if strings.Contains(txt, "inspeccao_completar_dao") || strings.Contains(txt, "| 200 |") {
		t.Errorf("noise in the mail:\n%s", txt)
	}
	sample(t, "1-oom", b)
}

func TestDeathStopTimeout(t *testing.T) {
	ev := &Evidence{KernelChecked: true, KernelFrom: t26, KernelTo: t26.Add(10 * time.Minute), Live: true,
		Systemd:    map[string]string{"NRestarts": "3", "TimeoutStopUSec": "1min 30s"},
		WhoStopped: []string{"2026-11-26T14:22:01+0200 edm sudo[9911]: deploy : TTY=pts/0 ; PWD=/opt/edm ; USER=root ; COMMAND=/usr/bin/systemctl restart bo_2"}}
	e, b := edmSetup(t, ev)
	end := edmLoop(e, t26, true)
	e.Tick(end.Add(20 * time.Second))
	txt := urgentText(t, b)
	for _, want := range []string{"TimeoutStopSec (1min 30s)", "SIGKILL", "systemctl restart bo_2", "timeout ao parar", "paragem pedida"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in\n%s", want, txt)
		}
	}
	sample(t, "2-stop-timeout", b)
}

func TestDeathExternalKill(t *testing.T) {
	ev := &Evidence{KernelChecked: true, KernelFrom: t26, KernelTo: t26.Add(10 * time.Minute), Live: true,
		Systemd: map[string]string{"NRestarts": "3", "MemoryMax": "infinity", "MemoryPeak": "412000256"}, MemEvents: map[string]int{}}
	e, b := edmSetup(t, ev)
	end := edmLoop(e, t26, false)
	e.Tick(end.Add(20 * time.Second))
	txt := urgentText(t, b)
	for _, want := range []string{"SIGKILL vindo de fora", "nenhuma linha de OOM", "a app estava saudável; a morte veio de fora", "Comandos de administração (sudo systemctl/kill) nessa janela: nenhum", "Confiança: média"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in\n%s", want, txt)
		}
	}
	sample(t, "3-kill-externo", b)
}

// The backlog case: Golytics reads these lines two days late. One block, already over, and
// the cycle's real length, not the 46 h between the death and the reading.
func TestDeathReadLateIsOneBlock(t *testing.T) {
	e, b := edmSetup(t, &Evidence{KernelChecked: true, KernelFrom: t26, KernelTo: t26.Add(10 * time.Minute)})
	wall := time.Date(2026, 11, 28, 12, 24, 10, 0, time.UTC)
	e.Tick(wall)
	// the whole backlog arrives within a second of wall-clock time
	e.wall = wall
	tt := t26
	for i := 1; i <= 3; i++ {
		e.Observe(source.Entry{Time: tt, Source: "app", Format: "golog", Ident: "systemd", Text: "bo_2.service: Main process exited, code=killed, status=9/KILL"})
		e.Observe(source.Entry{Time: tt, Source: "app", Format: "golog", Ident: "systemd", Text: fmt.Sprintf("bo_2.service: Scheduled restart job, restart counter is at %d.", i)})
		e.Observe(source.Entry{Time: tt.Add(2 * time.Second), Source: "app", Format: "golog", Ident: "systemd", Text: "Started bo_2.service - EDM BO."})
		tt = tt.Add(time.Minute)
	}
	e.Observe(source.Entry{Time: tt.Add(30 * time.Minute), Source: "app", Format: "golog", Text: "[GIN] 2026/11/26 - 14:55:00 | 200 | 1ms | 172.25.0.4 | GET \"/\""})
	e.Tick(wall.Add(time.Second))
	e.Tick(wall.Add(20 * time.Second))
	u := b.of("urgent")
	if len(u) != 1 {
		t.Fatalf("want one mail, got %v", b.kinds())
	}
	if n := strings.Count(u[0].Text, "### "); n != 1 {
		t.Errorf("want one block, got %d:\n%s", n, u[0].Text)
	}
	for _, want := range []string{"[resolvido]", "ao fim de 2 min", "só lido agora"} {
		if !strings.Contains(u[0].Text, want) {
			t.Errorf("missing %q in\n%s", want, u[0].Text)
		}
	}
	if strings.Contains(u[0].Text, "46 h") {
		t.Errorf("still says 46 h:\n%s", u[0].Text)
	}
	sample(t, "4-lido-com-atraso", b)
}

// sample writes the mails as .md when GOLYTICS_SAMPLES is set (to look at them).
func sample(t *testing.T, name string, b *box) {
	dir := os.Getenv("GOLYTICS_SAMPLES")
	if dir == "" {
		return
	}
	for _, m := range b.of("urgent") {
		for _, f := range m.Files {
			os.WriteFile(filepath.Join(dir, name+".md"), []byte("Assunto: "+m.Subject+"\n\n"+string(f.Body)), 0o644)
		}
		os.WriteFile(filepath.Join(dir, name+".html"), []byte(m.HTML), 0o644)
	}
}
