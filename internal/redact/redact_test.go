package redact

import (
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	cases := []struct{ in, want, gone string }{
		{"failed to mail ana.silva@example.co.mz: 550", "<email>", "ana.silva"},
		{"Authorization: Bearer abc.def-123", "<segredo>", "abc.def"},
		{"Cookie: session=xyz; other=1", "Cookie: <segredo>", "xyz"},
		{"GET /api/v1/live?token=s3cr3t&x=1", "token=<segredo>", "s3cr3t"},
		{`{"password":"hunter2","user":"a"}`, `"password":"<segredo>"`, "hunter2"},
		{"jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig_part rejected", "<jwt>", "eyJhbGci"},
		{"client 41.220.12.34 refused", "41.220.x.x", "12.34"},
		{"from 2a06:98c0:3600::103 ok", "<ipv6>", "3600::103"},
		{"call +258 84 123 4567 failed", "<tel>", "123 4567"},
		{`INSERT INTO "events" ("title") VALUES ('Fogo na cozinha da Ana')`, "VALUES (<cortado>)", "Ana"},
		{`SELECT * FROM users WHERE name = 'Ana Silva'`, "'…'", "Ana Silva"},
		{"postgres://mav:pa55@127.0.0.1/db", "<user>:<segredo>@", "pa55"},
	}
	for _, c := range cases {
		got := Line(c.in)
		if !strings.Contains(got, c.want) || strings.Contains(got, c.gone) {
			t.Errorf("Line(%q) = %q, want it to contain %q and not %q", c.in, got, c.want, c.gone)
		}
	}
}

func TestRedactKeepsUsefulText(t *testing.T) {
	for _, s := range []string{
		"2026/11/27 22:19:08 [camera] ZT1 · canal 3: ok → offline",
		"panic: runtime error: index out of range [3] with length 3",
		"backend/isup/session.go:214 +0x1a4",
		"error 'x' in config", // a quote outside SQL survives
	} {
		if got := Line(s); got != s {
			t.Errorf("Line(%q) changed to %q", s, got)
		}
	}
}

func TestLongLineCut(t *testing.T) {
	got := Line(strings.Repeat("é", 400))
	if len(got) > MaxLine+len("…") || !strings.HasSuffix(got, "…") {
		t.Errorf("long line not cut properly: %d bytes", len(got))
	}
}
