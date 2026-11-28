package setup

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	EtcDir  = "/etc/golytics"
	BinPath = "/usr/local/bin/golytics"
	UnitDst = "/etc/systemd/system/golytics@.service"
	User    = "golytics"
)

// Unit is the systemd template: one instance per project, read-only by design.
const Unit = `# Golytics — one instance per project: golytics@<name> reads
# /etc/golytics/<name>.json (config) and /etc/golytics/<name>.env (SMTP_*, GOLYTICS_TO).
# It reads logs and sends e-mail; it can write only in its state folder.
[Unit]
Description=Golytics — log triage for %i
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=golytics
Group=golytics
SupplementaryGroups=systemd-journal adm
EnvironmentFile=/etc/golytics/%i.env
ExecStart=/usr/local/bin/golytics run -config /etc/golytics/%i.json
ExecReload=/bin/kill -HUP $MAINPID
Restart=always
RestartSec=10
StateDirectory=golytics/%i
StateDirectoryMode=0750
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
MemoryMax=256M
CPUQuota=50%

[Install]
WantedBy=multi-user.target
`

// Instance is an installed project.
type Instance struct {
	Name   string
	Active string // systemctl is-active
	To     string
}

// Instances lists /etc/golytics/*.json.
func Instances() []Instance {
	files, _ := filepath.Glob(filepath.Join(EtcDir, "*.json"))
	sort.Strings(files)
	var out []Instance
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		st, _ := exec.Command("systemctl", "is-active", "golytics@"+name).Output()
		out = append(out, Instance{Name: name, Active: strings.TrimSpace(string(st)), To: ReadEnvFile(EnvPath(name))["GOLYTICS_TO"]})
	}
	return out
}

func ConfigPath(name string) string { return filepath.Join(EtcDir, name+".json") }
func EnvPath(name string) string    { return filepath.Join(EtcDir, name+".env") }
func StateDir(name string) string   { return "/var/lib/golytics/" + name }

// SMTPElsewhere finds SMTP settings in another instance's env (to reuse on a new project).
func SMTPElsewhere() (map[string]string, string) {
	files, _ := filepath.Glob(filepath.Join(EtcDir, "*.env"))
	for _, f := range files {
		env := ReadEnvFile(f)
		if env["SMTP_HOST"] != "" {
			out := map[string]string{}
			for k, v := range env {
				if strings.HasPrefix(k, "SMTP_") {
					out[k] = v
				}
			}
			return out, f
		}
	}
	return nil, ""
}

// Step is one install step, for the progress list.
type Step struct {
	Label string
	Run   func() error
}

// InstallSteps returns the steps that install plan p (as root).
func InstallSteps(p *Plan, cfg []byte, resetState bool) []Step {
	name := p.Instance
	return []Step{
		{"Utilizador golytics (só leitura dos logs)", ensureUser},
		{"Binário em " + BinPath, installSelf},
		{"Serviço systemd golytics@.service", func() error {
			if err := os.WriteFile(UnitDst, []byte(Unit), 0o644); err != nil {
				return err
			}
			return run("systemctl", "daemon-reload")
		}},
		{"Config " + ConfigPath(name), func() error {
			if err := os.MkdirAll(EtcDir, 0o750); err != nil {
				return err
			}
			chownGroup(EtcDir)
			if err := writeFile(ConfigPath(name), cfg, 0o640); err != nil {
				return err
			}
			return writeFile(EnvPath(name), p.Env(), 0o640)
		}},
		{"Estado limpo (destinatário novo: o inventário inicial vai para ele)", func() error {
			if !resetState {
				return nil
			}
			exec.Command("systemctl", "stop", "golytics@"+name).Run()
			for _, f := range []string{"state.json", "golytics.db", "golytics.db-wal", "golytics.db-shm", "spool"} {
				os.RemoveAll(filepath.Join(StateDir(name), f))
			}
			return nil
		}},
		{"Ligar e arrancar golytics@" + name, func() error {
			if err := run("systemctl", "enable", "golytics@"+name); err != nil {
				return err
			}
			if err := run("systemctl", "restart", "golytics@"+name); err != nil {
				return err
			}
			for i := 0; i < 10; i++ {
				time.Sleep(500 * time.Millisecond)
				out, _ := exec.Command("systemctl", "is-active", "golytics@"+name).Output()
				if strings.TrimSpace(string(out)) == "active" {
					return nil
				}
			}
			log, _ := exec.Command("journalctl", "-u", "golytics@"+name, "-n", "8", "--no-pager", "-o", "cat").Output()
			return fmt.Errorf("o serviço não ficou activo:\n%s", log)
		}},
	}
}

func ensureUser() error {
	if exec.Command("id", User).Run() != nil {
		if err := run("useradd", "--system", "--no-create-home", "--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin", User); err != nil {
			return err
		}
	}
	var groups []string
	for _, g := range []string{"systemd-journal", "adm"} {
		if exec.Command("getent", "group", g).Run() == nil {
			groups = append(groups, g)
		}
	}
	if len(groups) > 0 {
		return run("usermod", "-a", "-G", strings.Join(groups, ","), User)
	}
	return nil
}

// installSelf copies the running binary to BinPath (when it runs from elsewhere, e.g. /tmp).
func installSelf() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self, _ = filepath.EvalSymlinks(self)
	if self == BinPath {
		return nil
	}
	in, err := os.Open(self)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := BinPath + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	out.Close()
	return os.Rename(tmp, BinPath)
}

func writeFile(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	chownGroup(tmp)
	return os.Rename(tmp, path)
}

// chownGroup gives root:golytics so the service can read but not write.
func chownGroup(path string) {
	exec.Command("chown", "root:"+User, path).Run()
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// RestartAll restarts every instance (after a binary update).
func RestartAll() []string {
	var done []string
	for _, in := range Instances() {
		if run("systemctl", "restart", "golytics@"+in.Name) == nil {
			done = append(done, in.Name)
		}
	}
	return done
}
