// Package redact removes personal data and secrets from log text before it is stored in the
// state file or sent by e-mail (and from there pasted into an AI session).
package redact

import (
	"regexp"
	"strings"
)

const MaxLine = 500

type rule struct {
	re   *regexp.Regexp
	with string
}

var rules = []rule{
	// whole header lines that carry credentials (gin's [Recovery] dumps request headers)
	{regexp.MustCompile(`(?im)^(\s*(?:authorization|cookie|set-cookie|x-api-key|proxy-authorization)\s*:).*$`), "$1 <segredo>"},
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9\-._~+/]+=*`), "Bearer <segredo>"},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]*`), "<jwt>"},
	{regexp.MustCompile(`(?i)([?&;\s"](?:access_token|token|key|api_key|apikey|secret|password|passwd|pwd)=)[^&\s"';]+`), "$1<segredo>"},
	// these names are common words in logs ("code=exited"): only as URL parameters
	{regexp.MustCompile(`(?i)([?&](?:code|state|sig|signature|auth|session|sid|pass)=)[^&\s"';]+`), "$1<segredo>"},
	{regexp.MustCompile(`(?i)("(?:access_token|token|api_key|secret|password|pass|refresh_token|id_token)"\s*:\s*)"[^"]*"`), `$1"<segredo>"`},
	{regexp.MustCompile(`(?i)\b(sk|pk|rk)[-_](live|test|ant|proj)?[-_]?[A-Za-z0-9]{16,}`), "<chave>"},
	{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), "<chave>"},
	{regexp.MustCompile(`(?i)://[^/\s:@]+:[^/\s@]+@`), "://<user>:<segredo>@"},
	// people
	{regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`), "<email>"},
	{regexp.MustCompile(`\+\d[\d ]{7,14}\d\b`), "<tel>"},
	{regexp.MustCompile(`\b(\d{1,3})\.(\d{1,3})\.\d{1,3}\.\d{1,3}\b`), "$1.$2.x.x"},
	{regexp.MustCompile(`\b(?:[0-9a-fA-F]{1,4}:){4,7}[0-9a-fA-F]{1,4}\b|\b(?:[0-9a-fA-F]{1,4}:){1,6}:[0-9a-fA-F]{0,4}(?::[0-9a-fA-F]{1,4})*`), "<ipv6>"}, // never a clock: 5+ groups or "::"
}

// SQL values (INSERT … VALUES (…), string literals) carry customer text.
var sqlRules = []rule{
	{regexp.MustCompile(`(?is)\bVALUES\s*\(.*\)`), "VALUES (<cortado>)"},
	{regexp.MustCompile(`'(?:[^']|'')*'`), "'…'"},
}

// The SQL rules only run on lines that look like SQL, so a quoted Go error ('x') survives.
var looksSQL = regexp.MustCompile(`(?i)\b(SELECT|INSERT|UPDATE|DELETE)\b.*\b(FROM|INTO|SET|WHERE)\b`)

// Text redacts a (possibly multi-line) record and cuts long lines.
func Text(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = Line(l)
	}
	return strings.Join(lines, "\n")
}

func Line(l string) string {
	if looksSQL.MatchString(l) {
		for _, r := range sqlRules {
			l = r.re.ReplaceAllString(l, r.with)
		}
	}
	for _, r := range rules {
		l = r.re.ReplaceAllString(l, r.with)
	}
	if len(l) > MaxLine {
		cut := MaxLine
		for cut > 0 && !utf8Start(l[cut]) {
			cut--
		}
		l = l[:cut] + "…"
	}
	return l
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
