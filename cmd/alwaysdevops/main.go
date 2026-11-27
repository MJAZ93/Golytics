// AlwaysDevOPS — reads a project's production logs, triages them and e-mails what needs doing,
// each problem ready to paste into a Claude session. It never changes code or the server.
//
//	alwaysdevops run        -config /etc/alwaysdevops/mavonela.json
//	alwaysdevops replay     -config mavonela.json -since 7d [-warmup 1d] [-out ./replay]
//	alwaysdevops check      -config mavonela.json
//	alwaysdevops test-email -config mavonela.json
//	alwaysdevops status     -config mavonela.json
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"time"
	_ "time/tzdata" // timezones even on a server without tzdata

	"github.com/MJAZ93/AlwaysDevOPS/internal/app"
	"github.com/MJAZ93/AlwaysDevOPS/internal/config"
	"github.com/MJAZ93/AlwaysDevOPS/internal/triage"
)

var version = "dev"

func main() {
	log.SetFlags(0) // journald adds the time
	if len(os.Args) < 2 {
		usage()
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/alwaysdevops/config.json", "project config (JSON)")
	since := fs.String("since", "7d", "replay: how far back")
	warmup := fs.String("warmup", "0", "replay: read this first part silently and sum it up in one inventory mail")
	out := fs.String("out", "./replay", "replay: where to write the mails")
	fs.Parse(os.Args[2:])

	var err error
	switch cmd {
	case "run":
		log.Printf("AlwaysDevOPS %s", version)
		err = app.Run(*cfgPath)
	case "replay":
		var s, w time.Duration
		if s, err = config.ParseDuration(*since); err == nil {
			if *warmup != "0" {
				w, err = config.ParseDuration(*warmup)
			}
		}
		if err == nil {
			err = app.Replay(*cfgPath, s, w, *out)
		}
	case "check":
		err = app.Check(*cfgPath)
	case "test-email":
		if err = app.TestEmail(*cfgPath); err == nil {
			fmt.Println("sent")
		}
	case "status":
		err = status(*cfgPath)
	case "version":
		fmt.Println(version)
	default:
		usage()
	}
	if err != nil {
		log.Fatalf("%s: %v", cmd, err)
	}
}

func status(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	st, err := triage.LoadState(cfg.StateDir)
	if err != nil {
		return err
	}
	fmt.Printf("version %s · started %s · %d fingerprints\n", st.Version, st.StartedAt.In(cfg.Location).Format("02/01 15:04"), len(st.FPs))
	for name, p := range st.Probes {
		mark := "✓"
		if !p.OK {
			mark = "✗ " + p.Title
		}
		fmt.Printf("  probe %-10s %s\n", name, mark)
	}
	for _, in := range st.Incidents {
		if in.Closed.IsZero() {
			fmt.Printf("  OPEN incident: %s (since %s)\n", in.Title, in.Opened.In(cfg.Location).Format("02/01 15:04"))
		}
	}
	var fps []*triage.FP
	for _, f := range st.FPs {
		fps = append(fps, f)
	}
	sort.Slice(fps, func(i, j int) bool { return fps[i].LastSeen.After(fps[j].LastSeen) })
	fmt.Printf("\n%-8s  %-9s  %6s  %-11s  %s\n", "id", "kind", "total", "last", "title")
	for _, f := range fps {
		state := ""
		if !f.Resolved.IsZero() {
			state = " (resolved)"
		}
		fmt.Printf("%-8s  %-9s  %6d  %-11s  %.90s%s\n", f.ID, f.Kind, f.Total, f.LastSeen.In(cfg.Location).Format("02/01 15:04"), f.Title, state)
	}
	return nil
}

func usage() {
	fmt.Fprintln(os.Stderr, `AlwaysDevOPS — watches production logs and e-mails what needs doing.

  alwaysdevops run        -config FILE   the service (systemd)
  alwaysdevops replay     -config FILE -since 7d [-warmup 1d] [-out DIR]
                                         what it would have sent, written to DIR; sends nothing
  alwaysdevops check      -config FILE   validate the config and run each probe once
  alwaysdevops test-email -config FILE   send one test e-mail
  alwaysdevops status     -config FILE   fingerprints, probes and open incidents from the state`)
	os.Exit(2)
}
