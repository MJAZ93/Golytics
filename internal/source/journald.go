package source

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"time"

	"github.com/MJAZ93/AlwaysDevOPS/internal/config"
)

// Journald reads one systemd unit through journalctl -o json.
type Journald struct{ cfg config.Source }

func (j *Journald) Name() string { return j.cfg.Name }

func (j *Journald) Follow(ctx context.Context, pos Position, out chan<- Entry) error {
	args := []string{"-u", j.cfg.Unit, "-o", "json", "--no-pager", "-f"}
	if pos.Cursor != "" {
		args = append(args, "--after-cursor="+pos.Cursor)
	} else {
		args = append(args, "-n", "0")
	}
	return j.run(ctx, args, out)
}

func (j *Journald) Replay(ctx context.Context, since time.Time, out chan<- Entry) error {
	args := []string{"-u", j.cfg.Unit, "-o", "json", "--no-pager", "--since", "@" + strconv.FormatInt(since.Unix(), 10)}
	return j.run(ctx, args, out)
}

func (j *Journald) run(ctx context.Context, args []string, out chan<- Entry) error {
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr limitedBuf
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("journalctl: %w", err)
	}
	r := bufio.NewReaderSize(stdout, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if e, ok := ParseJournalJSON(line); ok {
				e.Source, e.Format = j.cfg.Name, j.cfg.Format
				select {
				case out <- e:
				case <-ctx.Done():
					_ = cmd.Wait()
					return ctx.Err()
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = cmd.Wait()
			return err
		}
	}
	if err := cmd.Wait(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("journalctl: %v: %s", err, stderr.String())
	}
	return ctx.Err()
}

// ParseJournalJSON turns one `journalctl -o json` line into an Entry.
func ParseJournalJSON(line []byte) (Entry, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(line, &m) != nil {
		return Entry{}, false
	}
	str := func(k string) string {
		raw, ok := m[k]
		if !ok {
			return ""
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		// journald sends non-UTF-8 messages as an array of bytes
		var b []byte
		var ints []int
		if json.Unmarshal(raw, &ints) == nil {
			for _, i := range ints {
				b = append(b, byte(i))
			}
			return string(b)
		}
		return ""
	}
	us, err := strconv.ParseInt(str("__REALTIME_TIMESTAMP"), 10, 64)
	if err != nil {
		return Entry{}, false
	}
	return Entry{
		Time:   time.UnixMicro(us),
		PID:    str("_PID"),
		Ident:  str("SYSLOG_IDENTIFIER"),
		Text:   Clean(str("MESSAGE")),
		Cursor: str("__CURSOR"),
	}, true
}

type limitedBuf struct{ b []byte }

func (l *limitedBuf) Write(p []byte) (int, error) {
	if len(l.b) < 4096 {
		l.b = append(l.b, p...)
	}
	return len(p), nil
}
func (l *limitedBuf) String() string { return string(l.b) }
