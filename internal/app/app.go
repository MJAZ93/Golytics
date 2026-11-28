// Package app wires sources, triage, probes and mail into the live loop and the replay.
package app

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/MJAZ93/Golytics/internal/config"
	"github.com/MJAZ93/Golytics/internal/forensics"
	"github.com/MJAZ93/Golytics/internal/mail"
	"github.com/MJAZ93/Golytics/internal/probe"
	"github.com/MJAZ93/Golytics/internal/source"
	"github.com/MJAZ93/Golytics/internal/store"
	"github.com/MJAZ93/Golytics/internal/triage"
)

const seedWindow = 7 * 24 * time.Hour

// Run is the service: follows every source, runs the probes and mails what triage decides.
func Run(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	smtp, err := mail.FromEnv(cfg.Email.To)
	if err != nil {
		return err
	}
	sender := &mail.Sender{SMTP: smtp, Spool: filepath.Join(cfg.StateDir, "spool"), Logf: log.Printf}
	db, err := store.Open(cfg.StateDir)
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	defer db.Close()
	st, err := db.Load()
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	eng := triage.New(cfg, st, sender.Send)
	eng.Forensics = func(unit string, from, to time.Time) *triage.Evidence {
		return forensics.Collect(unit, from, to, true)
	}
	eng.Binary = forensics.BinaryOf(mainUnit(cfg))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if !st.Seeded {
		now := time.Now()
		log.Printf("first run: reading the last %s of history (no mails)", seedWindow)
		eng.Quiet = true
		n, err := replayMerged(ctx, cfg, now.Add(-seedWindow), now, eng)
		if err != nil {
			return err
		}
		eng.FinishSeed(now)
		eng.Quiet = false
		log.Printf("history: %d records, %d fingerprints; sending the initial inventory", n, len(st.FPs))
		eng.Inventory(now.Add(-seedWindow), now)
		if err := db.Save(st); err != nil {
			return err
		}
	}

	entries := make(chan source.Entry, 10000)
	for _, sc := range cfg.Sources {
		go follow(ctx, source.New(sc), st.Positions[sc.Name], entries)
	}
	probes := make(chan triage.ProbeResult, 64)
	probe.Run(ctx, cfg.Probes, probes)

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	joiner := source.NewJoiner()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	lastSave := time.Now()
	var retrying atomic.Bool
	log.Printf("watching %s: %d sources, %d probes, mails to %s", cfg.Project, len(cfg.Sources), len(cfg.Probes), strings.Join(smtp.To, ", "))

	for {
		select {
		case <-ctx.Done():
			for _, r := range joiner.Flush(time.Time{}) {
				eng.Observe(r)
			}
			log.Printf("stopping; saving state")
			return db.Save(st)
		case e := <-entries:
			for _, r := range joiner.Add(e) {
				eng.Observe(r)
			}
		case r := <-probes:
			eng.Probe(r)
		case <-hup:
			if c, err := config.Load(cfgPath); err != nil {
				log.Printf("reload: %v (keeping the old config)", err)
			} else {
				eng.SetConfig(c)
				cfg = c
				log.Printf("config reloaded (sources and probes change only on restart)")
			}
		case now := <-tick.C:
			for _, r := range joiner.Flush(now) {
				eng.Observe(r)
			}
			eng.Tick(now)
			if now.Sub(lastSave) >= time.Minute {
				lastSave = now
				if now.Minute() == 0 {
					eng.Binary = forensics.BinaryOf(mainUnit(cfg))
				}
				applyCommands(db, eng)
				if err := db.Save(st); err != nil {
					log.Printf("state: %v", err)
				}
				if retrying.CompareAndSwap(false, true) {
					go func() { defer retrying.Store(false); sender.Retry() }()
				}
			}
		}
	}
}

func follow(ctx context.Context, s source.Source, pos source.Position, out chan<- source.Entry) {
	for ctx.Err() == nil {
		err := s.Follow(ctx, pos, out)
		if ctx.Err() != nil {
			return
		}
		log.Printf("source %s stopped: %v; again in 10 s", s.Name(), err)
		pos = source.Position{} // resume from now: a cursor that broke journalctl once will again
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
}

// replayMerged feeds every source in [since, until) to the engine in time order (a k-way merge,
// so hourly digests see each hour complete) and returns the number of records. Zero until = no end.
func replayMerged(ctx context.Context, cfg *config.Config, since, until time.Time, eng *triage.Engine) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type stream struct {
		ch   chan source.Entry
		head *source.Entry
		err  chan error
	}
	var streams []*stream
	for _, sc := range cfg.Sources {
		s := &stream{ch: make(chan source.Entry, 4096), err: make(chan error, 1)}
		src := source.New(sc)
		go func() {
			s.err <- src.Replay(ctx, since, s.ch)
			close(s.ch)
		}()
		streams = append(streams, s)
	}
	next := func(s *stream) {
		if e, ok := <-s.ch; ok {
			s.head = &e
		} else {
			s.head = nil
		}
	}
	for _, s := range streams {
		next(s)
	}
	joiner := source.NewJoiner()
	n := 0
	var last time.Time
	for {
		var best *stream
		for _, s := range streams {
			if s.head != nil && (best == nil || s.head.Time.Before(best.head.Time)) {
				best = s
			}
		}
		if best == nil || !until.IsZero() && !best.head.Time.Before(until) {
			break
		}
		e := *best.head
		next(best)
		if e.Time.After(last) {
			for _, r := range joiner.Flush(e.Time) {
				eng.Observe(r)
				n++
			}
			last = e.Time
			eng.Tick(last)
		}
		for _, r := range joiner.Add(e) {
			eng.Observe(r)
			n++
		}
	}
	for _, r := range joiner.Flush(time.Time{}) {
		eng.Observe(r)
		n++
	}
	cancel() // stop the readers still running (until reached)
	for _, s := range streams {
		for range s.ch {
		}
		if err := <-s.err; err != nil && err != context.Canceled {
			return n, err
		}
	}
	return n, nil
}

// Replay runs triage over the past and writes the mails it would have sent to outDir.
// It never sends anything. warmup is read silently first and summed up in one inventory mail.
func Replay(cfgPath string, since, warmup time.Duration, outDir string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	n := 0
	var written []string
	send := func(m triage.Mail) error {
		n++
		base := fmt.Sprintf("%03d-%s-%s", n, m.At.In(cfg.Location).Format("0102-1504"), m.Kind)
		os.WriteFile(filepath.Join(outDir, base+".txt"), []byte("Assunto: "+m.Subject+"\n\n"+m.Text), 0o644)
		os.WriteFile(filepath.Join(outDir, base+".html"), []byte(m.HTML), 0o644)
		for _, f := range m.Files {
			os.WriteFile(filepath.Join(outDir, base+"-"+f.Name), f.Body, 0o644)
		}
		written = append(written, fmt.Sprintf("%s  %s", base, m.Subject))
		return nil
	}
	st := triage.NewState()
	eng := triage.New(cfg, st, send)
	eng.Forensics = func(unit string, from, to time.Time) *triage.Evidence {
		return forensics.Collect(unit, from, to, false) // the past: no current systemd state
	}
	ctx := context.Background()
	now := time.Now()
	start := now.Add(-since)
	if warmup > 0 {
		eng.Quiet = true
		if _, err := replayMerged(ctx, cfg, start, start.Add(warmup), eng); err != nil {
			return err
		}
		eng.FinishSeed(start.Add(warmup))
		eng.Quiet = false
		eng.Inventory(start, start.Add(warmup))
		start = start.Add(warmup)
	}
	recs, err := replayMerged(ctx, cfg, start, now, eng)
	if err != nil {
		return err
	}
	eng.Tick(now)
	fmt.Printf("%d records, %d fingerprints, %d mails in %s\n", recs, len(st.FPs), n, outDir)
	for _, w := range written {
		fmt.Println("  " + w)
	}
	db, err := store.Open(outDir)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Save(st)
}

// applyCommands runs what the CLI left in the commands table (golytics fixed/reopen/note).
func applyCommands(db *store.Store, eng *triage.Engine) {
	cmds, err := db.PendingCommands()
	if err != nil {
		log.Printf("commands: %v", err)
		return
	}
	for _, c := range cmds {
		err := eng.Apply(c)
		if err != nil {
			log.Printf("command %s %s: %v", c.Kind, c.Problem, err)
		} else {
			log.Printf("command %s %s applied", c.Kind, c.Problem)
		}
		db.DoneCommand(c.ID, err)
	}
}

// Check loads the config and runs each probe once.
func Check(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	fmt.Printf("config OK: %s, %d sources, %d probes, %d ignore rules, state in %s\n",
		cfg.Project, len(cfg.Sources), len(cfg.Probes), len(cfg.Ignore), cfg.StateDir)
	for _, p := range cfg.Probes {
		r := probe.Check(context.Background(), p)
		mark := "✓"
		if !r.OK {
			mark = "✗ " + r.Title
		}
		fmt.Printf("  %-12s %s %s %s\n", p.Name, mark, oneLine(r.Detail), r.Version)
	}
	if _, err := mail.FromEnv(cfg.Email.To); err != nil {
		fmt.Printf("  smtp: ✗ %v\n", err)
	} else {
		fmt.Printf("  smtp: configured\n")
	}
	return nil
}

var spaces = regexp.MustCompile(`\s+`)

func oneLine(s string) string {
	s = spaces.ReplaceAllString(s, " ")
	if len(s) > 100 {
		s = s[:100] + "…"
	}
	return s
}

// TestEmail sends one mail to check SMTP.
func TestEmail(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	smtp, err := mail.FromEnv(cfg.Email.To)
	if err != nil {
		return err
	}
	m := triage.Mail{Kind: "test", At: time.Now(), Subject: cfg.Email.SubjectPrefix + " teste do Golytics",
		Text: "Se está a ler isto, o Golytics consegue enviar e-mails para " + strings.Join(smtp.To, ", ") + ".\n",
		HTML: "<p>Se está a ler isto, o Golytics consegue enviar e-mails.</p>"}
	return smtp.SendRaw(mail.Build(smtp.From, smtp.To, m))
}

// mainUnit is the first journald unit watched: the application.
func mainUnit(cfg *config.Config) string {
	for _, s := range cfg.Sources {
		if s.Type == "journald" && s.Unit != "" {
			return s.Unit
		}
	}
	return ""
}
