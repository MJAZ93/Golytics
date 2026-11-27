// AlwaysDevOPS — reads a project's production logs, triages them and e-mails what needs doing,
// each problem ready to paste into a Claude session. It never changes code or the server.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"
	_ "time/tzdata" // timezones even on a server without tzdata

	"github.com/MJAZ93/AlwaysDevOPS/internal/app"
	"github.com/MJAZ93/AlwaysDevOPS/internal/cli"
	"github.com/MJAZ93/AlwaysDevOPS/internal/config"
	"github.com/MJAZ93/AlwaysDevOPS/internal/setup"
)

var version = "dev"

const usage = `AlwaysDevOPS — vigia os logs de produção e envia por e-mail o que há para fazer.

No seu computador
  alwaysdevops install SERVIDOR        instala num servidor (SSH) e abre o assistente lá
  alwaysdevops install SERVIDOR --update   só actualiza o binário e reinicia tudo
  alwaysdevops on SERVIDOR COMANDO…    corre um comando no servidor (ex.: on edm status)

No servidor
  sudo alwaysdevops setup              assistente: novo projecto, reconfigurar, actualizar
  alwaysdevops ls                      projectos neste servidor
  alwaysdevops status [PROJ]           problemas por estado (aberto, voltou, corrigido…)
  alwaysdevops show [PROJ] ID          um problema: histórico e o bloco para o Claude
  alwaysdevops fixed [PROJ] ID [NOTA]  marcar como corrigido (confirma depois do deploy)
  alwaysdevops reopen [PROJ] ID        reabrir
  alwaysdevops note [PROJ] ID NOTA     guardar uma nota
  alwaysdevops silence [PROJ] ID [POR] deixar de avisar sobre este problema
  alwaysdevops logs [PROJ]             o que o serviço está a fazer
  alwaysdevops test-email [PROJ]       enviar um e-mail de teste
  alwaysdevops check [PROJ]            validar a config e correr as sondas uma vez
  alwaysdevops replay -config F -since 7d [-warmup 2d] [-out DIR]
                                       o que teria enviado (não envia nada)
  alwaysdevops run -config F           o serviço (usado pelo systemd)

PROJ pode ficar de fora quando só há um projecto no servidor.`

func main() {
	if len(os.Args) < 2 {
		fmt.Println(usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	if err := dispatch(cmd, args); err != nil {
		fmt.Fprintln(os.Stderr, "✗ "+err.Error())
		os.Exit(1)
	}
}

func dispatch(cmd string, args []string) error {
	switch cmd {
	case "install":
		if len(args) < 1 {
			return fmt.Errorf("alwaysdevops install SERVIDOR")
		}
		return cli.Install(args[0], args[1:])
	case "on":
		if len(args) < 2 {
			return fmt.Errorf("alwaysdevops on SERVIDOR COMANDO…")
		}
		return cli.On(args[0], args[1:])
	case "setup":
		fs := flag.NewFlagSet("setup", flag.ExitOnError)
		var o setup.Options
		fs.BoolVar(&o.DryRun, "dry-run", false, "detect and show the config; install nothing")
		fs.StringVar(&o.Service, "service", "", "systemd unit to watch")
		fs.StringVar(&o.Email, "email", "", "recipients, comma separated")
		fs.StringVar(&o.Name, "name", "", "project name")
		fs.BoolVar(&o.Yes, "yes", false, "ask nothing (needs -service and -email)")
		fs.BoolVar(&o.Update, "update", false, "only update the binary and restart every instance")
		fs.Parse(args)
		return setup.Wizard(o)
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		c := fs.String("config", "", "config file")
		fs.Parse(args)
		log.SetFlags(0) // journald adds the time
		log.Printf("AlwaysDevOPS %s", version)
		return app.Run(*c)
	case "replay":
		fs := flag.NewFlagSet("replay", flag.ExitOnError)
		c := fs.String("config", "", "config file")
		since := fs.String("since", "7d", "how far back")
		warmup := fs.String("warmup", "0", "read this first part silently, then one inventory mail")
		out := fs.String("out", "./replay", "where to write the mails")
		fs.Parse(args)
		s, err := config.ParseDuration(*since)
		if err != nil {
			return err
		}
		var w time.Duration
		if *warmup != "0" {
			if w, err = config.ParseDuration(*warmup); err != nil {
				return err
			}
		}
		return app.Replay(*c, s, w, *out)
	case "ls":
		return cli.Ls()
	case "status", "logs", "check", "test-email":
		proj := ""
		if len(args) > 0 {
			proj = args[0]
		}
		if cmd == "check" || cmd == "test-email" {
			proj = flagConfig(args, proj)
		}
		p, err := cli.Resolve(proj)
		if err != nil {
			return err
		}
		switch cmd {
		case "status":
			return cli.Status(p)
		case "logs":
			return cli.Logs(p)
		case "check":
			cli.LoadEnv(p)
			return app.Check(p)
		default:
			cli.LoadEnv(p)
			if err := app.TestEmail(p); err != nil {
				return err
			}
			fmt.Println("✓ enviado")
			return nil
		}
	case "show", "fixed", "reopen", "note", "silence":
		proj, id, rest, err := projectAndID(args)
		if err != nil {
			return fmt.Errorf("alwaysdevops %s [PROJ] ID: %w", cmd, err)
		}
		p, err := cli.Resolve(proj)
		if err != nil {
			return err
		}
		note := strings.Join(rest, " ")
		switch cmd {
		case "show":
			return cli.Show(p, id)
		case "silence":
			return cli.Silence(p, id, note)
		case "note":
			if note == "" {
				return fmt.Errorf("escreva a nota")
			}
		}
		return cli.Command(p, cmd, id, note)
	case "version", "-v", "--version":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		fmt.Println(usage)
		return nil
	}
	fmt.Println(usage)
	return fmt.Errorf("comando desconhecido: %s", cmd)
}

// projectAndID reads "[PROJ] ID [words…]": an 8-hex-char word is the id.
func projectAndID(args []string) (proj, id string, rest []string, err error) {
	isID := func(s string) bool {
		if len(s) != 8 {
			return false
		}
		for _, c := range s {
			if !strings.ContainsRune("0123456789abcdef", c) {
				return false
			}
		}
		return true
	}
	switch {
	case len(args) >= 1 && isID(args[0]):
		return "", args[0], args[1:], nil
	case len(args) >= 2 && isID(args[1]):
		return args[0], args[1], args[2:], nil
	}
	return "", "", nil, fmt.Errorf("falta o id do problema (8 caracteres, ex. 52cbdcae)")
}

// flagConfig keeps "-config F" working for check/test-email.
func flagConfig(args []string, def string) string {
	for i, a := range args {
		if (a == "-config" || a == "--config") && i+1 < len(args) {
			return args[i+1]
		}
	}
	return def
}
