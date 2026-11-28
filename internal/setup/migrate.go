package setup

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The tool was called AlwaysDevOPS before; these are the paths an old install left.
const (
	legacyEtc   = "/etc/alwaysdevops"
	legacyState = "/var/lib/alwaysdevops"
	legacyBin   = "/usr/local/bin/alwaysdevops"
	legacyUnit  = "/etc/systemd/system/alwaysdevops@.service"
	legacyUser  = "alwaysdevops"
)

// MigrateLegacy moves an AlwaysDevOPS install to Golytics: same configs, same state and
// follow-up history, new names. It does nothing when there is no old install.
func MigrateLegacy(log func(string)) error {
	if _, err := os.Stat(legacyEtc); err != nil {
		return nil
	}
	if _, err := os.Stat(EtcDir); err == nil {
		return fmt.Errorf("%s e %s existem os dois: junte-os à mão", legacyEtc, EtcDir)
	}
	files, _ := filepath.Glob(filepath.Join(legacyEtc, "*.json"))
	var names []string
	for _, f := range files {
		names = append(names, strings.TrimSuffix(filepath.Base(f), ".json"))
	}
	for _, n := range names {
		exec.Command("systemctl", "disable", "--now", "alwaysdevops@"+n).Run()
	}
	if err := ensureUser(); err != nil {
		return err
	}
	if err := installSelf(); err != nil {
		return err
	}
	if err := os.WriteFile(UnitDst, []byte(Unit), 0o644); err != nil {
		return err
	}
	if err := os.Rename(legacyEtc, EtcDir); err != nil {
		return err
	}
	chownGroup(EtcDir)
	all, _ := filepath.Glob(filepath.Join(EtcDir, "*"))
	for _, f := range all {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		s := strings.NewReplacer("ALWAYSDEVOPS_TO", "GOLYTICS_TO", legacyState+"/", "/var/lib/golytics/", "AlwaysDevOPS", "Golytics").Replace(string(b))
		if err := writeFile(f, []byte(s), 0o640); err != nil {
			return err
		}
	}
	if _, err := os.Stat(legacyState); err == nil {
		if err := os.MkdirAll("/var/lib/golytics", 0o755); err != nil {
			return err
		}
		dirs, _ := os.ReadDir(legacyState)
		for _, d := range dirs {
			dst := StateDir(d.Name())
			if err := os.Rename(filepath.Join(legacyState, d.Name()), dst); err != nil {
				return err
			}
			for _, sfx := range []string{"", "-wal", "-shm"} {
				os.Rename(filepath.Join(dst, "alwaysdevops.db"+sfx), filepath.Join(dst, "golytics.db"+sfx))
			}
			exec.Command("chown", "-R", User+":"+User, dst).Run()
		}
		os.Remove(legacyState)
	}
	os.Remove(legacyUnit)
	os.Remove(legacyBin)
	run("systemctl", "daemon-reload")
	for _, n := range names {
		if err := run("systemctl", "enable", "--now", "golytics@"+n); err != nil {
			return err
		}
		log("AlwaysDevOPS → Golytics: " + n + " (config, estado e histórico mantidos)")
	}
	exec.Command("userdel", legacyUser).Run()
	return nil
}
