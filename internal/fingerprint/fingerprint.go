// Package fingerprint turns a log message into a template, so "camera 3f70…: timeout after 12 s"
// and "camera 9a1b…: timeout after 30 s" count as the same problem.
package fingerprint

import (
	"crypto/sha1"
	"encoding/hex"
	"regexp"
	"strings"
)

type rule struct {
	re   *regexp.Regexp
	with string
}

var rules = []rule{
	{regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`), "<id>"},
	{regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`), "<email>"},
	{regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}(:\d+)?\b`), "<ip>"},
	{regexp.MustCompile(`\b(?:[0-9a-fA-F]{1,4}:){4,7}[0-9a-fA-F]{1,4}\b|\b(?:[0-9a-fA-F]{1,4}:){1,6}:[0-9a-fA-F]{0,4}(?::[0-9a-fA-F]{1,4})*`), "<ip>"},
	{regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`), "<hex>"},
	{regexp.MustCompile(`\b[0-9a-fA-F]{12,}\b`), "<hex>"},
	{regexp.MustCompile(`"[^"]{40,}"`), `"<s>"`},
	{regexp.MustCompile(`'(?:[^']|'')*'`), "'<s>'"},
	{regexp.MustCompile(`\d+(\.\d+)?(ns|µs|us|ms|s|m|h)\b`), "<dur>"},
	{regexp.MustCompile(`\d+(\.\d+)?(KB|MB|GB|kB|B|%)\b`), "N$2"},
	{regexp.MustCompile(`[A-Za-z]*\d[\w.\-]*`), "N"}, // numbers and things with digits in them (CK5804018, v1.2.3)
	{regexp.MustCompile(`\s+`), " "},
}

// Template normalises one line.
func Template(s string) string {
	s = strings.TrimSpace(s)
	for _, r := range rules {
		s = r.re.ReplaceAllString(s, r.with)
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return strings.TrimSpace(s)
}

// ID is a short stable id for a key.
func ID(key string) string {
	h := sha1.Sum([]byte(key))
	return hex.EncodeToString(h[:])[:8]
}

// Route turns "/api/v1/cameras/3f70…/live?x=1" into "/api/v1/cameras/:id/live".
func Route(path string) string {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if p == "" {
			continue
		}
		if reIDSeg.MatchString(p) {
			parts[i] = ":id"
		}
	}
	return strings.Join(parts, "/")
}

var reIDSeg = regexp.MustCompile(`^([0-9a-fA-F-]{16,}|\d+|[A-Za-z0-9_-]{24,}|.*\d.*\.(jpg|jpeg|png|mp4|m3u8|ts|webp))$`)

// RepoPath cuts an absolute build path down to the repository path using markers
// ("backend/"): the last marker wins, so worktrees under other folders map to the same file.
func RepoPath(p string, markers []string) (string, bool) {
	best := -1
	for _, m := range markers {
		if i := strings.LastIndex(p, "/"+m); i >= 0 && i+1 > best {
			best = i + 1
		} else if strings.HasPrefix(p, m) && best < 0 {
			best = 0
		}
	}
	if best < 0 {
		return p, false
	}
	return p[best:], true
}

var reAbsPath = regexp.MustCompile(`(/[\w.\-@]+)+\.(go|py|js|ts|rb|java|kt|rs|php):\d+`)

// Paths finds file:line references and maps them to repository paths (in order, unique).
func Paths(text string, markers []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range reAbsPath.FindAllString(text, -1) {
		if p, ok := RepoPath(m, markers); ok && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// StripPaths rewrites every absolute build path in text to its repository path.
func StripPaths(text string, markers []string) string {
	return reAbsPath.ReplaceAllStringFunc(text, func(m string) string {
		p, _ := RepoPath(m, markers)
		return p
	})
}
