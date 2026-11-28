package cli

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"

	"github.com/charmbracelet/huh"
	"golang.org/x/term"

	"github.com/MJAZ93/Golytics/internal/app"
	"github.com/MJAZ93/Golytics/internal/setup"
	"github.com/MJAZ93/Golytics/internal/store"
	"github.com/MJAZ93/Golytics/internal/triage"
)

// Interactive reports whether stdin is a terminal (the menu needs one).
func Interactive() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

func pick(title string, opts []huh.Option[string]) (string, error) {
	var v string
	err := huh.NewForm(huh.NewGroup(huh.NewSelect[string]().Title(title).Options(opts...).
		Height(min(len(opts)+2, 18)).Value(&v))).WithTheme(huh.ThemeCharm()).Run()
	return v, err
}

func ask(title, placeholder string) (string, error) {
	var v string
	err := huh.NewForm(huh.NewGroup(huh.NewInput().Title(title).Placeholder(placeholder).Value(&v))).
		WithTheme(huh.ThemeCharm()).Run()
	return strings.TrimSpace(v), err
}

func pause() {
	fmt.Print("\n" + dim.Render("Enter para voltar ↵ "))
	bufio.NewReader(os.Stdin).ReadString('\n')
}

func clear() { fmt.Print("\033[H\033[2J") }

func done(err error) bool { return errors.Is(err, huh.ErrUserAborted) }

func show(err error) {
	if err != nil {
		fmt.Println(red.Render("✗ " + err.Error()))
	}
}

// Manage is `golytics` with no arguments: on the laptop it picks a server, on a server it
// manages the projects installed there.
func Manage() error {
	if runtime.GOOS != "linux" {
		return laptop()
	}
	if os.Geteuid() != 0 {
		sudo, err := exec.LookPath("sudo")
		if err != nil {
			return errors.New("corra como root")
		}
		self, _ := os.Executable()
		return syscall.Exec(sudo, []string{"sudo", self}, os.Environ())
	}
	return server()
}

// ---- laptop ----

func serversFile() string {
	dir, _ := os.UserConfigDir()
	return filepath.Join(dir, "golytics", "servers")
}

// Remembered lists the servers this laptop installed on.
func Remembered() []string {
	b, _ := os.ReadFile(serversFile())
	var out []string
	for _, l := range strings.Fields(string(b)) {
		out = append(out, l)
	}
	return out
}

func remember(host string) {
	for _, h := range Remembered() {
		if h == host {
			return
		}
	}
	os.MkdirAll(filepath.Dir(serversFile()), 0o700)
	f, err := os.OpenFile(serversFile(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		fmt.Fprintln(f, host)
		f.Close()
	}
}

// sshHosts reads the Host aliases of ~/.ssh/config (no wildcards).
func sshHosts() []string {
	home, _ := os.UserHomeDir()
	b, _ := os.ReadFile(filepath.Join(home, ".ssh", "config"))
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && strings.EqualFold(f[0], "host") {
			for _, h := range f[1:] {
				if !strings.ContainsAny(h, "*?!") {
					out = append(out, h)
				}
			}
		}
	}
	return out
}

func laptop() error {
	for {
		clear()
		fmt.Println(setup.Banner("Os teus servidores"))
		servers := Remembered()
		var opts []huh.Option[string]
		for _, h := range servers {
			opts = append(opts, huh.NewOption("▸ "+h, "go:"+h))
		}
		opts = append(opts, huh.NewOption("+ Instalar num servidor", "install"))
		if len(servers) > 0 {
			opts = append(opts, huh.NewOption("↑ Actualizar o Golytics em todos", "update"))
		}
		opts = append(opts, huh.NewOption("Sair", "quit"))
		v, err := pick("O que quer fazer?", opts)
		if done(err) || v == "quit" {
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(v, "go:"):
			show(interactiveSSH(strings.TrimPrefix(v, "go:"), "$( [ \"$(id -u)\" = 0 ] || echo sudo ) golytics"))
		case v == "install":
			host, err := chooseHost(servers)
			if done(err) || host == "" {
				continue
			}
			show(Install(host, nil))
			pause()
		case v == "update":
			for _, h := range servers {
				show(Install(h, []string{"--update"}))
			}
			pause()
		}
	}
}

func chooseHost(known []string) (string, error) {
	skip := map[string]bool{}
	for _, h := range known {
		skip[h] = true
	}
	var opts []huh.Option[string]
	for _, h := range sshHosts() {
		if !skip[h] {
			opts = append(opts, huh.NewOption(h, h))
		}
	}
	opts = append(opts, huh.NewOption("Outro (escrever)…", ""))
	v, err := pick("Em que servidor? (do ~/.ssh/config)", opts)
	if err != nil || v != "" {
		return v, err
	}
	return ask("Servidor (alias SSH ou utilizador@ip)", "edm")
}

// ---- server ----

func server() error {
	for {
		clear()
		fmt.Println(setup.Banner("Gestão"))
		ins := setup.Instances()
		if len(ins) == 0 {
			fmt.Println(dim.Render("Nada instalado aqui ainda.\n"))
			return setup.Wizard(setup.Options{})
		}
		Ls()
		fmt.Println()
		if len(ins) == 1 {
			back, err := project(ins[0].Name, true)
			if err != nil || !back {
				return err
			}
			continue
		}
		var opts []huh.Option[string]
		for _, in := range ins {
			opts = append(opts, huh.NewOption("▸ "+in.Name, in.Name))
		}
		opts = append(opts, huh.NewOption("+ Novo projecto ou reconfigurar", "setup"), huh.NewOption("Sair", "quit"))
		v, err := pick("Que projecto?", opts)
		if done(err) || v == "quit" {
			return nil
		}
		if err != nil {
			return err
		}
		if v == "setup" {
			show(setup.Wizard(setup.Options{}))
			pause()
			continue
		}
		if _, err := project(v, false); err != nil {
			return err
		}
	}
}

// project is the menu of one installed project; it returns true to go on looping.
func project(name string, only bool) (bool, error) {
	cfg := setup.ConfigPath(name)
	for {
		opts := []huh.Option[string]{
			huh.NewOption("Problemas e acompanhamento", "status"),
			huh.NewOption("Abrir um problema (marcar corrigido, silenciar, bloco para o Claude)", "open"),
			huh.NewOption("Logs do serviço ao vivo", "logs"),
			huh.NewOption("Correr as sondas agora", "check"),
			huh.NewOption("Enviar e-mail de teste", "mail"),
		}
		if only {
			opts = append(opts, huh.NewOption("Reconfigurar ou novo projecto", "setup"), huh.NewOption("Sair", "quit"))
		} else {
			opts = append(opts, huh.NewOption("← Voltar", "back"))
		}
		v, err := pick(name, opts)
		if done(err) || v == "quit" {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		switch v {
		case "back":
			return true, nil
		case "status":
			clear()
			show(Status(cfg))
			pause()
		case "open":
			show(problems(cfg))
		case "logs":
			clear()
			fmt.Println(dim.Render("Ctrl+C para voltar\n"))
			sig := make(chan os.Signal, 1)
			signal.Notify(sig, os.Interrupt)
			Logs(cfg)
			signal.Stop(sig)
		case "check":
			clear()
			LoadEnv(cfg)
			show(app.Check(cfg))
			pause()
		case "mail":
			LoadEnv(cfg)
			if err := app.TestEmail(cfg); err != nil {
				show(err)
			} else {
				fmt.Println(green.Render("✓ enviado"))
			}
			pause()
		case "setup":
			show(setup.Wizard(setup.Options{}))
			pause()
			return true, nil
		}
		clear()
		fmt.Println(setup.Banner("Gestão"))
	}
}

func rank(r store.Row) int {
	switch {
	case r.Status == triage.StatusOpen && r.Regressions > 0:
		return 0
	case r.Status == triage.StatusOpen:
		return 1
	case r.Status == triage.StatusPending:
		return 2
	case r.Status == triage.StatusFixed:
		return 3
	}
	return 4
}

func problems(cfgPath string) error {
	_, s, err := openStore(cfgPath, false)
	if err != nil {
		return err
	}
	rows, err := s.Problems()
	s.Close()
	if err != nil {
		return err
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rank(rows[i]) != rank(rows[j]) {
			return rank(rows[i]) < rank(rows[j])
		}
		return rows[i].LastSeen.After(rows[j].LastSeen)
	})
	mark := []string{red.Render("↺"), amber.Render("●"), "…", green.Render("✓"), dim.Render("·")}
	var opts []huh.Option[string]
	for _, r := range rows {
		opts = append(opts, huh.NewOption(fmt.Sprintf("%s %s %4s/24h  %s", mark[rank(r)], r.ID, fmt.Sprint(r.Last24h), short(r.Title, 70)), r.ID))
	}
	if len(opts) == 0 {
		fmt.Println(dim.Render("Nenhum problema registado."))
		pause()
		return nil
	}
	opts = append([]huh.Option[string]{huh.NewOption("← Voltar", "")}, opts...)
	id, err := pick("Que problema? ( / para procurar )", opts)
	if done(err) || id == "" {
		return nil
	}
	if err != nil {
		return err
	}
	for {
		clear()
		show(Show(cfgPath, id))
		fmt.Println()
		v, err := pick("["+id+"]", []huh.Option[string]{
			huh.NewOption("✓ Marcar como corrigido", "fixed"),
			huh.NewOption("✎ Guardar uma nota", "note"),
			huh.NewOption("↺ Reabrir", "reopen"),
			huh.NewOption("🔇 Silenciar (é ruído)", "silence"),
			huh.NewOption("← Voltar", "back"),
		})
		if done(err) || v == "back" {
			return nil
		}
		if err != nil {
			return err
		}
		var note string
		switch v {
		case "fixed":
			note, err = ask("Nota (opcional)", "ex.: corrigido no commit abc123")
		case "note":
			note, err = ask("Nota", "")
			if note == "" {
				continue
			}
		case "silence":
			note, err = ask("Porquê?", "ex.: câmara do cliente, nada a corrigir")
		}
		if done(err) {
			continue
		}
		if v == "silence" {
			show(Silence(cfgPath, id, note))
		} else {
			show(Command(cfgPath, v, id, note))
		}
		pause()
		if v == "silence" || v == "fixed" {
			return nil
		}
	}
}
