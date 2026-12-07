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
)

const containerBin = "/usr/local/bin/container"

func newContainerTool() cliTool {
	return cliTool{
		name:    "container",
		bin:     containerBin,
		runArgs: containerRunArgs,
		envFile: true,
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
