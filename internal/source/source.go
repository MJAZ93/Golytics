// Package source reads log lines from journald or files, live (follow) or from the past (replay).
package source

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/MJAZ93/AlwaysDevOPS/internal/config"
)

// Entry is one log record. After joining, Text can hold several lines (a stack, a SQL statement).
type Entry struct {
	Time   time.Time
	Source string // config source name
	Format string
	PID    string
	Ident  string // syslog identifier: "systemd" for the unit's own state changes
	Text   string
	// Position to resume from after a restart.
	Cursor string // journald
	Inode  uint64 // file
	Offset int64  // file
}

// Position is where a source stopped, kept in the state file.
type Position struct {
	Cursor string `json:"cursor,omitempty"`
	Inode  uint64 `json:"inode,omitempty"`
	Offset int64  `json:"offset,omitempty"`
}

type Source interface {
	Name() string
	// Follow sends new entries until ctx ends. pos is where the last run stopped (may be empty).
	Follow(ctx context.Context, pos Position, out chan<- Entry) error
	// Replay sends the entries since t, oldest first, then returns.
	Replay(ctx context.Context, since time.Time, out chan<- Entry) error
}

func New(c config.Source) Source {
	if c.Type == "journald" {
		return &Journald{cfg: c}
	}
	return &File{cfg: c}
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// Clean strips colours and control characters (gin and Go's panics print colours to stderr).
func Clean(s string) string {
	s = ansi.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}
