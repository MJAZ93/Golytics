// Package forensics reads, at the moment a service dies, what the server knows about it:
// the kernel log (OOM), the unit's systemd properties and cgroup memory events, who ran
// systemctl/kill with sudo, and which binary was running. Read-only: it never changes anything.
package forensics

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/MJAZ93/Golytics/internal/redact"
	"github.com/MJAZ93/Golytics/internal/triage"
)

var (
	reKernel  = regexp.MustCompile(`(?i)out of memory|killed process|oom-kill|invoked oom-killer|oom_reaper`)
	reSudo    = regexp.MustCompile(`^(\S+) \S+ sudo\[\d+\]:\s+(\S+) : .*COMMAND=(.*)$`)
	reStopCmd = regexp.MustCompile(`\b(systemctl|service)\b.*\b(restart|stop|kill|try-restart|reload-or-restart)\b|\b(kill|pkill|killall)\b|\b(reboot|shutdown|poweroff)\b`)
)

func run(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var out, errb bytes.Buffer
	c := exec.CommandContext(ctx, args[0], args[1:]...)
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return out.String(), fmt.Errorf("%v %s", err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

func since(t time.Time) string { return "@" + strconv.FormatInt(t.Unix(), 10) }

// Collect reads the evidence for unit between from and to. With live, it also reads the
// unit's current systemd properties and cgroup counters (only meaningful right after the death).
func Collect(unit string, from, to time.Time, live bool) *triage.Evidence {
	ev := &triage.Evidence{Live: live, KernelFrom: from, KernelTo: to}
	out, err := run("journalctl", "-k", "--since", since(from), "--until", since(to), "-o", "short-iso", "--no-pager", "-q")
	if err != nil {
		ev.Unavailable = append(ev.Unavailable, "log do kernel: "+err.Error())
	} else {
		ev.KernelChecked = true
		for _, l := range lines(out) {
			if reKernel.MatchString(l) && len(ev.Kernel) < 8 {
				ev.Kernel = append(ev.Kernel, redact.Text(l))
			}
		}
	}
	if out, err := run("journalctl", "--since", since(from.Add(-10*time.Minute)), "--until", since(to), "_COMM=sudo", "-o", "short-iso", "--no-pager", "-q"); err == nil {
		for _, l := range lines(out) {
			m := reSudo.FindStringSubmatch(l)
			if m == nil || !reStopCmd.MatchString(m[3]) {
				continue
			}
			// systemctl on another unit is not about this one; kill/reboot may be
			if strings.Contains(m[3], "systemctl") || strings.HasPrefix(strings.TrimSpace(m[3]), "/usr/sbin/service") {
				if !strings.Contains(m[3], unit) {
					continue
				}
			}
			if len(ev.WhoStopped) < 8 {
				ev.WhoStopped = append(ev.WhoStopped, m[1]+" "+m[2]+": "+redact.Text(m[3]))
			}
		}
	}
	props, err := run("systemctl", "show", unit+".service", "-p",
		"NRestarts,MemoryMax,MemoryHigh,MemoryCurrent,MemoryPeak,TimeoutStopUSec,Result,ExecMainCode,ExecMainStatus,ExecMainStartTimestamp,ControlGroup,ExecStart")
	show := map[string]string{}
	if err == nil {
		for _, l := range lines(props) {
			if k, v, ok := strings.Cut(l, "="); ok {
				show[k] = v
			}
		}
	}
	ev.Binary = Binary(show["ExecStart"])
	if live {
		ev.Systemd = map[string]string{}
		for _, k := range []string{"NRestarts", "MemoryMax", "MemoryHigh", "MemoryCurrent", "MemoryPeak", "TimeoutStopUSec", "Result", "ExecMainCode", "ExecMainStatus", "ExecMainStartTimestamp"} {
			if v := show[k]; v != "" && v != "[not set]" {
				ev.Systemd[k] = v
			}
		}
		if cg := show["ControlGroup"]; cg != "" {
			if b, err := os.ReadFile("/sys/fs/cgroup" + cg + "/memory.events"); err == nil {
				ev.MemEvents = map[string]int{}
				for _, l := range lines(string(b)) {
					if f := strings.Fields(l); len(f) == 2 {
						ev.MemEvents[f[0]], _ = strconv.Atoi(f[1])
					}
				}
			}
		}
	}
	return ev
}

var reExecPath = regexp.MustCompile(`path=(\S+)`)

// Binary describes the executable of an ExecStart property: path · size · modified · sha256.
func Binary(execStart string) string {
	m := reExecPath.FindStringSubmatch(execStart)
	if m == nil {
		return ""
	}
	path := m[1]
	st, err := os.Stat(path)
	if err != nil {
		return path + " (não consegui ler: " + err.Error() + ")"
	}
	desc := fmt.Sprintf("%s · %d MB · modificado %s", path, st.Size()>>20, st.ModTime().Format("02/01/2006 15:04"))
	if f, err := os.Open(path); err == nil {
		h := sha256.New()
		if _, err := io.Copy(h, io.LimitReader(f, 512<<20)); err == nil {
			desc += " · sha256 " + hex.EncodeToString(h.Sum(nil))[:12]
		}
		f.Close()
	}
	return desc
}

// BinaryOf describes the binary a unit runs now.
func BinaryOf(unit string) string {
	if unit == "" {
		return ""
	}
	out, err := run("systemctl", "show", unit+".service", "-p", "ExecStart")
	if err != nil {
		return ""
	}
	return Binary(out)
}

func lines(s string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			out = append(out, l)
		}
	}
	return out
}
