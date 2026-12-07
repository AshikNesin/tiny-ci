package agent

// cliManager runs job VMs through a container CLI. Two tools speak nearly
// the same command line, so they share this manager and differ only in a
// cliTool: Apple's `container` (vm_darwin.go) and OrbStack's Docker engine
// (vm_orbstack.go). One foreground `run --rm` process per job; when it
// exits, the runner has exited.

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

// jitEnvVar carries the JIT config into the VM (PRD §6), so it never
// needs shell quoting.
const jitEnvVar = "TINYCI_JIT_CONFIG"

// runnerCommand starts the ephemeral runner inside the image.
var runnerCommand = []string{"/bin/sh", "-c", `cd /home/runner/actions-runner 2>/dev/null || cd /home/runner;
exec ./run.sh --jitconfig "$` + jitEnvVar + `"`}

const defaultRunnerImage = "ghcr.io/actions/actions-runner:latest"

// cliTool is what differs between the container CLIs.
type cliTool struct {
	name string // shown in logs: "container" | "orbstack"
	bin  string // absolute path: launchd gives the agent a minimal PATH
	// runArgs builds the `run` invocation and any extra environment for
	// the CLI process itself. envFile is set when the tool takes the job's
	// secrets from a file (see envFile below).
	runArgs func(spec backend.Spec, envFile string) (args, env []string)
	// envFile: the tool reads the JIT config from a private file
	// (--env-file) because it cannot inherit it from its own environment.
	// The file lives in a 0700 directory and is removed when the VM ends.
	envFile bool
	// list returns the names of this tool's live job VMs.
	list func(ctx context.Context) ([]string, error)
	// rmArgs builds the invocation that force-removes one VM.
	rmArgs func(id string) []string
	// health reports "ok" | "missing" | "broken".
	health func() string
	// ownedOnly makes Destroy refuse ids that list does not return. Set
	// where the tool is shared with the user's own containers.
	ownedOnly bool
}

type cliManager struct {
	tool cliTool

	mu      sync.Mutex
	procs   map[string]*exec.Cmd
	secrets map[string]string // VM name → its env-file directory

	healthMu sync.Mutex
	healthAt time.Time
	healthV  string
}

func newCLIManager(tool cliTool) *cliManager {
	return &cliManager{tool: tool, procs: map[string]*exec.Cmd{}, secrets: map[string]string{}}
}

// Tool is asked on every ping, so the answer is cached briefly.
func (m *cliManager) Tool() string {
	m.healthMu.Lock()
	defer m.healthMu.Unlock()
	if m.healthV == "" || time.Since(m.healthAt) > 30*time.Second {
		m.healthV, m.healthAt = m.tool.health(), time.Now()
	}
	return m.healthV
}

func (m *cliManager) Create(ctx context.Context, spec backend.Spec) error {
	if spec.JITConfig == "" {
		return fmt.Errorf("no JIT config in spec")
	}
	if spec.Name == "" {
		return fmt.Errorf("no VM name in spec")
	}
	var envFile string
	if m.tool.envFile {
		dir, err := writeSecretEnv(spec.JITConfig)
		if err != nil {
			return fmt.Errorf("%s: %w", m.tool.name, err)
		}
		envFile = filepath.Join(dir, "env")
		m.mu.Lock()
		m.secrets[spec.Name] = dir
		m.mu.Unlock()
	}
	args, env := m.tool.runArgs(spec, envFile)
	cmd := exec.Command(m.tool.bin, args...)
	cmd.Env = append(os.Environ(), env...)
	// The tool's own output goes to the agent log, line by line.
	out := slog.NewLogLogger(slog.Default().Handler().WithAttrs(
		[]slog.Attr{slog.String("vm", spec.Name)}), slog.LevelInfo).Writer()
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		m.removeSecrets(spec.Name)
		return fmt.Errorf("%s start: %w", m.tool.name, err)
	}
	m.mu.Lock()
	m.procs[spec.Name] = cmd
	m.mu.Unlock()
	return nil
}

func (m *cliManager) Wait(ctx context.Context, externalID string) (backend.ExitStatus, error) {
	m.mu.Lock()
	cmd := m.procs[externalID]
	m.mu.Unlock()
	if cmd == nil {
		return backend.ExitStatus{Code: 0}, nil
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		m.mu.Lock()
		delete(m.procs, externalID)
		m.mu.Unlock()
		m.removeSecrets(externalID)
		st := backend.ExitStatus{}
		if exitErr, ok := err.(*exec.ExitError); ok {
			st.Code = exitErr.ExitCode()
		}
		return st, nil
	case <-ctx.Done():
		return backend.ExitStatus{}, ctx.Err()
	}
}

func (m *cliManager) Destroy(ctx context.Context, externalID string) error {
	m.mu.Lock()
	cmd, started := m.procs[externalID]
	delete(m.procs, externalID)
	m.mu.Unlock()

	dctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if m.tool.ownedOnly && !started {
		// Not started by this process (an agent restart, an orphan sweep):
		// only remove it if the tool says it is one of ours.
		names, err := m.tool.list(dctx)
		if err != nil || !contains(names, externalID) {
			return nil
		}
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	_ = exec.CommandContext(dctx, m.tool.bin, m.tool.rmArgs(externalID)...).Run()
	m.removeSecrets(externalID)
	return nil
}

// writeSecretEnv writes the JIT config to <new 0700 dir>/env (0600) and
// returns the directory.
func writeSecretEnv(jit string) (string, error) {
	dir, err := os.MkdirTemp("", "tinyci-job-")
	if err != nil {
		return "", fmt.Errorf("secret env dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "env"), []byte(jitEnvVar+"="+jit+"\n"), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("secret env file: %w", err)
	}
	return dir, nil
}

func (m *cliManager) removeSecrets(name string) {
	m.mu.Lock()
	dir := m.secrets[name]
	delete(m.secrets, name)
	m.mu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func (m *cliManager) List() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	names, err := m.tool.list(ctx)
	if err != nil {
		return nil
	}
	return names
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func imageOrDefault(image string) string {
	if image == "" {
		return defaultRunnerImage
	}
	return image
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
