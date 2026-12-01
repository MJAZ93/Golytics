package setup

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/MJAZ93/Golytics/internal/config"
)

// Plan is what will be installed: detection plus the answers.
type Plan struct {
	Name     string // display name ("Mavonela")
	Instance string // systemd instance and file names ("mavonela")
	Found    Found
	To       []string
	Timezone string
	DailyAt  string
	// what to watch (keys of Items)
	On map[string]bool
	// SMTP_* lines for the env file
	SMTP map[string]string
}

// Item is one thing the instance can watch, shown as a checkbox.
type Item struct {
	Key, Label string
}

// Items lists what detection found, in display order.
func (p *Plan) Items() []Item {
	f := p.Found
	items := []Item{{"journal", fmt.Sprintf("Logs do serviço %s (%s)", f.Service.Unit, f.Format)}}
	if f.HealthURL != "" {
		l := "Health: " + f.HealthURL
		if f.VersionKey != "" {
			l += " (versão em " + f.VersionKey + ")"
		}
		items = append(items, Item{"health", l})
	}
	if f.Nginx != nil {
		items = append(items, Item{"nginx", "nginx: erros do site " + strings.Join(f.Nginx.Domains, ", ")})
		if f.Nginx.TLSHost != "" {
			items = append(items, Item{"tls", "Certificado TLS de " + f.Nginx.TLSHost})
		}
	}
	if f.Postgres != nil {
		items = append(items, Item{"postgres", fmt.Sprintf("Postgres: erros da base %s (%s)", f.Postgres.DB, f.Postgres.File)})
	}
	items = append(items, Item{"disk", "Espaço em disco (/)"})
	if f.BackupLog != "" {
		items = append(items, Item{"backup", "Cron com log: " + f.BackupLog})
	}
	return items
}

// Config builds the JSON config of the instance; it is checked by config.Parse before use.
func (p *Plan) Config() ([]byte, error) {
	f := p.Found
	on := func(k string) bool { return p.On == nil || p.On[k] }
	type obj = map[string]any
	var sources []obj
	sources = append(sources, obj{"name": "app", "type": "journald", "unit": f.Service.Unit, "format": f.Format})
	var ignore []obj
	if f.Nginx != nil && on("nginx") {
		var only []string
		for _, port := range f.Nginx.Ports {
			only = append(only, fmt.Sprintf(`127\.0\.0\.1:%d`, port), fmt.Sprintf(`localhost:%d`, port))
		}
		if len(f.Nginx.Domains) > 0 {
			var ds []string
			for _, d := range f.Nginx.Domains {
				ds = append(ds, regexp.QuoteMeta(d))
			}
			only = append(only, `server: (`+strings.Join(ds, "|")+`),`)
		}
		sources = append(sources, obj{"name": "nginx", "type": "file", "path": f.Nginx.ErrorLog, "format": "nginx_error", "only": strings.Join(only, "|")})
		ignore = append(ignore,
			obj{"match": `readv\(\) failed \(104: Connection reset by peer\) while reading upstream.*request: "POST / `, "why": "scanners que fazem POST / e fecham a ligação"},
			obj{"match": `upstream prematurely closed connection while reading upstream.*/(events|stream|live|hls|ws|sse)`, "why": "streams cortados quando o serviço reinicia ou o cliente sai"},
			obj{"match": `connect\(\) failed \(111: Connection refused\) while connecting to upstream`, "source": "nginx",
				"why": "o serviço a reiniciar (deploy): uma paragem real é apanhada pelo health e pelo ciclo de reinícios"})
	}
	if f.Postgres != nil && on("postgres") {
		who := regexp.QuoteMeta(f.Postgres.DB)
		if f.Postgres.User != "" {
			who = regexp.QuoteMeta(f.Postgres.User) + "@" + who
		} else {
			who = `\S+@` + who
		}
		sources = append(sources, obj{"name": "postgres", "type": "file", "path": f.Postgres.File, "format": "postgres",
			"only": who + ` |\] (FATAL|PANIC):`})
	}
	// Transient failures are not bugs in the app: a Postgres restart (system updates) shows up in
	// the Postgres log and again in every query the app had in flight (57P01/57P03), and network
	// timeouts come from things outside the system (cameras, connectors, external APIs). A real
	// outage is still caught by the health probe and the restart cycle; slow SQL has its own detector.
	ignore = append(ignore,
		obj{"match": `(SQLSTATE 57P0[1-3]|FATAL: +(terminating (autovacuum process|connection) due to administrator command|the database system is (shutting down|starting up|in recovery mode)))`,
			"why": "Postgres a reiniciar (actualizações do sistema): o health e o ciclo de reinícios cobrem uma paragem real"},
		obj{"match": `(context deadline exceeded|Client\.Timeout exceeded|i/o timeout|TLS handshake timeout|timed out)`, "source": "app",
			"why": "timeouts de rede (câmaras, conectores, APIs externas) não são erros do sistema; SQL lento tem detector próprio"})
	var probes []obj
	if f.HealthURL != "" && on("health") {
		h := obj{"name": "health", "type": "http", "url": f.HealthURL, "every": "30s", "fails": 3}
		if f.VersionKey != "" {
			h["version_path"] = f.VersionKey
		}
		probes = append(probes, h)
	}
	if on("disk") {
		probes = append(probes, obj{"name": "disk", "type": "disk", "path": "/", "warn_free_pct": 15, "min_free_pct": 8, "every": "5m"})
	}
	if f.Nginx != nil && f.Nginx.TLSHost != "" && on("tls") {
		probes = append(probes, obj{"name": "tls", "type": "tls", "host": f.Nginx.TLSHost, "warn_days": 14, "every": "6h"})
	}
	if f.BackupLog != "" && on("backup") {
		probes = append(probes, obj{"name": "cron", "type": "logfile", "path": f.BackupLog,
			"error": `(?i)\b(error|failed|fatal|denied|cannot|not copied)\b`, "max_age": "26h", "every": "30m"})
	}
	policy := obj{}
	if f.Postgres != nil && f.Format == "golog" {
		policy["pg_error"] = "daily" // gorm already logs the same error from the app's side
	}
	cfg := obj{
		"project":   p.Name,
		"timezone":  p.Timezone,
		"daily_at":  p.DailyAt,
		"state_dir": "/var/lib/golytics/" + p.Instance, // = StateDirectory of the unit
		"email":     obj{"to": []string{}, "subject_prefix": "[" + p.Name + "]"},
		"sources":   sources,
		"probes":    probes,
		"repo":      obj{"markers": nonNil(f.Markers)},
		"ignore":    nonNilObj(ignore),
		"policy":    policy,
		"thresholds": obj{
			"slow_http_skip": `/stream|/live|/hls|/mjpeg|\.m3u8|\.ts\b|/events|/ws\b|/sse`,
			"context_skip":   `"(/api/v1/health|/api/health|/health|/healthz|/status)"`,
		},
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	if _, err := config.Parse(b); err != nil {
		return nil, fmt.Errorf("generated config is invalid (bug): %w", err)
	}
	return append(b, '\n'), nil
}

// Env is the instance's env file: SMTP and recipients (0640 root:golytics).
func (p *Plan) Env() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# Golytics (%s) — SMTP and recipients; not in the config so the config can live in a repository\n", p.Name)
	for _, k := range []string{"SMTP_HOST", "SMTP_PORT", "SMTP_USER", "SMTP_PASS", "SMTP_FROM"} {
		if v := p.SMTP[k]; v != "" {
			fmt.Fprintf(&b, "%s=%s\n", k, quoteEnv(v))
		}
	}
	fmt.Fprintf(&b, "GOLYTICS_TO=%s\n", strings.Join(p.To, ","))
	return []byte(b.String())
}

func quoteEnv(v string) string {
	if strings.ContainsAny(v, " #'\"$`\\") {
		return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
	}
	return v
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilObj(s []map[string]any) []map[string]any {
	if s == nil {
		return []map[string]any{}
	}
	return s
}

var reEmail = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// ParseEmails splits "a@b.c, d@e.f" and validates each address.
func ParseEmails(s string) ([]string, error) {
	var out []string
	for _, a := range strings.Split(s, ",") {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if !reEmail.MatchString(a) {
			return nil, fmt.Errorf("«%s» não é um e-mail válido", a)
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("escreva pelo menos um e-mail")
	}
	return out, nil
}

var reName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,40}$`)

// CleanName turns a unit name into an instance name.
func CleanName(s string) string {
	s = strings.ToLower(regexp.MustCompile(`[^A-Za-z0-9_-]+`).ReplaceAllString(s, "-"))
	return strings.Trim(s, "-")
}
