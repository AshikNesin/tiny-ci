//go:build darwin

package agent

// The macOS vmManagers. Apple's `container` tool (PRD §6) runs each
// container in its own lightweight VM with its own kernel, and GitHub's
// actions-runner image boots directly in it; it requires Apple silicon and
// macOS 26+, and its exact flag surface is confirmed by the phase-0 spike.
// OrbStack (vm_orbstack.go) is the alternative for a Mac that has it
// installed instead.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"

	"github.com/ashiknesin/tiny-ci/backend"
)

const containerBin = "/usr/local/bin/container"

// containerRunArgs builds the `container run` invocation for one job VM.
func containerRunArgs(spec backend.Spec) (args, env []string) {
	args = []string{"run", "--rm", "--name", spec.Name}
	if spec.CPU > 0 {
		args = append(args, "--cpus", fmt.Sprint(spec.CPU))
	}
	if spec.MemoryMB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%dMiB", spec.MemoryMB))
	}
	args = append(args, "--env", jitEnvVar+"="+spec.JITConfig, imageOrDefault(spec.Image))
	args = append(args, runnerCommand...)
	return args, nil
}

func newContainerTool() cliTool {
	return cliTool{
		name:    "container",
		bin:     containerBin,
		runArgs: containerRunArgs,
		list: func(ctx context.Context) ([]string, error) {
			out, err := exec.CommandContext(ctx, containerBin, "ls", "--json").Output()
			if err != nil {
				return nil, err
			}
			var vms []struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(out, &vms); err != nil {
				return nil, err
			}
			names := make([]string, 0, len(vms))
			for _, vm := range vms {
				names = append(names, vm.Name)
			}
			return names, nil
		},
		rmArgs: func(id string) []string { return []string{"rm", id} },
		health: func() string {
			if fileExists(containerBin) {
				return "ok"
			}
			return "missing"
		},
	}
}

// newOSVMManager picks the VM tool: "container", "orbstack", or "auto"
// (Apple's container when installed, otherwise OrbStack when installed).
func newOSVMManager(tool string) (VMManager, error) {
	orbDocker, _, _ := orbstackPaths()
	switch tool {
	case "", VMToolAuto:
		if !fileExists(containerBin) && orbDocker != "" {
			tool = VMToolOrbstack
		} else {
			tool = VMToolContainer
		}
	case VMToolContainer, VMToolOrbstack:
	default:
		return nil, fmt.Errorf("unknown VM tool %q: use auto, container or orbstack", tool)
	}

	var m *cliManager
	if tool == VMToolOrbstack {
		m = newCLIManager(newOrbstackTool())
	} else {
		m = newCLIManager(newContainerTool())
	}
	// A missing or broken tool is not fatal: the agent still connects (the
	// dashboard shows the state) but never takes jobs: PRD §6, "no 'run on
	// host' fallback".
	if health := m.Tool(); health != "ok" {
		slog.Warn("agent: VM tool not usable; reporting unhealthy", "tool", tool, "status", health)
	} else {
		slog.Info("agent: VM tool ready", "tool", tool)
	}
	return m, nil
}
