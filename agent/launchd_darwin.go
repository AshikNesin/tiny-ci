//go:build darwin

package agent

// launchd service installation for the Mac agent (PRD §3: "it installs a
// launchd service and appears in the dashboard"). The service runs the
// agent under the current user, KeepAlive, logs to a rotating file.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

const label = "dev.tinyci.agent"

func installLaunchd(configPath string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	logDir := filepath.Join(home, "Library", "Logs", "tiny-ci")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return err
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key><string>%s</string>
    <key>ProgramArguments</key>
    <array>
        <string>%s</string>
        <string>agent</string>
        <string>--config</string>
        <string>%s</string>
    </array>
    <key>RunAtLoad</key><true/>
    <key>KeepAlive</key><true/>
    <key>StandardOutPath</key><string>%s/agent.log</string>
    <key>StandardErrorPath</key><string>%s/agent.log</string>
</dict>
</plist>
`, label, bin, configPath, logDir, logDir)

	plistPath := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plistPath, []byte(plist), 0o644); err != nil {
		return err
	}
	_ = exec.Command("launchctl", "unload", plistPath).Run()
	return exec.Command("launchctl", "load", plistPath).Run()
}
