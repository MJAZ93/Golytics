package config

import (
	"strings"
	"testing"
	"time"
)

func TestExampleConfigsLoad(t *testing.T) {
	c, err := Load("../../examples/mavonela.json")
	if err != nil {
		t.Fatal(err)
	}
	if c.DailyMin != 7*60+30 || c.Location.String() != "Africa/Maputo" || len(c.Sources) != 3 {
		t.Errorf("unexpected: %+v", c)
	}
	if c.PolicyFor("panic") != "p1" || c.PolicyFor("pg_error") != "daily" || c.PolicyFor("unknown") != "p2" {
		t.Error("policies")
	}
	if !c.Sources[1].OnlyRe.MatchString("2026-11-27 22:00:28.318 UTC [1] caimera@caimera ERROR:  x") ||
		c.Sources[1].OnlyRe.MatchString("2026-11-27 22:00:28.318 UTC [1] emtpm@emtpm ERROR:  x") {
		t.Error("postgres only filter")
	}
}

func TestConfigErrors(t *testing.T) {
	for _, bad := range []string{
		`{}`,
		`{"project":"x","sources":[{"name":"a","type":"journald","format":"golog"}]}`,
		`{"project":"x","ignore":[{"match":"a"}]}`,
		`{"project":"x","policy":{"panic":"later"}}`,
		`{"project":"x","typo":1}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestParseDuration(t *testing.T) {
	cases := map[string]time.Duration{"7d": 7 * 24 * time.Hour, "1d12h": 36 * time.Hour, "30s": 30 * time.Second}
	for in, want := range cases {
		if got, err := ParseDuration(in); err != nil || got != want {
			t.Errorf("%s → %v %v", in, got, err)
		}
	}
	if _, err := ParseDuration("x" + strings.Repeat("d", 2)); err == nil {
		t.Error("bad duration accepted")
	}
}
