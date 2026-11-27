package source

import (
	"regexp"
	"strings"
	"time"
)

// Joiner glues continuation lines to the record they belong to: a Go panic's stack, gin's
// [Recovery] dump, gorm's SQL under "SLOW SQL", postgres DETAIL/STATEMENT lines.
// journald stores each printed line as its own entry, so without this a panic is 40 "errors".
type Joiner struct {
	MaxGap   time.Duration // a continuation must come this soon after the previous line
	MaxLines int
	pending  map[string]*Entry // by source + pid
	lines    map[string]int
}

func NewJoiner() *Joiner {
	return &Joiner{MaxGap: 2 * time.Second, MaxLines: 120, pending: map[string]*Entry{}, lines: map[string]int{}}
}

var (
	reGoHeader = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}|\[GIN\]|\[GIN-debug\]|panic: |fatal error: |SIGSEGV|SIGBUS)`)
	rePgCont   = regexp.MustCompile(`^\S+ \S+ \w+ \[\d+\] (?:\S+@\S+ )?(DETAIL|HINT|STATEMENT|CONTEXT|QUERY|LOCATION):`)
)

// IsContinuation says whether e continues the previous record of its source/pid.
func IsContinuation(e Entry) bool {
	switch e.Format {
	case "golog":
		if e.Ident == "systemd" {
			return false
		}
		return !reGoHeader.MatchString(e.Text)
	case "postgres":
		return rePgCont.MatchString(e.Text) || (!rePgTime.MatchString(e.Text) && strings.HasPrefix(e.Text, "\t"))
	}
	return false
}

// Add takes one entry and returns the records that are now complete.
func (j *Joiner) Add(e Entry) []Entry {
	key := e.Source + "/" + e.PID
	var done []Entry
	if p := j.pending[key]; p != nil {
		if IsContinuation(e) && e.Time.Sub(p.Time) <= j.MaxGap && j.lines[key] < j.MaxLines {
			if strings.TrimSpace(e.Text) != "" || j.lines[key] > 0 {
				p.Text += "\n" + e.Text
				j.lines[key]++
			}
			p.Cursor, p.Inode, p.Offset = e.Cursor, e.Inode, e.Offset
			return nil
		}
		if IsContinuation(e) && e.Time.Sub(p.Time) <= j.MaxGap {
			return nil // record too long: drop the tail
		}
		done = append(done, *p)
		delete(j.pending, key)
		delete(j.lines, key)
	}
	if e.Format == "golog" || e.Format == "postgres" {
		if strings.TrimSpace(e.Text) == "" {
			return done
		}
		c := e
		j.pending[key] = &c
		j.lines[key] = 0
		return done
	}
	return append(done, e)
}

// Flush returns the records idle for longer than MaxGap (all of them when now is zero).
func (j *Joiner) Flush(now time.Time) []Entry {
	var done []Entry
	for k, p := range j.pending {
		if now.IsZero() || now.Sub(p.Time) > j.MaxGap {
			done = append(done, *p)
			delete(j.pending, k)
			delete(j.lines, k)
		}
	}
	return done
}
