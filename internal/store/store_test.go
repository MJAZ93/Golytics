package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MJAZ93/AlwaysDevOPS/internal/triage"
)

func sample() *triage.State {
	st := triage.NewState()
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	st.Version = "v2"
	st.FPs["ab12cd34"] = &triage.FP{ID: "ab12cd34", Kind: "error", Source: "app", Title: "upload failed", FirstSeen: at, LastSeen: at.Add(time.Hour),
		Total: 7, Hours: map[int64]int{at.Unix() / 3600: 3, at.Unix()/3600 + 1: 4}, Status: triage.StatusPending, FixedVersion: "v2",
		FixedAt: at.Add(2 * time.Hour), Samples: []triage.Sample{{At: at, Text: "x"}}, Paths: []string{"backend/a.go:1"}}
	st.Events = []triage.Event{{Problem: "ab12cd34", At: at, Kind: "new", Detail: "upload failed"}}
	st.Deploys = []triage.Deploy{{Version: "v2", At: at.Add(2 * time.Hour)}}
	return st
}

func TestRoundTripAndTimeline(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := sample()
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	if len(st.Events) != 0 {
		t.Error("events not drained")
	}
	got, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := got.FPs["ab12cd34"]
	if f == nil || f.Total != 7 || f.Status != triage.StatusPending || len(f.Hours) != 2 || f.Samples[0].Text != "x" || got.Version != "v2" || len(got.Deploys) != 1 {
		t.Fatalf("load: %+v %+v", f, got)
	}
	tl, _ := s.Timeline("ab12cd34")
	if len(tl) != 1 || tl[0].Kind != "new" {
		t.Errorf("timeline %v", tl)
	}
	rows, _ := s.Problems()
	if len(rows) != 1 || rows[0].FixedVer != "v2" {
		t.Errorf("rows %+v", rows)
	}
	// forgotten problems leave the table
	delete(got.FPs, "ab12cd34")
	s.Save(got)
	if rows, _ := s.Problems(); len(rows) != 0 {
		t.Error("forgotten problem still listed")
	}
	s.Close()
}

func TestCommandsQueue(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.AddCommand("ab12cd34", "fixed", "PR 12")
	cmds, _ := s.PendingCommands()
	if len(cmds) != 1 || cmds[0].Note != "PR 12" {
		t.Fatalf("%v", cmds)
	}
	s.DoneCommand(cmds[0].ID, nil)
	if cmds, _ := s.PendingCommands(); len(cmds) != 0 {
		t.Error("done command still pending")
	}
}

func TestMigratesStateJSON(t *testing.T) {
	dir := t.TempDir()
	if err := sample().Save(dir); err != nil { // the old JSON format
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.Load()
	if err != nil || st.FPs["ab12cd34"] == nil {
		t.Fatalf("%v %v", err, st)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json.migrated")); err != nil {
		t.Error("state.json not moved aside")
	}
}
