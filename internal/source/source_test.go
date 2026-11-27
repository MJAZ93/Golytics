package source

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MJAZ93/AlwaysDevOPS/internal/config"
)

func TestParseJournalJSON(t *testing.T) {
	line := `{"__REALTIME_TIMESTAMP":"1795817948513496","_PID":"2487167","SYSLOG_IDENTIFIER":"mavonela","__CURSOR":"s=abc;i=1","MESSAGE":"\u001b[31m[GIN] 2026/11/27 - 22:19:08 | 200 | 87.722µs\u001b[0m"}`
	e, ok := ParseJournalJSON([]byte(line))
	if !ok || e.PID != "2487167" || e.Cursor != "s=abc;i=1" || e.Text != "[GIN] 2026/11/27 - 22:19:08 | 200 | 87.722µs" {
		t.Fatalf("%+v", e)
	}
	bytesMsg := `{"__REALTIME_TIMESTAMP":"1","MESSAGE":[104,105]}`
	if e, ok := ParseJournalJSON([]byte(bytesMsg)); !ok || e.Text != "hi" {
		t.Errorf("byte-array message: %+v", e)
	}
}

func TestFileFollowSurvivesRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "error.log")
	os.WriteFile(path, []byte("2026/11/27 10:00:00 [error] 1#1: old line before start\n"), 0o644)
	f := &File{cfg: config.Source{Name: "nginx", Type: "file", Path: path, Format: "nginx_error"}}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	out := make(chan Entry, 10)
	go f.Follow(ctx, Position{}, out)
	time.Sleep(200 * time.Millisecond)

	app := func(s string) {
		h, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		h.WriteString(s)
		h.Close()
	}
	app("2026/11/27 10:00:01 [error] 1#1: first\n")
	if e := recv(t, out); e.Text != "2026/11/27 10:00:01 [error] 1#1: first" || e.PID != "1" {
		t.Fatalf("got %q", e.Text)
	}
	os.Rename(path, path+".1") // logrotate
	app("2026/11/27 10:00:02 [error] 1#1: after rotation\n")
	if e := recv(t, out); e.Text != "2026/11/27 10:00:02 [error] 1#1: after rotation" {
		t.Fatalf("got %q", e.Text)
	}
}

func recv(t *testing.T, ch chan Entry) Entry {
	t.Helper()
	select {
	case e := <-ch:
		return e
	case <-time.After(4 * time.Second):
		t.Fatal("timeout")
	}
	return Entry{}
}

func TestReplayReadsRotatedOldestFirst(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pg.log")
	os.WriteFile(path+".1", []byte("2026-11-26 10:00:00.000 UTC [1] LOG:  older\n"), 0o644)
	os.WriteFile(path, []byte("2026-11-27 10:00:00.000 UTC [1] LOG:  newer\n"), 0o644)
	f := &File{cfg: config.Source{Name: "pg", Type: "file", Path: path, Format: "postgres"}}
	out := make(chan Entry, 10)
	if err := f.Replay(context.Background(), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), out); err != nil {
		t.Fatal(err)
	}
	close(out)
	var got []string
	for e := range out {
		got = append(got, e.Text[len(e.Text)-5:])
	}
	if len(got) != 2 || got[0] != "older" || got[1] != "newer" {
		t.Errorf("%v", got)
	}
}
