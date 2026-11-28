// Package setup is the interactive installer that runs on the server: it finds the app's
// service, ports, health endpoint, nginx site, database log, backup cron and SMTP settings,
// asks for the few things it cannot guess, and installs one golytics@<name> instance.
package setup

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Service is a running systemd unit that may be the app.
type Service struct {
	Unit        string // "mavonela"
	Description string
	MainPID     int
	ExecStart   string
	EnvFiles    []string
	WorkDir     string
}

// Found is everything detection learned about one service.
type Found struct {
	Service    Service
	Format     string // golog | plain
	Ports      []int
	HealthURL  string
	VersionKey string // dotted JSON path
	Markers    []string
	Nginx      *NginxSite
	Postgres   *PgLog
	BackupLog  string
	SMTP       map[string]string // SMTP_* lines found in the app's env files
	SMTPFrom   string            // which file
	Env        map[string]string // the app's env (to read DB names; never written anywhere)
}

type NginxSite struct {
	File     string
	ErrorLog string
	Domains  []string
	TLSHost  string
	Ports    []int // the app's ports nginx proxies to
}

type PgLog struct {
	File     string
	User, DB string
}

// systemService matches units that are the system's, not an app.
var systemService = regexp.MustCompile(`^(systemd-|dbus|cron|ssh|sshd|rsyslog|snapd|nginx|apache2|httpd|caddy|postgresql|mysql|mariadb|redis|memcached|docker|containerd|getty|serial-getty|user@|polkit|udisks|unattended|multipathd|ModemManager|accounts-daemon|irqbalance|qemu-guest|fail2ban|chrony|ntp|golytics|packagekit|thermald|upower|wpa_supplicant|NetworkManager|cloud-|lxd|atd|php.*-fpm|certbot|exim|postfix|dovecot|named|bind9|ufw|apport|blk-|lvm2|setvtrgb|kmod|console|keyboard|plymouth|mdmonitor|open-vm|vgauth|rtkit|avahi|cups|colord|gdm|switcheroo|power-profiles|haveged|networkd-dispatcher|iscsid|fwupd|smartmontools|containerd|tailscaled|zerotier|wg-quick|netdata|prometheus|node_exporter|grafana|snap\.)`)

// Services lists running units that look like apps, the busiest journals first.
func Services() ([]Service, error) {
	out, err := exec.Command("systemctl", "list-units", "--type=service", "--state=running", "--no-legend", "--plain").Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl: %w", err)
	}
	var list []Service
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		unit := strings.TrimSuffix(f[0], ".service")
		if systemService.MatchString(unit) {
			continue
		}
		list = append(list, ShowService(unit))
	}
	return list, nil
}

// InDir keeps the services that run from dir (working directory or binary inside it).
func InDir(list []Service, dir string) []Service {
	dir = strings.TrimRight(dir, "/")
	if dir == "" || dir == "/" || dir == "/root" || dir == "/home" || strings.Count(dir, "/") < 2 && strings.HasPrefix(dir, "/home") {
		return nil
	}
	under := func(p string) bool { return p != "" && (p == dir || strings.HasPrefix(p, dir+"/")) }
	var out []Service
	for _, s := range list {
		if under(s.WorkDir) || under(s.ExecStart) {
			out = append(out, s)
		}
	}
	return out
}

// ShowService reads a unit's properties.
func ShowService(unit string) Service {
	s := Service{Unit: unit}
	out, _ := exec.Command("systemctl", "show", unit+".service", "-p", "Description,MainPID,ExecStart,EnvironmentFiles,WorkingDirectory").Output()
	for _, l := range strings.Split(string(out), "\n") {
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch k {
		case "Description":
			s.Description = v
		case "MainPID":
			s.MainPID, _ = strconv.Atoi(v)
		case "ExecStart":
			if m := regexp.MustCompile(`path=(\S+)`).FindStringSubmatch(v); m != nil {
				s.ExecStart = m[1]
			}
		case "EnvironmentFiles":
			for _, f := range strings.Fields(v) {
				if strings.HasPrefix(f, "/") {
					s.EnvFiles = append(s.EnvFiles, f)
				}
			}
		case "WorkingDirectory":
			s.WorkDir = v
		}
	}
	return s
}

// Detect looks at one service. It only reads: journal, ss, nginx and cron files, the app's
// env files (for the database name and SMTP), and a few GETs on localhost.
func Detect(s Service) Found {
	f := Found{Service: s, Format: "plain", Env: map[string]string{}}
	for _, ef := range s.EnvFiles {
		for k, v := range ReadEnvFile(ef) {
			f.Env[k] = v
			if strings.HasPrefix(k, "SMTP_") && f.SMTPFrom == "" || f.SMTPFrom == ef && strings.HasPrefix(k, "SMTP_") {
				if f.SMTP == nil {
					f.SMTP = map[string]string{}
				}
				f.SMTP[k] = v
				f.SMTPFrom = ef
			}
		}
	}
	journal, _ := exec.Command("journalctl", "-u", s.Unit, "-n", "3000", "--no-pager", "-o", "cat").Output()
	f.Format = GuessFormat(string(journal))
	f.Markers = GuessMarkers(string(journal))

	ss, _ := exec.Command("ss", "-ltnpH").Output()
	f.Ports = PortsOf(string(ss), cgroupPIDs(s.Unit, s.MainPID))
	for _, p := range f.Ports {
		if u, key := FindHealth(p); u != "" {
			f.HealthURL, f.VersionKey = u, key
			break
		}
	}
	f.Nginx = FindNginx("/etc/nginx", f.Ports)
	f.Postgres = FindPostgres("/var/log/postgresql", f.Env)
	f.BackupLog = FindCronLog("/etc/cron.d", s)
	return f
}

func cgroupPIDs(unit string, main int) map[int]bool {
	pids := map[int]bool{}
	if main > 0 {
		pids[main] = true
	}
	b, err := os.ReadFile("/sys/fs/cgroup/system.slice/" + unit + ".service/cgroup.procs")
	if err == nil {
		for _, l := range strings.Fields(string(b)) {
			if n, err := strconv.Atoi(l); err == nil {
				pids[n] = true
			}
		}
	}
	return pids
}

var reSSPid = regexp.MustCompile(`pid=(\d+)`)

// PortsOf reads `ss -ltnpH` and returns the TCP ports the given processes listen on.
func PortsOf(ss string, pids map[int]bool) []int {
	seen := map[int]bool{}
	var out []int
	for _, l := range strings.Split(ss, "\n") {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		mine := false
		for _, m := range reSSPid.FindAllStringSubmatch(l, -1) {
			if n, _ := strconv.Atoi(m[1]); pids[n] {
				mine = true
			}
		}
		if !mine {
			continue
		}
		addr := f[3]
		i := strings.LastIndex(addr, ":")
		p, err := strconv.Atoi(addr[i+1:])
		if err != nil || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

var healthPaths = []string{"/api/v1/health", "/api/health", "/health", "/healthz", "/status", "/api/status"}

// FindHealth tries the usual health paths on a local port.
func FindHealth(port int) (string, string) {
	c := &http.Client{Timeout: 3 * time.Second}
	for _, p := range healthPaths {
		u := fmt.Sprintf("http://127.0.0.1:%d%s", port, p)
		res, err := c.Get(u)
		if err != nil {
			return "", "" // the port does not speak HTTP
		}
		body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		res.Body.Close()
		if res.StatusCode == 200 {
			return u, VersionKey(body)
		}
	}
	return "", ""
}

// VersionKey finds a "version" string in a JSON body and returns its dotted path.
func VersionKey(body []byte) string {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return ""
	}
	var walk func(v any, path string, depth int) string
	walk = func(v any, path string, depth int) string {
		m, ok := v.(map[string]any)
		if !ok || depth > 3 {
			return ""
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if s, ok := m[k].(string); ok && s != "" && (strings.EqualFold(k, "version") || strings.EqualFold(k, "build") || strings.EqualFold(k, "commit")) {
				return strings.TrimPrefix(path+"."+k, ".")
			}
		}
		for _, k := range keys {
			if r := walk(m[k], path+"."+k, depth+1); r != "" {
				return r
			}
		}
		return ""
	}
	return walk(v, "", 0)
}

var reGoLine = regexp.MustCompile(`(?m)^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}|\[GIN\]|\[GIN-debug\]|panic: )`)

// GuessFormat: Go's log package (and gin/gorm) or anything else.
func GuessFormat(journal string) string {
	lines := strings.Count(journal, "\n") + 1
	if journal == "" {
		return "golog" // nothing yet: golog also handles systemd lines and plain errors
	}
	if n := len(reGoLine.FindAllStringIndex(journal, -1)); n*3 >= lines {
		return "golog"
	}
	return "plain"
}

var reSrcPath = regexp.MustCompile(`(/[\w.\-@]+)+\.(go|py|js|ts|rb|java|kt|rs|php):\d+`)

// GuessMarkers finds the repository folder in the build paths the app logs
// ("/Users/me/caimera/backend/x.go" and "/tmp/wt/backend/y.go" → "backend/"): walking up from
// the files, the first folder (present in ≥80% of the paths) with several packages under it;
// when the logs only show one package, its parent.
func GuessMarkers(journal string) []string {
	paths := reSrcPath.FindAllString(journal, -1)
	if len(paths) == 0 {
		return nil
	}
	count := map[string]int{}
	dist := map[string]int{}
	children := map[string]map[string]bool{}
	for _, p := range paths {
		dirs := strings.Split(strings.Trim(filepath.Dir(p), "/"), "/")
		seen := map[string]bool{}
		for i := len(dirs) - 1; i >= 0; i-- {
			d := dirs[i]
			if d == "" || seen[d] {
				continue
			}
			seen[d] = true
			count[d]++
			dist[d] += len(dirs) - i
			if children[d] == nil {
				children[d] = map[string]bool{}
			}
			if i+1 < len(dirs) {
				children[d][dirs[i+1]] = true
			}
		}
	}
	type cand struct {
		d    string
		mean float64
	}
	var cs []cand
	for d, n := range count {
		if n*10 >= len(paths)*8 {
			cs = append(cs, cand{d, float64(dist[d]) / float64(n)})
		}
	}
	if len(cs) == 0 {
		return nil
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].mean != cs[j].mean {
			return cs[i].mean < cs[j].mean
		}
		return cs[i].d < cs[j].d
	})
	for _, c := range cs {
		if len(children[c.d]) >= 2 {
			return []string{c.d + "/"}
		}
	}
	if len(cs) >= 2 {
		return []string{cs[1].d + "/"} // one package only: its parent
	}
	return []string{cs[0].d + "/"}
}

var (
	reProxy      = regexp.MustCompile(`proxy_pass\s+https?://(?:127\.0\.0\.1|localhost|\[::1\]):(\d+)`)
	reServerName = regexp.MustCompile(`server_name\s+([^;]+);`)
	reErrorLog   = regexp.MustCompile(`error_log\s+([^\s;]+)`)
	reListen443  = regexp.MustCompile(`listen\s+[^;]*443`)
)

// FindNginx merges every nginx site that proxies to one of the ports.
func FindNginx(root string, ports []int) *NginxSite {
	if len(ports) == 0 {
		return nil
	}
	var files []string
	for _, d := range []string{"sites-enabled", "conf.d"} {
		fs, _ := filepath.Glob(filepath.Join(root, d, "*"))
		files = append(files, fs...)
	}
	want := map[string]bool{}
	for _, p := range ports {
		want[strconv.Itoa(p)] = true
	}
	var all *NginxSite
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		site := ParseNginx(string(b), want)
		if site == nil {
			continue
		}
		if all == nil {
			all = &NginxSite{File: file}
		} else {
			all.File += ", " + filepath.Base(file)
		}
		all.Domains = appendNew(all.Domains, site.Domains...)
		all.Ports = appendNewInt(all.Ports, site.Ports...)
		if all.ErrorLog == "" {
			all.ErrorLog = site.ErrorLog
		}
		if site.TLSHost != "" && (all.TLSHost == "" || !realDomain(all.TLSHost) && realDomain(site.TLSHost)) {
			all.TLSHost = site.TLSHost
		}
	}
	if all != nil && all.ErrorLog == "" {
		all.ErrorLog = "/var/log/nginx/error.log"
	}
	return all
}

func realDomain(d string) bool {
	return !strings.HasPrefix(d, "www.") && !strings.Contains(d, "sslip.io") && !strings.Contains(d, "nip.io")
}

func appendNew(xs []string, ys ...string) []string {
	for _, y := range ys {
		found := false
		for _, x := range xs {
			found = found || x == y
		}
		if !found {
			xs = append(xs, y)
		}
	}
	return xs
}

func appendNewInt(xs []int, ys ...int) []int {
	for _, y := range ys {
		found := false
		for _, x := range xs {
			found = found || x == y
		}
		if !found {
			xs = append(xs, y)
		}
	}
	return xs
}

// ParseNginx reads one nginx config file and returns the site if it proxies to a wanted port.
func ParseNginx(conf string, ports map[string]bool) *NginxSite {
	site := &NginxSite{}
	for _, m := range reProxy.FindAllStringSubmatch(conf, -1) {
		if ports[m[1]] {
			n, _ := strconv.Atoi(m[1])
			site.Ports = appendNewInt(site.Ports, n)
		}
	}
	if len(site.Ports) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, m := range reServerName.FindAllStringSubmatch(conf, -1) {
		for _, d := range strings.Fields(m[1]) {
			if d == "_" || strings.ContainsAny(d, "*~") || seen[d] {
				continue
			}
			seen[d] = true
			site.Domains = append(site.Domains, d)
		}
	}
	if m := reErrorLog.FindStringSubmatch(conf); m != nil && m[1] != "off" {
		site.ErrorLog = m[1]
	}
	if reListen443.MatchString(conf) && len(site.Domains) > 0 {
		site.TLSHost = site.Domains[0]
		for _, d := range site.Domains { // prefer a real domain over www./sslip.io
			if realDomain(d) {
				site.TLSHost = d
				break
			}
		}
	}
	return site
}

// FindPostgres finds the cluster log and the app's user@db from its env.
func FindPostgres(dir string, env map[string]string) *PgLog {
	logs, _ := filepath.Glob(filepath.Join(dir, "postgresql-*.log"))
	if len(logs) == 0 {
		return nil
	}
	sort.Strings(logs)
	user, db := DBFromEnv(env)
	if db == "" {
		return nil
	}
	return &PgLog{File: logs[len(logs)-1], User: user, DB: db}
}

// DBFromEnv reads DATABASE_URL or DB_* / PG* variables.
func DBFromEnv(env map[string]string) (user, db string) {
	for _, k := range []string{"DATABASE_URL", "POSTGRES_URL", "DB_URL", "PG_URL"} {
		if v := env[k]; strings.HasPrefix(v, "postgres") {
			if u, err := url.Parse(v); err == nil {
				user, db = u.User.Username(), strings.TrimPrefix(u.Path, "/")
			}
		}
	}
	for _, k := range []string{"DB_NAME", "PGDATABASE", "POSTGRES_DB", "DATABASE_NAME"} {
		if v := env[k]; v != "" {
			db = v
		}
	}
	for _, k := range []string{"DB_USER", "PGUSER", "POSTGRES_USER"} {
		if v := env[k]; v != "" && user == "" {
			user = v
		}
	}
	return user, db
}

var reCronLog = regexp.MustCompile(`>>\s*(/var/log/\S+\.log)`)

// FindCronLog finds a cron job of the app (by its folder or name) that appends to a log.
func FindCronLog(dir string, s Service) string {
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	keys := []string{s.Unit}
	if s.WorkDir != "" && s.WorkDir != "/" {
		keys = append(keys, s.WorkDir)
	}
	if s.ExecStart != "" {
		keys = append(keys, filepath.Dir(s.ExecStart))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "#") {
				continue
			}
			m := reCronLog.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			for _, k := range keys {
				if k != "" && k != "/" && strings.Contains(l, k) {
					return m[1]
				}
			}
		}
	}
	return ""
}

// ReadEnvFile parses KEY=VALUE lines (optional quotes, comments, "export ").
func ReadEnvFile(path string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		l = strings.TrimPrefix(l, "export ")
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '\'' && v[len(v)-1] == '\'' || v[0] == '"' && v[len(v)-1] == '"') {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return out
}
