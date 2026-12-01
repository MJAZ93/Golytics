package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MJAZ93/Golytics/internal/config"
)

func TestPortsOf(t *testing.T) {
	ss := `LISTEN 0 4096 127.0.0.1:8105 0.0.0.0:* users:(("mavonela",pid=2487167,fd=9))
LISTEN 0 4096 *:7760 *:* users:(("mavonela",pid=2487167,fd=12))
LISTEN 0 511 0.0.0.0:443 0.0.0.0:* users:(("nginx",pid=900,fd=6),("nginx",pid=901,fd=6))
LISTEN 0 4096 [::1]:6060 [::]:* users:(("mavonela",pid=2487167,fd=7))`
	got := PortsOf(ss, map[int]bool{2487167: true})
	if len(got) != 3 || got[0] != 6060 || got[1] != 7760 || got[2] != 8105 {
		t.Errorf("%v", got)
	}
}

func TestParseNginx(t *testing.T) {
	conf := `server {
    listen 443 ssl;
    server_name www.mavonela.com mavonela.com caimera.187-124-221-67.sslip.io;
    error_log /var/log/nginx/mavonela.error.log;
    location / { proxy_pass http://127.0.0.1:8105; }
}`
	s := ParseNginx(conf, map[string]bool{"8105": true})
	if s == nil || s.TLSHost != "mavonela.com" || len(s.Domains) != 3 || s.ErrorLog != "/var/log/nginx/mavonela.error.log" {
		t.Fatalf("%+v", s)
	}
	if ParseNginx(conf, map[string]bool{"9000": true}) != nil {
		t.Error("other port matched")
	}
}

func TestFindNginxMergesSites(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "sites-enabled"), 0o755)
	os.WriteFile(filepath.Join(root, "sites-enabled", "a"), []byte("server { listen 443 ssl; server_name x.187-1-2-3.sslip.io; location / { proxy_pass http://127.0.0.1:8105; } }"), 0o644)
	os.WriteFile(filepath.Join(root, "sites-enabled", "b"), []byte("server { listen 443 ssl; server_name mavonela.com www.mavonela.com; location / { proxy_pass http://127.0.0.1:8105; } }"), 0o644)
	os.WriteFile(filepath.Join(root, "sites-enabled", "c"), []byte("server { server_name other.com; location / { proxy_pass http://127.0.0.1:9000; } }"), 0o644)
	s := FindNginx(root, []int{6060, 7761, 8105})
	if s == nil || s.TLSHost != "mavonela.com" || len(s.Domains) != 3 || len(s.Ports) != 1 || s.Ports[0] != 8105 {
		t.Fatalf("%+v", s)
	}
}

func TestDBFromEnv(t *testing.T) {
	u, d := DBFromEnv(map[string]string{"DATABASE_URL": "postgres://caimera:secret@127.0.0.1:5432/caimera?sslmode=disable"})
	if u != "caimera" || d != "caimera" {
		t.Errorf("%s %s", u, d)
	}
	u, d = DBFromEnv(map[string]string{"DB_USER": "edm", "DB_NAME": "edm_prod"})
	if u != "edm" || d != "edm_prod" {
		t.Errorf("%s %s", u, d)
	}
}

func TestGuessMarkers(t *testing.T) {
	j := `2026/11/27 /Users/afonso.junior/Documents/local/caimera/backend/dao/files.go:42 ERROR: x
/Users/afonso.junior/Documents/local/caimera/backend/jobs/retention.go:88 SLOW SQL
/private/tmp/claude-501/x/scratchpad/wt2/backend/automations/scheduler.go:96 SLOW SQL
/Users/me/caimera/.claude/worktrees/a/backend/cameras/cameras.go:12 SLOW SQL`
	if m := GuessMarkers(j); len(m) != 1 || m[0] != "backend/" {
		t.Errorf("%v", m)
	}
	one := "/Users/a.b/x/caimera/backend/jobs/retention.go:88 SLOW SQL\n/tmp/wt/backend/jobs/retention.go:66 SLOW SQL\n"
	if m := GuessMarkers(one); len(m) != 1 || m[0] != "backend/" {
		t.Errorf("one package: %v", m)
	}
	if m := GuessMarkers("no paths here"); m != nil {
		t.Errorf("%v", m)
	}
}

func TestVersionKey(t *testing.T) {
	if k := VersionKey([]byte(`{"data":{"db":"ok","version":"f1d07af"},"error_code":0}`)); k != "data.version" {
		t.Errorf("%q", k)
	}
	if k := VersionKey([]byte(`{"status":"ok"}`)); k != "" {
		t.Errorf("%q", k)
	}
}

func TestGuessFormat(t *testing.T) {
	if GuessFormat("2026/11/27 22:00:00 [isup] ok\n[GIN] 2026/11/27 - 22:00:00 | 200 |") != "golog" {
		t.Error("go")
	}
	if GuessFormat("INFO:     127.0.0.1 - GET / 200\nINFO: started\nhello") != "plain" {
		t.Error("python")
	}
}

func TestReadEnvFileAndCron(t *testing.T) {
	dir := t.TempDir()
	env := filepath.Join(dir, "app.env")
	os.WriteFile(env, []byte("# c\nSMTP_HOST='smtp.x.com'\nexport SMTP_PORT=\"587\"\nEMPTY=\n"), 0o600)
	m := ReadEnvFile(env)
	if m["SMTP_HOST"] != "smtp.x.com" || m["SMTP_PORT"] != "587" {
		t.Errorf("%v", m)
	}
	os.WriteFile(filepath.Join(dir, "mavonela-backup"), []byte("30 1 * * * root /opt/mavonela/backup.sh >> /var/log/mavonela-backup.log 2>&1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "other"), []byte("0 * * * * root /opt/x/run.sh >> /var/log/x.log\n"), 0o644)
	if got := FindCronLog(dir, Service{Unit: "mavonela", WorkDir: "/opt/mavonela"}); got != "/var/log/mavonela-backup.log" {
		t.Errorf("%q", got)
	}
}

func TestPlanConfigIsValid(t *testing.T) {
	p := &Plan{Name: "EDM", Instance: "edm", Timezone: "Africa/Maputo", DailyAt: "07:30", To: []string{"a@b.co"},
		SMTP: map[string]string{"SMTP_HOST": "smtp.x.com", "SMTP_PASS": "p a$s"},
		Found: Found{Service: Service{Unit: "edm-api"}, Format: "golog", Ports: []int{8080}, HealthURL: "http://127.0.0.1:8080/health", VersionKey: "version",
			Markers: []string{"backend/"}, Nginx: &NginxSite{ErrorLog: "/var/log/nginx/error.log", Domains: []string{"edm.co.mz"}, TLSHost: "edm.co.mz", Ports: []int{8080}},
			Postgres: &PgLog{File: "/var/log/postgresql/postgresql-16-main.log", User: "edm", DB: "edm"}, BackupLog: "/var/log/edm-backup.log"}}
	b, err := p.Config()
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sources) != 3 || len(c.Probes) != 4 || c.StateDir != "/var/lib/golytics/edm" {
		t.Errorf("sources %d probes %d state %s", len(c.Sources), len(c.Probes), c.StateDir)
	}
	if !c.Sources[1].OnlyRe.MatchString(`connect() failed while connecting to upstream, client: 1.2.3.4, server: edm.co.mz, request: "GET /"`) ||
		c.Sources[1].OnlyRe.MatchString(`server: other.com, upstream: "http://127.0.0.1:9000/"`) {
		t.Error("nginx filter")
	}
	env := string(p.Env())
	if !strings.Contains(env, "SMTP_PASS='p a$s'") || !strings.Contains(env, "GOLYTICS_TO=a@b.co") {
		t.Errorf("env:\n%s", env)
	}
	p.On = map[string]bool{"journal": true}
	b, _ = p.Config()
	c, _ = config.Parse(b)
	if len(c.Sources) != 1 || len(c.Probes) != 0 {
		t.Errorf("unchecked items still in config: %d %d", len(c.Sources), len(c.Probes))
	}
}

// Transient failures must not reach the mails: a Postgres restart seen from the app's side
// (gorm logs 57P01/57P03 from every query in flight), network timeouts and nginx refusals while
// the service restarts. Real errors still go through. Lines are from Mavonela on 01/12/2026.
func TestPlanIgnoresTransientFailures(t *testing.T) {
	p := &Plan{Name: "M", Instance: "m", Timezone: "UTC", DailyAt: "07:30",
		Found: Found{Service: Service{Unit: "m"}, Format: "golog", Markers: []string{"backend/"},
			Nginx:    &NginxSite{ErrorLog: "/var/log/nginx/error.log", Ports: []int{8080}},
			Postgres: &PgLog{File: "/var/log/postgresql/x.log", DB: "m"}}}
	b, err := p.Config()
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	ignored := func(src, text string) bool {
		for _, g := range c.Ignore {
			if (g.Source == "" || g.Source == src) && g.Re != nil && g.Re.MatchString(text) {
				return true
			}
		}
		return false
	}
	for _, x := range []struct {
		src, text string
		want      bool
	}{
		{"app", "backend/cameras/cameras.go:88 failed to connect to `user=m database=m`: 127.0.0.1:5432 (127.0.0.1): server error: FATAL: the database system is starting up (SQLSTATE 57P03)", true},
		{"app", "backend/cameras/control.go:52 FATAL: terminating connection due to administrator command (SQLSTATE 57P01)", true},
		{"postgres", "2026-12-01 06:32:28.1 UTC [12] FATAL:  terminating connection due to administrator command", true},
		{"app", `[batch] Camera 4: photo: Get "https://conector.x/api/foto?canal=4": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`, true},
		{"app", "dial tcp 10.0.0.9:554: i/o timeout", true},
		{"nginx", `connect() failed (111: Connection refused) while connecting to upstream, client: 1.2.3.4, request: "GET /"`, true},
		{"app", "backend/automations/batch.go:84 ERROR: duplicate key value violates unique constraint (SQLSTATE 23505)", false},
		{"app", "backend/isup/s.go:12 upload failed: bucket not found", false},
		{"nginx", "upstream timed out (110: Connection timed out) while reading response header from upstream", false},
	} {
		if got := ignored(x.src, x.text); got != x.want {
			t.Errorf("%s %q: ignored=%v want %v", x.src, x.text, got, x.want)
		}
	}
}

func TestParseEmails(t *testing.T) {
	if got, err := ParseEmails(" a@b.co , c@d.org"); err != nil || len(got) != 2 {
		t.Errorf("%v %v", got, err)
	}
	for _, bad := range []string{"", "O_TEU_EMAIL", "a@b", "a@b.co, nope"} {
		if _, err := ParseEmails(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestInDir(t *testing.T) {
	list := []Service{{Unit: "edm", WorkDir: "/opt/edm"}, {Unit: "api", ExecStart: "/opt/edm-api/bin/api"}, {Unit: "x", WorkDir: "/srv/x"}}
	if got := InDir(list, "/opt/edm/"); len(got) != 1 || got[0].Unit != "edm" {
		t.Fatalf("got %v", got)
	}
	if got := InDir(list, "/opt/edm-api"); len(got) != 1 || got[0].Unit != "api" {
		t.Fatalf("got %v", got)
	}
	if InDir(list, "/") != nil || InDir(list, "") != nil {
		t.Fatal("/ and empty must match nothing")
	}
}
