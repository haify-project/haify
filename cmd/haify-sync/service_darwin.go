package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// launchd LaunchAgent: runs at login as the user, restarted if it exits.
const plistTmpl = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%[1]s</string>
  <key>ProgramArguments</key>
  <array><string>%[2]s</string><string>run</string><string>%[3]s</string><string>--service</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Background</string>
  <key>StandardOutPath</key><string>%[4]s</string>
  <key>StandardErrorPath</key><string>%[4]s</string>
</dict>
</plist>
`

func label(id string) string { return "cn.haify." + id }

func plistPath(id string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", label(id)+".plist"), nil
}

func domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func installService(id, exe, dir string) (string, error) {
	p, err := plistPath(id)
	if err != nil {
		return "", err
	}
	home, _ := os.UserHomeDir()
	logFile := filepath.Join(home, "Library", "Logs", id+".log")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	_ = os.MkdirAll(filepath.Dir(logFile), 0o755)
	content := fmt.Sprintf(plistTmpl, label(id), xmlEscape(exe), xmlEscape(dir), xmlEscape(logFile))
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		return "", err
	}
	_ = exec.Command("launchctl", "bootout", domain()+"/"+label(id)).Run()
	if out, err := exec.Command("launchctl", "bootstrap", domain(), p).CombinedOutput(); err != nil {
		return "", fmt.Errorf("launchctl bootstrap: %v: %s", err, out)
	}
	return "launchd agent " + label(id) + ", log " + logFile, nil
}

func uninstallService(id string) error {
	p, err := plistPath(id)
	if err != nil {
		return err
	}
	_ = exec.Command("launchctl", "bootout", domain()+"/"+label(id)).Run()
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func queryService(id string) string {
	out, err := exec.Command("launchctl", "print", domain()+"/"+label(id)).CombinedOutput()
	if err != nil {
		return "not installed (haify-sync install <dir>)"
	}
	for _, line := range strings.Split(string(out), "\n") {
		if s, ok := strings.CutPrefix(strings.TrimSpace(line), "state = "); ok {
			return "launchd " + label(id) + ": " + s
		}
	}
	return "launchd " + label(id)
}
