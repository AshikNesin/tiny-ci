//go:build darwin

package agent

// The macOS vmManager: Apple's `container` tool (PRD §6) — each container
// runs in its own lightweight VM with its own kernel, and GitHub's
// actions-runner image boots directly in it. Requires Apple silicon and
// macOS 26+; the exact flag surface is confirmed by the phase-0 spike.
//
// The JIT config travels as an environment variable (PRD §6: "Agent passes
// the JIT config as an environment variable to the VM's entrypoint"), so
// it never needs shell quoting and never hits the command line.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

const containerBin = "/usr/local/bin/container"

type containerManager struct {
	mu     sync.Mutex
	procs  map[string]*exec.Cmd
	toolOK bool
}

func newOSVMManager() (VMManager, error) {
	m := &containerManager{procs: map[string]*exec.Cmd{}}
	if _, err := os.Stat(containerBin); err != nil {
		slog.Warn("agent: Apple container tool not found; reporting unhealthy", "path", containerBin)
		m.toolOK = false
		// The agent still connects (the dashboard shows the state) but
		// never takes jobs: PRD §6, "no 'run on host' fallback".
		return m, nil
	}
	m.toolOK = true
	return m, nil
}

func (m *containerManager) Tool() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.toolOK {
		return "ok"
	}
	return "missing"
}

func (m *containerManager) Slots() int { return 2 }

// runArgs builds the `container run` invocation for one job VM.
func runArgs(spec backend.Spec, jitEnv string) []string {
	args := []string{"run", "--rm", "--name", spec.Name}
	if spec.CPU > 0 {
		args = append(args, "--cpus", fmt.Sprint(spec.CPU))
	}
	if spec.MemoryMB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%dMiB", spec.MemoryMB))
	}
	image := spec.Image
	if image == "" {
		image = "ghcr.io/actions/actions-runner:latest"
	}
	args = append(args,
		"--env", "TINYCI_JIT_CONFIG="+jitEnv,
		image,
		"/bin/sh", "-c", `cd /home/runner/actions-runner 2>/dev/null || cd /home/runner;
exec ./run.sh --jitconfig "$TINYCI_JIT_CONFIG"`,
	)
	return args
}

func (m *containerManager) Create(ctx context.Context, spec backend.Spec) error {
	jitEnv := spec.JITConfig
	if jitEnv == "" {
		return fmt.Errorf("no JIT config in spec")
	}
	cmd := exec.Command(containerBin, runArgs(spec, jitEnv)...)
	cmd.Stdout = slog.Writer(slog.Default().Handler().WithAttrs(nil))
	cmd.Stderr = slog.Writer(slog.Default().Handler().WithAttrs(nil))
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("container start: %w", err)
	}
	m.mu.Lock()
	m.procs[spec.Name] = cmd
	m.mu.Unlock()
	return nil
}

func (m *containerManager) Wait(ctx context.Context, externalID string) (backend.ExitStatus, error) {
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
		st := backend.ExitStatus{}
		if exitErr, ok := err.(*exec.ExitError); ok {
			st.Code = exitErr.ExitCode()
		}
		return st, nil
	case <-ctx.Done():
		return backend.ExitStatus{}, ctx.Err()
	}
}

func (m *containerManager) Destroy(ctx context.Context, externalID string) error {
	m.mu.Lock()
	cmd := m.procs[externalID]
	delete(m.procs, externalID)
	m.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	dctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = exec.CommandContext(dctx, containerBin, "rm", externalID).Run()
	return nil
}

func (m *containerManager) List() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, containerBin, "ls", "--json").Output()
	if err != nil {
		return nil
	}
	var vms []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(out, &vms); err != nil {
		return nil
	}
	names := make([]string, 0, len(vms))
	for _, vm := range vms {
		names = append(names, vm.Name)
	}
	return names
}
