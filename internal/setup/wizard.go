package setup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/huh/spinner"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"

	"github.com/MJAZ93/Golytics/internal/config"
	"github.com/MJAZ93/Golytics/internal/mail"
	"github.com/MJAZ93/Golytics/internal/triage"
)

// Options for a run of the wizard; with Yes it asks nothing (scripts, CI).
type Options struct {
	DryRun  bool
	Service string
	Email   string
	Name    string
	Yes     bool
	Update  bool   // only replace the binary and restart every instance
	Dir     string // the app's folder (install.sh passes $PWD): its service is chosen
}

var (
	accent  = lipgloss.Color("#9BE41C")
	muted   = lipgloss.AdaptiveColor{Light: "#6b7280", Dark: "#9ca3af"}
	bad     = lipgloss.Color("#ef4444")
	title   = lipgloss.NewStyle().Bold(true).Foreground(accent)
	dim     = lipgloss.NewStyle().Foreground(muted)
	okMark  = lipgloss.NewStyle().Foreground(accent).Render("✓")
	noMark  = lipgloss.NewStyle().Foreground(muted).Render("–")
	errMark = lipgloss.NewStyle().Foreground(bad).Render("✗")
	box     = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(accent).Padding(0, 2).MarginBottom(1)
)

func Banner(sub string) string {
	host, _ := os.Hostname()
	return box.Render(title.Render("Golytics") + dim.Render("  ·  "+host) + "\n" + sub)
}

func interactive() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

func form(groups ...*huh.Group) *huh.Form {
	return huh.NewForm(groups...).WithTheme(huh.ThemeCharm()).WithAccessible(!interactive())
}

// Wizard runs the interactive setup.
func Wizard(o Options) error {
	if os.Geteuid() != 0 && !o.DryRun {
		return errors.New("o setup instala um serviço: corra com sudo (sudo golytics setup)")
	}
	if !o.DryRun {
		if err := MigrateLegacy(func(s string) { fmt.Printf("  %s %s\n", okMark, s) }); err != nil {
			return fmt.Errorf("migrar do AlwaysDevOPS: %w", err)
		}
	}
	if o.Update {
		fmt.Println(Banner("Actualizar"))
		return update(o.DryRun)
	}
	fmt.Println(Banner("Vigia os logs de produção e envia por e-mail o que há para fazer."))

	existing := Instances()
	unit := o.Service
	var reconf *Instance
	if unit == "" && len(existing) > 0 && !o.Yes {
		var lines []string
		for _, in := range existing {
			mark := okMark
			if in.Active != "active" {
				mark = errMark
			}
			lines = append(lines, fmt.Sprintf("  %s %-14s %s  %s", mark, in.Name, in.Active, dim.Render("→ "+in.To)))
		}
		fmt.Println(title.Render("Neste servidor") + "\n" + strings.Join(lines, "\n") + "\n")
		action := "new"
		opts := []huh.Option[string]{huh.NewOption("Vigiar um projecto novo", "new"),
			huh.NewOption("Só actualizar o binário e reiniciar tudo", "update")}
		for _, in := range existing {
			opts = append(opts, huh.NewOption("Reconfigurar "+in.Name, "reconf:"+in.Name))
		}
		opts = append(opts, huh.NewOption("Sair", "quit"))
		if err := form(huh.NewGroup(huh.NewSelect[string]().Title("O que quer fazer?").Options(opts...).Value(&action))).Run(); err != nil {
			return quiet(err)
		}
		switch {
		case action == "quit":
			return nil
		case action == "update":
			return update(o.DryRun)
		case strings.HasPrefix(action, "reconf:"):
			name := strings.TrimPrefix(action, "reconf:")
			for i := range existing {
				if existing[i].Name == name {
					reconf = &existing[i]
				}
			}
			if c, err := config.Load(ConfigPath(name)); err == nil && len(c.Sources) > 0 {
				unit = c.Sources[0].Unit
			}
		}
	}

	var services []Service
	if unit == "" {
		var err error
		if services, err = Services(); err != nil {
			return err
		}
		if here := InDir(services, o.Dir); len(here) == 1 {
			unit = here[0].Unit
			fmt.Printf("  %s serviço %s (corre em %s)\n\n", okMark, unit, o.Dir)
		} else if len(here) > 1 {
			services = here
		}
	}
	if unit == "" {
		if len(services) == 0 {
			return errors.New("não encontrei serviços systemd a correr que pareçam uma aplicação")
		}
		if o.Yes {
			unit = services[0].Unit
		} else {
			var opts []huh.Option[string]
			for _, s := range services {
				opts = append(opts, huh.NewOption(fmt.Sprintf("%-22s %s", s.Unit, dim.Render(s.Description)), s.Unit))
			}
			if err := form(huh.NewGroup(huh.NewSelect[string]().Title("Que serviço quer vigiar?").
				Description("Os serviços do sistema (nginx, postgres, ssh…) não aparecem.").Options(opts...).Height(min(len(opts)+2, 14)).Value(&unit))).Run(); err != nil {
				return quiet(err)
			}
		}
	}

	var found Found
	detect := func() { found = Detect(ShowService(unit)) }
	if interactive() {
		spinner.New().Title(" A procurar logs, portas, health, nginx, base de dados e cron…").Action(detect).Run()
	} else {
		detect()
	}
	printFound(found)

	p := &Plan{Found: found, Timezone: localTZ(), DailyAt: "07:30", On: map[string]bool{}}
	p.Instance = CleanName(unit)
	if reconf != nil {
		p.Instance = reconf.Name
	}
	p.Name = o.Name
	if p.Name == "" {
		p.Name = strings.ToUpper(p.Instance[:1]) + p.Instance[1:]
	}
	if c, err := config.Load(ConfigPath(p.Instance)); err == nil {
		p.Name, p.Timezone, p.DailyAt = c.Project, c.Timezone, c.DailyAt
	}
	oldTo := ReadEnvFile(EnvPath(p.Instance))["GOLYTICS_TO"]
	emails := o.Email
	if emails == "" {
		emails = oldTo
	}

	items := p.Items()
	var chosen []string
	var itemOpts []huh.Option[string]
	for _, it := range items {
		itemOpts = append(itemOpts, huh.NewOption(it.Label, it.Key).Selected(true))
		chosen = append(chosen, it.Key)
	}
	tzOpts := uniqOpts(p.Timezone, "Africa/Maputo", "Europe/Lisbon", "America/Sao_Paulo", "UTC")
	marker := strings.Join(found.Markers, " ")

	if !o.Yes {
		err := form(
			huh.NewGroup(
				huh.NewMultiSelect[string]().Title("O que vigiar?").Description("Espaço marca/desmarca, Enter continua.").Options(itemOpts...).Value(&chosen),
			),
			huh.NewGroup(
				huh.NewInput().Title("Nome do projecto").Description("Aparece no assunto dos e-mails.").Value(&p.Name).
					Validate(func(s string) error {
						if strings.TrimSpace(s) == "" {
							return errors.New("escreva um nome")
						}
						return nil
					}),
				huh.NewInput().Title("E-mail para os avisos").Description("Vários separados por vírgula.").Placeholder("eu@exemplo.com").Value(&emails).
					Validate(func(s string) error { _, err := ParseEmails(s); return err }),
				huh.NewInput().Title("Pasta do código no repositório").
					Description("Para os e-mails dizerem «onde olhar» com caminhos do repo (ex.: backend/). Pode ficar vazio.").
					Placeholder("backend/").Value(&marker),
				huh.NewSelect[string]().Title("Fuso horário").Options(tzOpts...).Value(&p.Timezone),
				huh.NewInput().Title("Hora do relatório diário").Value(&p.DailyAt).Validate(validHour),
			),
		).Run()
		if err != nil {
			return quiet(err)
		}
	}
	for _, k := range chosen {
		p.On[k] = true
	}
	p.Found.Markers = nil
	for _, m := range strings.Fields(strings.ReplaceAll(marker, ",", " ")) {
		p.Found.Markers = append(p.Found.Markers, strings.TrimSuffix(strings.Trim(m, "/"), "/")+"/")
	}
	p.On["journal"] = true
	to, err := ParseEmails(emails)
	if err != nil {
		return err
	}
	p.To = to

	if err := chooseSMTP(p, o); err != nil {
		return quiet(err)
	}

	cfg, err := p.Config()
	if err != nil {
		return err
	}
	fmt.Println(summary(p))
	if o.DryRun {
		fmt.Println(title.Render(ConfigPath(p.Instance)) + "\n" + string(cfg))
		fmt.Println(title.Render(EnvPath(p.Instance)) + "\n" + maskEnv(string(p.Env())))
		fmt.Println(dim.Render("(--dry-run: nada foi instalado)"))
		return nil
	}
	ok := true
	if !o.Yes {
		if err := form(huh.NewGroup(huh.NewConfirm().Title("Instalar e ligar agora?").Affirmative("Sim, instalar").Negative("Cancelar").Value(&ok))).Run(); err != nil {
			return quiet(err)
		}
	}
	if !ok {
		fmt.Println(dim.Render("Cancelado: nada foi instalado."))
		return nil
	}

	reset := oldTo != "" && oldTo != strings.Join(p.To, ",")
	for _, s := range InstallSteps(p, cfg, reset) {
		if strings.HasPrefix(s.Label, "Estado limpo") && !reset {
			continue
		}
		var err error
		run := func() { err = s.Run() }
		if interactive() {
			spinner.New().Title(" " + s.Label).Action(run).Run()
		} else {
			run()
		}
		if err != nil {
			fmt.Printf("  %s %s\n    %v\n", errMark, s.Label, err)
			return errors.New("a instalação parou")
		}
		fmt.Printf("  %s %s\n", okMark, s.Label)
	}

	test := true
	if !o.Yes {
		form(huh.NewGroup(huh.NewConfirm().Title("Enviar um e-mail de teste para " + strings.Join(p.To, ", ") + "?").Affirmative("Sim").Negative("Não").Value(&test))).Run()
	}
	if test {
		if err := sendTest(p); err != nil {
			fmt.Printf("  %s e-mail de teste: %v\n", errMark, err)
		} else {
			fmt.Printf("  %s e-mail de teste enviado\n", okMark)
		}
	}
	fmt.Println()
	fmt.Println(box.Render(title.Render("A vigiar "+p.Name) + "\n" +
		"Nos próximos minutos chega o «Inventário inicial» com o que já está nos logs.\n" +
		"Depois: urgências na hora, novidades de hora a hora e um relatório às " + p.DailyAt + ".\n\n" +
		dim.Render("golytics ls                    ") + "projectos e estado\n" +
		dim.Render("golytics status "+pad(p.Instance)) + "problemas e acompanhamento\n" +
		dim.Render("golytics logs "+pad(p.Instance)+"  ") + "o que o serviço está a fazer\n" +
		dim.Render("sudo golytics setup            ") + "mudar alguma coisa"))
	return nil
}

func pad(s string) string { return fmt.Sprintf("%-15s", s) }

func update(dry bool) error {
	if dry {
		fmt.Println(dim.Render("(--dry-run) actualizaria " + BinPath + " e reiniciaria todas as instâncias"))
		return nil
	}
	if err := installSelf(); err != nil {
		return err
	}
	done := RestartAll()
	fmt.Printf("  %s binário actualizado e reiniciado: %s\n", okMark, strings.Join(done, ", "))
	return nil
}

func chooseSMTP(p *Plan, o Options) error {
	if p.Found.SMTP["SMTP_HOST"] != "" {
		use := true
		if !o.Yes {
			if err := form(huh.NewGroup(huh.NewConfirm().
				Title(fmt.Sprintf("Usar o SMTP da aplicação (%s, em %s)?", p.Found.SMTP["SMTP_HOST"], p.Found.SMTPFrom)).
				Affirmative("Sim").Negative("Outro").Value(&use))).Run(); err != nil {
				return err
			}
		}
		if use {
			p.SMTP = p.Found.SMTP
			return nil
		}
	}
	if s, from := SMTPElsewhere(); s != nil {
		use := true
		if !o.Yes {
			if err := form(huh.NewGroup(huh.NewConfirm().
				Title(fmt.Sprintf("Usar o SMTP que já está em %s (%s)?", from, s["SMTP_HOST"])).
				Affirmative("Sim").Negative("Outro").Value(&use))).Run(); err != nil {
				return err
			}
		}
		if use {
			p.SMTP = s
			return nil
		}
	}
	if o.Yes {
		return errors.New("sem SMTP: corra o setup interactivo para o configurar")
	}
	s := map[string]string{"SMTP_PORT": "587"}
	host, port, user, pass, from := "", s["SMTP_PORT"], "", "", ""
	err := form(huh.NewGroup(
		huh.NewNote().Title("SMTP").Description("Para enviar os e-mails (ex.: smtp.gmail.com com uma app password)."),
		huh.NewInput().Title("Servidor").Placeholder("smtp.exemplo.com").Value(&host).Validate(required),
		huh.NewInput().Title("Porta").Value(&port).Validate(required),
		huh.NewInput().Title("Utilizador").Value(&user),
		huh.NewInput().Title("Palavra-passe").EchoMode(huh.EchoModePassword).Value(&pass),
		huh.NewInput().Title("Remetente (From)").Placeholder("alertas@exemplo.com").Value(&from),
	)).Run()
	if err != nil {
		return err
	}
	p.SMTP = map[string]string{"SMTP_HOST": host, "SMTP_PORT": port, "SMTP_USER": user, "SMTP_PASS": pass, "SMTP_FROM": from}
	return nil
}

func sendTest(p *Plan) error {
	for k, v := range p.SMTP {
		os.Setenv(k, v)
	}
	os.Setenv("GOLYTICS_TO", strings.Join(p.To, ","))
	s, err := mail.FromEnv(p.To)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	m := triage.Mail{Kind: "test", At: time.Now(), Subject: "[" + p.Name + "] Golytics ligado em " + host,
		Text: fmt.Sprintf("O Golytics está a vigiar %s em %s.\nOs avisos vêm para %s.\n", p.Name, host, strings.Join(p.To, ", ")),
		HTML: fmt.Sprintf("<p>O Golytics está a vigiar <b>%s</b> em %s.</p>", p.Name, host)}
	return s.SendRaw(mail.Build(s.From, s.To, m))
}

func printFound(f Found) {
	line := func(ok bool, s string) {
		m := okMark
		if !ok {
			m = noMark
		}
		fmt.Printf("  %s %s\n", m, s)
	}
	fmt.Println(title.Render("Encontrei"))
	line(true, fmt.Sprintf("serviço %s (%s)", f.Service.Unit, f.Format))
	ports := "nenhuma porta"
	if len(f.Ports) > 0 {
		var ps []string
		for _, p := range f.Ports {
			ps = append(ps, fmt.Sprint(p))
		}
		ports = "portas " + strings.Join(ps, ", ")
	}
	line(len(f.Ports) > 0, ports)
	line(f.HealthURL != "", or(f.HealthURL, "health: não encontrei"))
	if f.Nginx != nil {
		line(true, "nginx "+strings.Join(f.Nginx.Domains, ", ")+dim.Render("  "+f.Nginx.File))
	} else {
		line(false, "nginx: nenhum site aponta para estas portas")
	}
	if f.Postgres != nil {
		line(true, fmt.Sprintf("postgres %s@%s", f.Postgres.User, f.Postgres.DB))
	} else {
		line(false, "postgres: não encontrei a base nas variáveis da aplicação")
	}
	line(f.BackupLog != "", or(f.BackupLog, "cron: nenhum com log"))
	line(len(f.Markers) > 0, or(strings.Join(f.Markers, " "), "pasta do código: não aparece nos logs")+dim.Render("  (para «onde olhar»)"))
	line(f.SMTP != nil, or(f.SMTPFrom, "SMTP: não está nas variáveis da aplicação"))
	fmt.Println()
}

func summary(p *Plan) string {
	var on []string
	for _, it := range p.Items() {
		if p.On[it.Key] {
			on = append(on, "  "+okMark+" "+it.Label)
		}
	}
	return box.Render(title.Render(p.Name) + dim.Render("  →  golytics@"+p.Instance) + "\n" +
		strings.Join(on, "\n") + "\n\n" +
		"E-mails: " + strings.Join(p.To, ", ") + " · SMTP " + p.SMTP["SMTP_HOST"] + "\n" +
		"Relatório diário: " + p.DailyAt + " (" + p.Timezone + ")")
}

var reMaskPass = regexp.MustCompile(`(?m)^(SMTP_PASS=).*$`)

func maskEnv(s string) string { return reMaskPass.ReplaceAllString(s, "$1••••••") }

func localTZ() string {
	out, err := exec.Command("timedatectl", "show", "-p", "Timezone", "--value").Output()
	if tz := strings.TrimSpace(string(out)); err == nil && tz != "" && tz != "Etc/UTC" && tz != "UTC" {
		return tz
	}
	return "Africa/Maputo"
}

func uniqOpts(vals ...string) []huh.Option[string] {
	seen := map[string]bool{}
	var out []huh.Option[string]
	for _, v := range vals {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, huh.NewOption(v, v))
		}
	}
	return out
}

func validHour(s string) error {
	var h, m int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || h > 23 || m > 59 || h < 0 || m < 0 {
		return errors.New("formato HH:MM, ex. 07:30")
	}
	return nil
}

func required(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("obrigatório")
	}
	return nil
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func quiet(err error) error {
	if errors.Is(err, huh.ErrUserAborted) {
		fmt.Println(dim.Render("Cancelado."))
		return nil
	}
	return err
}
