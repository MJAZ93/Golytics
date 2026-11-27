// Package probe runs the timed checks: HTTP health, free disk, TLS certificate, and a log
// file written by a cron job (backups).
package probe

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/MJAZ93/AlwaysDevOPS/internal/config"
	"github.com/MJAZ93/AlwaysDevOPS/internal/triage"
)

// Run checks every probe on its own timer and sends the results until ctx ends.
func Run(ctx context.Context, probes []config.Probe, out chan<- triage.ProbeResult) {
	for _, p := range probes {
		go func(p config.Probe) {
			fails := 0
			check := func() {
				r := Check(ctx, p)
				if p.Type == "http" {
					// one slow answer is not an outage: only after N in a row
					if !r.OK {
						fails++
						if fails < p.Fails {
							return
						}
						r.Title = fmt.Sprintf("%s (%d verificações seguidas)", r.Title, fails)
					} else {
						fails = 0
					}
				}
				select {
				case out <- r:
				case <-ctx.Done():
				}
			}
			check()
			t := time.NewTicker(p.Every.Duration)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					check()
				}
			}
		}(p)
	}
}

// Check runs one probe once.
func Check(ctx context.Context, p config.Probe) triage.ProbeResult {
	r := triage.ProbeResult{Name: p.Name, Severity: p.Severity, OK: true, At: time.Now()}
	switch p.Type {
	case "http":
		r.Severity = "p1"
		httpCheck(ctx, p, &r)
	case "disk":
		var st syscall.Statfs_t
		if err := syscall.Statfs(p.Path, &st); err != nil {
			r.OK, r.Title = false, "não consegui ler o disco de "+p.Path
			r.Detail = err.Error()
			break
		}
		free := float64(st.Bavail) / float64(st.Blocks) * 100
		freeGB := float64(st.Bavail) * float64(st.Bsize) / 1e9
		if free < p.MinFreePct {
			r.OK, r.Severity = false, "p1"
			r.Title = fmt.Sprintf("Disco quase cheio em %s", p.Path)
		} else if free < p.WarnFreePct {
			r.OK = false
			r.Title = fmt.Sprintf("Pouco espaço em disco em %s", p.Path)
		}
		r.Detail = fmt.Sprintf("livre: %.1f%% (%.1f GB)", free, freeGB)
	case "tls":
		tlsCheck(p, &r)
	case "logfile":
		logfileCheck(p, &r)
	}
	return r
}

func httpCheck(ctx context.Context, p config.Probe, r *triage.ProbeResult) {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(c, "GET", p.URL, nil)
	req.Header.Set("User-Agent", "AlwaysDevOPS")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.OK, r.Title, r.Detail = false, "O serviço não responde ("+p.Name+")", err.Error()
		return
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode >= 300 {
		r.OK, r.Title = false, fmt.Sprintf("O serviço responde %d (%s)", res.StatusCode, p.Name)
		r.Detail = strings.TrimSpace(string(body))
		if len(r.Detail) > 400 {
			r.Detail = r.Detail[:400]
		}
		return
	}
	if p.VersionPath != "" {
		var v any
		if json.Unmarshal(body, &v) == nil {
			for _, k := range strings.Split(p.VersionPath, ".") {
				m, ok := v.(map[string]any)
				if !ok {
					v = nil
					break
				}
				v = m[k]
			}
			if s, ok := v.(string); ok {
				r.Version = s
			}
		}
	}
}

func tlsCheck(p config.Probe, r *triage.ProbeResult) {
	host := p.Host
	if !strings.Contains(host, ":") {
		host += ":443"
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", host, &tls.Config{ServerName: strings.Split(p.Host, ":")[0]})
	if err != nil {
		r.OK, r.Title, r.Detail = false, "Certificado TLS de "+p.Host+" com problema", err.Error()
		return
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		r.OK, r.Title = false, "Sem certificado em "+p.Host
		return
	}
	days := int(time.Until(certs[0].NotAfter).Hours() / 24)
	r.Detail = fmt.Sprintf("expira a %s (%d dias)", certs[0].NotAfter.Format("02/01/2006"), days)
	if days < p.WarnDays {
		r.OK = false
		r.Title = fmt.Sprintf("O certificado de %s expira em %d dias", p.Host, days)
		if days < 3 {
			r.Severity = "p1"
		}
	}
}

// logfileCheck: the last good line must come after the last error line, and the file must
// have been written within max_age (else the job did not run).
func logfileCheck(p config.Probe, r *triage.ProbeResult) {
	st, err := os.Stat(p.Path)
	if err != nil {
		r.OK, r.Title, r.Detail = false, "Não encontro "+p.Path, err.Error()
		return
	}
	f, err := os.Open(p.Path)
	if err != nil {
		r.OK, r.Title, r.Detail = false, "Não consigo ler "+p.Path, err.Error()
		return
	}
	defer f.Close()
	const tail = 16 << 10
	if st.Size() > tail {
		f.Seek(st.Size()-tail, io.SeekStart)
	}
	b, _ := io.ReadAll(f)
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	lastOK, lastErr := -1, -1
	if p.OKRe == nil {
		// no "good line" pattern: the last run is the last few lines
		lastOK = len(lines) - 6
	}
	for i, l := range lines {
		if p.OKRe != nil && p.OKRe.MatchString(l) {
			lastOK = i
		}
		if p.ErrorRe != nil && p.ErrorRe.MatchString(l) {
			lastErr = i
		}
	}
	last := lines
	if len(last) > 6 {
		last = last[len(last)-6:]
	}
	r.Detail = "últimas linhas de " + p.Path + ":\n" + strings.Join(last, "\n")
	switch {
	case lastErr > lastOK:
		r.OK, r.Title = false, p.Name+": a última execução falhou"
	case lastOK < 0 && p.OKRe != nil:
		r.OK, r.Title = false, p.Name+": nenhuma execução com sucesso no ficheiro"
	case p.MaxAge.Duration > 0 && time.Since(st.ModTime()) > p.MaxAge.Duration:
		r.OK, r.Title = false, fmt.Sprintf("%s: não corre há %s", p.Name, time.Since(st.ModTime()).Round(time.Hour))
	}
}
