package fingerprint

import "testing"

func TestTemplateGroupsVariants(t *testing.T) {
	a := Template(`[batch] Camera 12: photo: Get "https://x.example/api/foto?canal=3&equip=CK5804018": context deadline exceeded`)
	b := Template(`[batch] Camera 7: photo: Get "https://x.example/api/foto?canal=1&equip=CK5804018": context deadline exceeded`)
	if a != b {
		t.Errorf("same problem, different templates:\n%s\n%s", a, b)
	}
	c := Template("[early] camera 3f70f0e0-3e3b-4cc2-9355-831c6650fd9c: 12 photos brought forward today")
	d := Template("[early] camera 9a1bf0e0-3e3b-4cc2-9355-831c6650aaaa: 3 photos brought forward today")
	if c != d {
		t.Errorf("uuid/number variants differ:\n%s\n%s", c, d)
	}
	if Template("retention took 120ms") != Template("retention took 4.5s") {
		t.Error("durations should not split fingerprints")
	}
}

func TestRoute(t *testing.T) {
	cases := map[string]string{
		"/api/v1/cameras/3f70f0e0-3e3b-4cc2-9355-831c6650fd9c/live?x=1": "/api/v1/cameras/:id/live",
		"/api/v1/events/123":    "/api/v1/events/:id",
		"/api/v1/health":        "/api/v1/health",
		"/hls/cam/seg00042.ts":  "/hls/cam/:id",
		"/wp-admin/install.php": "/wp-admin/install.php",
	}
	for in, want := range cases {
		if got := Route(in); got != want {
			t.Errorf("Route(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRepoPath(t *testing.T) {
	m := []string{"backend/", "frontend/"}
	cases := map[string]string{
		"/Users/me/Documents/local/caimera/backend/dao/files_deciders.go:88":                       "backend/dao/files_deciders.go:88",
		"/private/tmp/claude-501/x/scratchpad/wt2/backend/automations/scheduler.go:40":             "backend/automations/scheduler.go:40",
		"/Users/me/caimera/.claude/worktrees/funny-matsumoto-eb1f2e/backend/cameras/cameras.go:12": "backend/cameras/cameras.go:12",
	}
	for in, want := range cases {
		if got, ok := RepoPath(in, m); !ok || got != want {
			t.Errorf("RepoPath(%q) = %q, want %q", in, got, want)
		}
	}
	if _, ok := RepoPath("/usr/local/go/src/runtime/panic.go:770", m); ok {
		t.Error("Go's own files are not repository files")
	}
}

func TestPaths(t *testing.T) {
	stack := "goroutine 1 [running]:\nmavonela/isup.(*Session).read(...)\n\t/Users/me/caimera/backend/isup/session.go:214 +0x1a4\n\t/usr/local/go/src/runtime/proc.go:283\n\t/Users/me/caimera/backend/main.go:50 +0x10"
	got := Paths(stack, []string{"backend/"})
	if len(got) != 2 || got[0] != "backend/isup/session.go:214" || got[1] != "backend/main.go:50" {
		t.Errorf("Paths = %v", got)
	}
}
