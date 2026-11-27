package source

import (
	"bufio"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/MJAZ93/AlwaysDevOPS/internal/config"
)

// File follows a log file like tail -F (survives logrotate) and replays its rotated copies.
type File struct{ cfg config.Source }

func (f *File) Name() string { return f.cfg.Name }

func (f *File) Follow(ctx context.Context, pos Position, out chan<- Entry) error {
	var (
		fh     *os.File
		inode  uint64
		offset int64
		r      *bufio.Reader
		last   time.Time
		buf    []byte
	)
	open := func(resume bool) {
		if fh != nil {
			fh.Close()
			fh = nil
		}
		h, err := os.Open(f.cfg.Path)
		if err != nil {
			return
		}
		st, _ := h.Stat()
		ino := inodeOf(st)
		switch {
		case resume && pos.Inode == ino && pos.Offset <= st.Size():
			offset = pos.Offset
		case resume:
			offset = st.Size() // first run or a different file: start at the end
		default:
			offset = 0 // rotated: the new file is read from the start
		}
		h.Seek(offset, io.SeekStart)
		fh, inode, r = h, ino, bufio.NewReaderSize(h, 1<<20)
	}
	open(true)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if fh != nil {
			for {
				line, err := r.ReadBytes('\n')
				if err != nil {
					buf = append(buf, line...) // partial line: wait for the rest
					break
				}
				if len(buf) > 0 {
					line = append(buf, line...)
					buf = nil
				}
				offset += int64(len(line)) // complete lines only, so a resume never starts mid-line
				e, ok := f.entry(strings.TrimRight(string(line), "\r\n"), &last)
				if !ok {
					continue
				}
				e.Inode, e.Offset = inode, offset
				select {
				case out <- e:
				case <-ctx.Done():
					fh.Close()
					return ctx.Err()
				}
			}
		}
		select {
		case <-ctx.Done():
			if fh != nil {
				fh.Close()
			}
			return ctx.Err()
		case <-tick.C:
		}
		st, err := os.Stat(f.cfg.Path)
		if err != nil {
			continue // between rotation and creation
		}
		if fh == nil || inodeOf(st) != inode || st.Size() < offset {
			buf = nil
			open(fh == nil && inode == 0)
		}
	}
}

func (f *File) Replay(ctx context.Context, since time.Time, out chan<- Entry) error {
	files := rotated(f.cfg.Path, since)
	var last time.Time
	for _, p := range files {
		if err := f.replayOne(ctx, p, since, &last, out); err != nil {
			return err
		}
	}
	return nil
}

func (f *File) replayOne(ctx context.Context, path string, since time.Time, last *time.Time, out chan<- Entry) error {
	h, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer h.Close()
	var rd io.Reader = h
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(h)
		if err != nil {
			return nil
		}
		defer gz.Close()
		rd = gz
	}
	sc := bufio.NewScanner(rd)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		e, ok := f.entry(sc.Text(), last)
		if !ok || e.Time.Before(since) {
			continue
		}
		select {
		case out <- e:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (f *File) entry(line string, last *time.Time) (Entry, bool) {
	if line == "" {
		return Entry{}, false
	}
	if f.cfg.OnlyRe != nil && !f.cfg.OnlyRe.MatchString(line) {
		return Entry{}, false
	}
	t, pid, ok := LineTime(f.cfg.Format, line)
	if !ok {
		t = *last // continuation lines carry no time
		if t.IsZero() {
			t = time.Now()
		}
	}
	*last = t
	return Entry{Time: t, Source: f.cfg.Name, Format: f.cfg.Format, PID: pid, Text: Clean(line)}, true
}

var (
	reNginxErrTime = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) \[\w+\] (\d+)#`)
	reNginxAccTime = regexp.MustCompile(`\[(\d{2}/\w{3}/\d{4}:\d{2}:\d{2}:\d{2} [+-]\d{4})\]`)
	rePgTime       = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)?) (\w+) \[(\d+)\]`)
	reGoTime       = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2})`)
)

// LineTime reads the timestamp (and pid, when the format has one) at the start of a line.
func LineTime(format, line string) (time.Time, string, bool) {
	switch format {
	case "nginx_error":
		if m := reNginxErrTime.FindStringSubmatch(line); m != nil {
			t, err := time.ParseInLocation("2006/01/02 15:04:05", m[1], time.Local)
			return t, m[2], err == nil
		}
	case "nginx_access":
		if m := reNginxAccTime.FindStringSubmatch(line); m != nil {
			t, err := time.Parse("02/Jan/2006:15:04:05 -0700", m[1])
			return t, "", err == nil
		}
	case "postgres":
		if m := rePgTime.FindStringSubmatch(line); m != nil {
			loc := time.Local
			if m[2] == "UTC" {
				loc = time.UTC
			}
			t, err := time.ParseInLocation("2006-01-02 15:04:05", m[1][:19], loc)
			return t, m[3], err == nil
		}
	default:
		if m := reGoTime.FindStringSubmatch(line); m != nil {
			t, err := time.ParseInLocation("2006/01/02 15:04:05", m[1], time.Local)
			return t, "", err == nil
		}
	}
	return time.Time{}, "", false
}

// rotated lists path and its logrotate copies (path.1, path.2.gz…) changed since t, oldest first.
func rotated(path string, since time.Time) []string {
	matches, _ := filepath.Glob(path + ".*")
	type f struct {
		p string
		n int
	}
	var list []f
	for _, m := range matches {
		suffix := strings.TrimSuffix(strings.TrimPrefix(m, path+"."), ".gz")
		n, err := strconv.Atoi(suffix)
		if err != nil {
			continue
		}
		if st, err := os.Stat(m); err != nil || st.ModTime().Before(since) {
			continue
		}
		list = append(list, f{m, n})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].n > list[j].n })
	var out []string
	for _, x := range list {
		out = append(out, x.p)
	}
	return append(out, path)
}

func inodeOf(st os.FileInfo) uint64 {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return uint64(s.Ino)
	}
	return 0
}
