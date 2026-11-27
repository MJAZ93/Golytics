package parse

import (
	"strings"
	"testing"
	"time"

	"github.com/MJAZ93/AlwaysDevOPS/internal/config"
	"github.com/MJAZ93/AlwaysDevOPS/internal/source"
)

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte(`{"project":"Test","repo":{"markers":["backend/"],"tags":{"isup":"backend/isup/"}},
		"thresholds":{"slow_http_skip":"/stream|/live"}}`))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var t0 = time.Date(2026, 11, 27, 22, 0, 0, 0, time.UTC)

// lines feeds journald-like entries (one per printed line) through the joiner.
func lines(src, format, ident, pid string, ls ...string) []source.Entry {
	j := source.NewJoiner()
	var out []source.Entry
	for i, l := range ls {
		e := source.Entry{Time: t0.Add(time.Duration(i) * time.Millisecond), Source: src, Format: format, Ident: ident, PID: pid, Text: source.Clean(l)}
		out = append(out, j.Add(e)...)
	}
	return append(out, j.Flush(time.Time{})...)
}

func one(t *testing.T, es []source.Entry) Signal {
	t.Helper()
	if len(es) != 1 {
		var ts []string
		for _, e := range es {
			ts = append(ts, e.Text)
		}
		t.Fatalf("want 1 record, got %d:\n%s", len(es), strings.Join(ts, "\n---\n"))
	}
	s, _ := New(testConfig(t)).Parse(es[0])
	return s
}

func TestGoPanicIsOneRecord(t *testing.T) {
	s := one(t, lines("app", "golog", "mavonela", "7",
		"panic: runtime error: index out of range [3] with length 3",
		"",
		"goroutine 81 [running]:",
		"mavonela/isup.(*Session).read(0xc000123)",
		"\t/Users/me/caimera/backend/isup/session.go:214 +0x1a4",
		"mavonela/isup.Serve()",
		"\t/Users/me/caimera/backend/isup/server.go:90 +0x55",
		"created by mavonela/isup.Listen in goroutine 1",
		"\t/Users/me/caimera/backend/isup/server.go:40 +0x10",
	))
	if s.Kind != Panic {
		t.Fatalf("kind %s", s.Kind)
	}
	if len(s.Paths) == 0 || s.Paths[0] != "backend/isup/session.go:214" {
		t.Errorf("paths %v", s.Paths)
	}
	// same panic at another index, from another build folder → same fingerprint
	s2 := one(t, lines("app", "golog", "mavonela", "9",
		"panic: runtime error: index out of range [7] with length 7",
		"goroutine 12 [running]:",
		"mavonela/isup.(*Session).read(0xc000999)",
		"\t/private/tmp/wt/backend/isup/session.go:214 +0x1a4",
		"\t/private/tmp/wt/backend/isup/server.go:90 +0x55",
		"\t/private/tmp/wt/backend/isup/server.go:40 +0x10",
	))
	if s.Key != s2.Key {
		t.Errorf("same panic, different keys:\n%s\n%s", s.Key, s2.Key)
	}
}

func TestGinRecovery(t *testing.T) {
	s := one(t, lines("app", "golog", "mavonela", "7",
		"\x1b[31m2026/11/27 22:00:00 [Recovery] 2026/11/27 - 22:00:00 panic recovered:",
		"POST /api/v1/cameras HTTP/1.1",
		"Host: mavonela.com",
		"Authorization: *",
		"",
		"runtime error: invalid memory address or nil pointer dereference",
		"/usr/local/go/src/runtime/panic.go:262 (0x47a1b5)",
		"/Users/me/caimera/backend/controller/cameras.go:120 (0xb1c2d3)",
		"\x1b[0m",
	))
	if s.Kind != Panic || !strings.Contains(s.Title, "nil pointer") {
		t.Errorf("got %s %q", s.Kind, s.Title)
	}
	if len(s.Paths) == 0 || s.Paths[0] != "backend/controller/cameras.go:120" {
		t.Errorf("paths %v", s.Paths)
	}
}

func TestGorm(t *testing.T) {
	slow := one(t, lines("app", "golog", "mavonela", "7",
		"2026/11/27 22:00:01 /Users/me/caimera/backend/jobs/retention.go:88 SLOW SQL >= 200ms",
		"[812.204ms] [rows:0] DELETE FROM captures c WHERE c.source = 'batch' AND c.taken_at < '2026-11-27 21:00:00'",
		"                AND NOT EXISTS (SELECT 1 FROM evaluations e WHERE e.capture_id = c.id)",
	))
	if slow.Kind != SlowSQL || slow.Paths[0] != "backend/jobs/retention.go:88" {
		t.Errorf("slow sql: %s %v", slow.Kind, slow.Paths)
	}
	dup := one(t, lines("app", "golog", "mavonela", "7",
		`2026/11/27 22:00:02 /private/tmp/x/deploy-wt/backend/dao/files_deciders.go:41 ERROR: duplicate key value violates unique constraint "ux_file_decider" (SQLSTATE 23505)`,
		`[1.204ms] [rows:0] INSERT INTO "file_deciders" ("file_id") VALUES ('a')`,
	))
	dup2 := one(t, lines("app", "golog", "mavonela", "8",
		`2026/11/27 23:10:02 /Users/me/caimera/backend/dao/files_deciders.go:44 ERROR: duplicate key value violates unique constraint "ux_file_decider" (SQLSTATE 23505)`,
	))
	if dup.Kind != Error || dup.Key != dup2.Key {
		t.Errorf("gorm error: %s\n%s\n%s", dup.Kind, dup.Key, dup2.Key)
	}
}

func TestGin(t *testing.T) {
	p := New(testConfig(t))
	e := func(text string) Signal {
		s, _ := p.Parse(source.Entry{Time: t0, Source: "app", Format: "golog", Text: text})
		return s
	}
	if s := e(`[GIN] 2026/11/27 - 22:19:08 | 500 |  1.2s | 127.0.0.1 | POST     "/api/v1/cameras/3f70f0e0-3e3b-4cc2-9355-831c6650fd9c/test"`); s.Kind != HTTP5xx || s.Route != "/api/v1/cameras/:id/test" {
		t.Errorf("500: %s %s", s.Kind, s.Route)
	}
	if s := e(`[GIN] 2026/11/27 - 22:19:08 | 200 |   87.722µs | 2a06:98c0:3600::103 | GET      "/wp-admin/install.php?step=1"`); s.Kind != Info || s.Status != 200 {
		t.Errorf("200: %s", s.Kind)
	}
	if s := e(`[GIN] 2026/11/27 - 22:19:08 | 200 |  9.5s | 1.2.3.4 | GET      "/api/v1/reports/x"`); s.Kind != SlowHTTP {
		t.Errorf("slow: %s", s.Kind)
	}
	if s := e(`[GIN] 2026/11/27 - 22:19:08 | 200 | 1h2m0s | 1.2.3.4 | GET      "/api/v1/events/stream"`); s.Kind != Info {
		t.Errorf("stream should be skipped: %s", s.Kind)
	}
}

func TestGoLogLines(t *testing.T) {
	p := New(testConfig(t))
	e := func(text string) Signal {
		s, _ := p.Parse(source.Entry{Time: t0, Source: "app", Format: "golog", Text: text})
		return s
	}
	if s := e(`2026/11/27 22:00:00 [isup] session 7: read tcp: connection reset by peer`); s.Kind != Error || s.Tag != "isup" || s.Paths[0] != "backend/isup/" {
		t.Errorf("isup: %s %q %v", s.Kind, s.Tag, s.Paths)
	}
	if s := e(`2026/11/27 22:00:00 [camera] ZT1 · canal 3: ok → offline`); s.Kind != Info {
		t.Errorf("camera state is not an error: %s", s.Kind)
	}
	if s := e(`2026/11/27 22:00:00 r2-put: upload failed: 503`); s.Kind != Error || s.Tag != "r2-put" {
		t.Errorf("r2: %s %q", s.Kind, s.Tag)
	}
}

func TestSystemd(t *testing.T) {
	p := New(testConfig(t))
	e := func(text string) Signal {
		s, _ := p.Parse(source.Entry{Time: t0, Source: "app", Format: "golog", Ident: "systemd", Text: text})
		return s
	}
	if e("mavonela.service: Scheduled restart job, restart counter is at 3.").Kind != Restart {
		t.Error("restart")
	}
	if s := e("mavonela.service: Main process exited, code=exited, status=226/NAMESPACE"); s.Kind != Exit {
		t.Errorf("exit: %s", s.Kind)
	}
	if e("mavonela.service: Failed with result 'oom-kill'.").Kind != OOM {
		t.Error("oom")
	}
	if e("Started mavonela.service - Mavonela.").Kind != Start {
		t.Error("start")
	}
	if e("mavonela.service: Main process exited, code=exited, status=0/SUCCESS").Kind != Info {
		t.Error("clean exit is not a problem")
	}
}

func TestNginxError(t *testing.T) {
	p := New(testConfig(t))
	text := `2026/11/27 17:37:10 [error] 1573478#1573478: *129303 connect() failed (111: Connection refused) while connecting to upstream, client: 4.236.88.115, server: mavonela.com, request: "GET /api/v1/cameras/12 HTTP/2.0", upstream: "http://127.0.0.1:8105/api/v1/cameras/12", host: "mavonela.com"`
	s, _ := p.Parse(source.Entry{Time: t0, Source: "nginx", Format: "nginx_error", Text: text})
	if s.Kind != Upstream || !s.Burst || s.Route != "GET /api/v1/cameras/:id" {
		t.Errorf("got %s burst=%v route=%q", s.Kind, s.Burst, s.Route)
	}
	if strings.Contains(s.Title, "4.236") {
		t.Error("client IP should not be in the title")
	}
}

func TestPostgres(t *testing.T) {
	es := lines("pg", "postgres", "", "",
		"2026-11-27 22:00:28.318 UTC [879571] mavonela@caimera ERROR:  deadlock detected",
		"2026-11-27 22:00:28.318 UTC [879571] mavonela@caimera DETAIL:  Process 1 waits for ShareLock on transaction 2",
		"2026-11-27 22:00:28.318 UTC [879571] mavonela@caimera STATEMENT:  UPDATE cameras SET x = 1",
		"2026-11-27 22:00:29.000 UTC [879572] LOG:  checkpoint starting: time",
	)
	// the pid comes from the line itself for files; here all share PID "" — the joiner still
	// attaches DETAIL/STATEMENT to the ERROR before it
	if len(es) != 2 {
		t.Fatalf("want ERROR+LOG, got %d", len(es))
	}
	s, _ := New(testConfig(t)).Parse(es[0])
	if s.Kind != PgError || !strings.Contains(es[0].Text, "STATEMENT") {
		t.Errorf("pg: %s %q", s.Kind, es[0].Text)
	}
}
