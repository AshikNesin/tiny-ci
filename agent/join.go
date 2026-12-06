package agent

// Join: exchanging a one-time code for a token, persisting the agent
// config, and (on macOS) installing the launchd service — the whole
// `tiny-ci agent join <code>` story from PRD §3.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// DefaultConfigPath is where the agent's token lives (~/.config/tiny-ci).
func DefaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "agent.json"
	}
	return filepath.Join(home, ".config", "tiny-ci", "agent.json")
}

// LoadConfig reads the persisted agent configuration.
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w (run tiny-ci agent join first)", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.Server == "" || cfg.Token == "" {
		return Config{}, fmt.Errorf("%s is incomplete: no server or token", path)
	}
	return cfg, nil
}

func saveConfig(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// Join exchanges the one-time code from the dashboard for an agent token,
// stores it, and installs the launchd service (macOS only).
func Join(server, code, name, configPath string, install bool) error {
	if server == "" {
		return fmt.Errorf("--server is required (your tiny-ci base URL)")
	}
	if code == "" {
		return fmt.Errorf("a join code is required (generate one on the Backends page)")
	}
	if name == "" {
		hostname, _ := os.Hostname()
		if hostname == "" {
			hostname = "mac"
		}
		name = hostname
	}
	if configPath == "" {
		configPath = DefaultConfigPath()
	}

	body, _ := json.Marshal(map[string]string{"code": code, "name": name})
	req, err := http.NewRequest(http.MethodPost, trimSlash(server)+"/api/agent/join", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return fmt.Errorf("could not reach %s: %w", server, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("join rejected (%d): %s", resp.StatusCode, string(raw))
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Token == "" {
		return fmt.Errorf("control plane returned no token")
	}

	cfg := Config{Server: trimSlash(server), Token: out.Token, Name: name, Slots: 2}
	if err := saveConfig(configPath, cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	fmt.Printf("Joined %s as agent %q. Token saved to %s.\n", server, name, configPath)

	if install {
		if err := installLaunchd(configPath); err != nil {
			fmt.Printf("Launchd install failed: %v\n", err)
			fmt.Println("Run `tiny-ci agent` manually for now.")
		} else {
			fmt.Println("Installed the tiny-ci launchd service; it will start now and after reboots.")
		}
	} else {
		fmt.Println("Start the agent with `tiny-ci agent` (or pass --install to add a launchd service).")
	}
	return nil
}

func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}
