//go:build !darwin

package agent

import "fmt"

func installLaunchd(configPath string) error {
	return fmt.Errorf("launchd services exist only on macOS; run `tiny-ci agent` in the foreground or use your platform's service manager")
}
