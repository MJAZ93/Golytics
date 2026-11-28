package triage

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Death is one end of the main process, put together from the unit's own systemd lines:
// "Stopping…", "State 'stop-sigterm' timed out. Killing.", "Main process exited, code=…,
// status=…", "Failed with result '…'", "Scheduled restart job…".
type Death struct {
	At          time.Time `json:"at"`
	Code        string    `json:"code,omitempty"`   // exited | killed | dumped
	Status      string    `json:"status,omitempty"` // "9/KILL", "2", "1/FAILURE"
	Result      string    `json:"result,omitempty"` // signal | exit-code | oom-kill | timeout | core-dump
	Stopping    bool      `json:"stopping,omitempty"`
	StopTimeout bool      `json:"stop_timeout,omitempty"`
	OOM         bool      `json:"oom,omitempty"`
	Panic       string    `json:"panic,omitempty"` // first lines of a Go panic just before
	Before      []string  `json:"before,omitempty"`
	Omitted     int       `json:"omitted,omitempty"` // noise lines left out of Before
}

var (
	reMainExit = regexp.MustCompile(`Main process exited, code=(\w+), status=([^\s,]+)`)
	reResult   = regexp.MustCompile(`Failed with result '([\w-]+)'`)
	reTimedOut = regexp.MustCompile(`State '([\w-]+)' timed out\. Killing`)
)

// deathLine feeds one systemd line of a unit; it returns true when it belonged to a death.
func (e *Engine) deathLine(src, line string, t time.Time) {
	d := e.dying[src]
	start := func() *Death {
		if d == nil {
			before, omitted := e.lastWords(src)
			d = &Death{At: t, Before: before, Omitted: omitted}
			if p := e.lastPanic[src]; p != "" && t.Sub(e.lastPanicAt[src]) < time.Minute {
				d.Panic = p
			}
			e.dying[src] = d
		}
		return d
	}
	switch {
	case strings.HasPrefix(line, "Stopping "):
		start().Stopping = true
	case reTimedOut.MatchString(line):
		start().StopTimeout = true
	case reMainExit.MatchString(line):
		m := reMainExit.FindStringSubmatch(line)
		if m[1] == "exited" && m[2] == "0/SUCCESS" && d == nil {
			return
		}
		x := start()
		x.Code, x.Status, x.At = m[1], m[2], t
	case strings.Contains(line, "OOM killer") || strings.Contains(line, "oom-kill"):
		start().OOM = true
		if m := reResult.FindStringSubmatch(line); m != nil {
			d.Result = m[1]
		}
	case reResult.MatchString(line):
		start().Result = reResult.FindStringSubmatch(line)[1]
	case strings.HasPrefix(line, "Started "):
		if d != nil {
			e.deaths[src] = append(e.deaths[src], *d)
			if len(e.deaths[src]) > 20 {
				e.deaths[src] = e.deaths[src][len(e.deaths[src])-20:]
			}
			delete(e.dying, src)
		}
		e.started[src] = t
	}
}

// lastDeath is the death being put together, or the last one finished.
func (e *Engine) lastDeath(src string) *Death {
	if d := e.dying[src]; d != nil {
		return d
	}
	if ds := e.deaths[src]; len(ds) > 0 {
		return &ds[len(ds)-1]
	}
	return nil
}

var (
	reGin2xx  = regexp.MustCompile(`\[GIN\][^|]*\|\s*[123]\d\d\s*\|`)
	reNoise   = regexp.MustCompile(`record not found`)
	reSystemd = regexp.MustCompile(`^[\w@.-]+\.service: |^(Started|Stopped|Stopping|Starting) `)
	reWarnErr = regexp.MustCompile(`(?i)\b(error|err|warn|warning|fatal|panic|failed|fail|timeout|refused|denied|cannot|unable|killed)\b|\|\s*5\d\d\s*\|`)
)

// lastWords are the lines before a death without the noise that misleads: successful
// requests and GORM's «record not found» (a normal empty result, logged at error level).
func (e *Engine) lastWords(src string) (out []string, omitted int) {
	for _, l := range e.ring[src] {
		first, _, _ := strings.Cut(l, "\n")
		if reSystemd.MatchString(first) {
			continue
		}
		if reGin2xx.MatchString(first) || reNoise.MatchString(first) ||
			e.cfg.Thresholds.ContextNoiseRe != nil && e.cfg.Thresholds.ContextNoiseRe.MatchString(first) {
			omitted++
			continue
		}
		out = append(out, l)
	}
	return out, omitted
}

func errorLines(lines []string) []string {
	var out []string
	for _, l := range lines {
		first, _, _ := strings.Cut(l, "\n")
		if reWarnErr.MatchString(first) {
			out = append(out, l)
		}
	}
	return out
}

// Evidence is what the server says about a death, read when the incident opens (read-only).
type Evidence struct {
	Kernel        []string // oom-kill / Killed process lines from the kernel log
	KernelChecked bool     // the kernel log was read (so no lines means no OOM)
	KernelFrom    time.Time
	KernelTo      time.Time
	Systemd       map[string]string // systemctl show: NRestarts, MemoryMax, MemoryPeak, TimeoutStopUSec, Result…
	MemEvents     map[string]int    // the unit's cgroup memory.events (oom, oom_kill, max)
	WhoStopped    []string          // sudo / systemctl / kill lines around the death
	Binary        string            // path · size · modified · sha256
	Live          bool              // systemd and memory.events are now, not at the time of the death
	Unavailable   []string          // what could not be read, and why
}

// Verdict is the one-line answer at the top of the mail.
type Verdict struct {
	Short, Cause, Confidence, Next string
	External                       bool // the process was killed from outside, not by its own code
}

var reRSS = regexp.MustCompile(`anon-rss:(\d+)kB`)

func mb(kb int) string {
	if kb >= 1024*1024 {
		return fmt.Sprintf("%.1f GB", float64(kb)/1024/1024)
	}
	return fmt.Sprintf("%d MB", kb/1024)
}

func bytesStr(s string) string {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n == 1<<63-1 {
		return "sem limite"
	}
	return mb(int(n / 1024))
}

// diagnose turns a death and its evidence into a verdict.
func diagnose(d *Death, ev *Evidence) Verdict {
	if d == nil {
		return Verdict{Short: "causa por apurar", Cause: "não vi como o processo terminou (sem linhas do systemd)", Confidence: "baixa",
			Next: "ver `systemctl status` e o journal da unit à volta da hora"}
	}
	limit := ""
	if ev != nil && ev.Systemd["MemoryMax"] != "" {
		limit = "limite do serviço " + bytesStr(ev.Systemd["MemoryMax"])
	}
	oomKernel := ""
	if ev != nil {
		for _, k := range ev.Kernel {
			if strings.Contains(k, "Killed process") || strings.Contains(k, "oom-kill") {
				oomKernel = k
			}
		}
	}
	memKill := ev != nil && ev.Live && ev.MemEvents["oom_kill"] > 0
	signal := d.Code == "killed"
	switch {
	case d.OOM || d.Result == "oom-kill" || oomKernel != "" || memKill && d.Status == "9/KILL":
		cause := "morto pelo OOM killer (falta de memória)"
		var facts []string
		if m := reRSS.FindStringSubmatch(oomKernel); m != nil {
			kb, _ := strconv.Atoi(m[1])
			facts = append(facts, "RSS "+mb(kb))
		}
		if limit != "" {
			facts = append(facts, limit)
		}
		if strings.Contains(oomKernel, "CONSTRAINT_MEMCG") || memKill {
			facts = append(facts, "o limite foi o do cgroup do serviço")
		} else if oomKernel != "" {
			facts = append(facts, "faltou memória ao servidor inteiro")
		}
		if len(facts) > 0 {
			cause += ": " + strings.Join(facts, ", ")
		}
		return Verdict{Short: "morto pelo OOM killer", Cause: cause, Confidence: "alta",
			Next: "ver o que cresce em memória antes da morte (fuga, cache, lote grande) ou subir MemoryMax/RAM"}
	case d.StopTimeout:
		to := ""
		if ev != nil && ev.Systemd["TimeoutStopUSec"] != "" {
			to = " (" + ev.Systemd["TimeoutStopUSec"] + ")"
		}
		v := Verdict{Short: "não parou a tempo e levou SIGKILL", Cause: "alguém mandou parar/reiniciar o serviço e a app não terminou dentro do TimeoutStopSec" + to + ": o systemd matou-a com SIGKILL",
			Confidence: "alta", External: true,
			Next: "tratar o SIGTERM na app (shutdown com prazo) e ver quem pediu a paragem"}
		return v
	case d.Panic != "":
		return Verdict{Short: "panic na app", Cause: "a app rebentou: " + firstLineOf(d.Panic), Confidence: "alta",
			Next: "corrigir o panic (stack abaixo)"}
	case d.Code == "dumped":
		return Verdict{Short: "crash com core dump", Cause: "o processo rebentou com core dump (" + d.Status + ")", Confidence: "alta",
			Next: "ver o crash (cgo, memória corrompida, SIGSEGV/SIGABRT)"}
	case signal && d.Status == "9/KILL":
		v := Verdict{Short: "SIGKILL vindo de fora", Cause: "SIGKILL vindo de fora: não foi o OOM killer nem um timeout de paragem do systemd", Confidence: "média", External: true,
			Next: "procurar quem mata o processo (kill -9 manual, script, watchdog, deploy)"}
		if ev != nil && len(ev.WhoStopped) > 0 {
			v.Cause += "; nessa janela houve comandos de administração (abaixo)"
		}
		return v
	case signal && (d.Status == "15/TERM" || d.Status == "2/INT" || d.Status == "1/HUP"):
		return Verdict{Short: "parado com " + d.Status, Cause: "o processo recebeu " + d.Status + " (paragem pedida) e o systemd voltou a arrancá-lo", Confidence: "média", External: true,
			Next: "ver quem pediu a paragem (abaixo) e se a app sai com código 0 no SIGTERM"}
	case signal:
		return Verdict{Short: "morto pelo sinal " + d.Status, Cause: "o processo foi morto pelo sinal " + d.Status, Confidence: "média", External: true,
			Next: "ver quem envia o sinal"}
	case d.Code == "exited":
		return Verdict{Short: "a app saiu com código " + d.Status, Cause: "a app terminou sozinha com o código " + d.Status + " (log.Fatal, os.Exit ou erro no arranque)", Confidence: "média",
			Next: "ver as linhas de erro antes da saída (abaixo) e onde a app chama os.Exit/log.Fatal"}
	}
	return Verdict{Short: "causa por apurar", Cause: "o processo terminou sem dizer porquê", Confidence: "baixa", Next: "ver o journal da unit"}
}

func firstLineOf(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}

func exitText(d *Death) string {
	if d == nil {
		return ""
	}
	var p []string
	if d.Code != "" {
		p = append(p, "code="+d.Code+", status="+d.Status)
	}
	if d.Result != "" {
		p = append(p, "result '"+d.Result+"'")
	}
	if d.StopTimeout {
		p = append(p, "timeout ao parar")
	}
	if d.Stopping {
		p = append(p, "paragem pedida")
	}
	return strings.Join(p, " · ")
}

// EvidenceText is the evidence as the mail shows it (for the CLI).
func EvidenceText(ev *Evidence, loc *time.Location) string {
	return strings.Join(evidenceLines(ev, loc), "\n")
}
