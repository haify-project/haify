package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// A systemd user unit: runs while the user is logged in, or always once
// `loginctl enable-linger` is set for the user.
const unitTmpl = `[Unit]
Description=Haify directory sync %[3]s
After=network-online.target

[Service]
ExecStart=%[2]s run %[3]s --service
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
`

func unitPath(id string) (string, error) {
	cfg, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cfg, "systemd", "user", id+".service"), nil
}

// systemdQuote quotes an ExecStart argument.
func systemdQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(s) + `"`
}

func installService(id, exe, dir string) (string, error) {
	p, err := unitPath(id)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	content := fmt.Sprintf(unitTmpl, id, systemdQuote(exe), systemdQuote(dir))
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		return "", err
	}
	for _, args := range [][]string{{"--user", "daemon-reload"}, {"--user", "enable", "--now", id + ".service"}} {
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	return "systemd user unit " + id + ".service; `loginctl enable-linger` keeps it running while logged out", nil
}

func uninstallService(id string) error {
	_ = exec.Command("systemctl", "--user", "disable", "--now", id+".service").Run()
	p, err := unitPath(id)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	return nil
}

func queryService(id string) string {
	out, _ := exec.Command("systemctl", "--user", "is-active", id+".service").Output()
	s := strings.TrimSpace(string(out))
	if s == "" || s == "inactive" {
		if _, err := os.Stat(must(unitPath(id))); err != nil {
			return "not installed (haify-sync install <dir>)"
		}
	}
	return "systemd --user " + id + ".service: " + s
}

func must(s string, _ error) string { return s }
