package agent

// The OrbStack vmManager: each job is a container on OrbStack's Docker
// engine. Unlike Apple's `container`, these containers share the kernel
// of OrbStack's one Linux VM, so a job is isolated from macOS by that VM
// but from other jobs only by container boundaries. See docs/mac-agent.md.
//
// The engine is addressed by OrbStack's own socket, not the current
// Docker context, so the agent never lands on another engine by accident.
// Every job container carries a label, and only labelled containers are
// listed or removed: the control plane's orphan sweep destroys whatever
// List returns that it does not know, and this engine also holds the
// user's own containers.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

const (
	orbstackLabel = "dev.tinyci.vm=1"
	orbstackApp   = "/Applications/OrbStack.app/Contents/MacOS"
)

// orbstackPaths finds the docker CLI and the engine socket. docker is
// empty when OrbStack is not installed.
func orbstackPaths() (docker, orbctl, host string) {
	home, _ := os.UserHomeDir()
	for _, p := range []string{
		filepath.Join(orbstackApp, "xbin", "docker"),
		filepath.Join(home, ".orbstack", "bin", "docker"),
	} {
		if fileExists(p) {
			docker = p
			break
		}
	}
	for _, p := range []string{
		filepath.Join(orbstackApp, "bin", "orbctl"),
		filepath.Join(home, ".orbstack", "bin", "orbctl"),
	} {
		if fileExists(p) {
			orbctl = p
			break
		}
	}
	return docker, orbctl, "unix://" + filepath.Join(home, ".orbstack", "run", "docker.sock")
}

// orbstackRunArgs builds the `docker run` invocation for one job. The JIT
// config is passed by name only (`--env NAME`) and inherited from the CLI
// process's environment, so it never appears on a command line.
func orbstackRunArgs(host string, spec backend.Spec, platform string) (args, env []string) {
	args = []string{"--host", host, "run", "--rm", "--name", spec.Name, "--label", orbstackLabel}
	if platform != "" {
		args = append(args, "--platform", platform)
	}
	if spec.CPU > 0 {
		args = append(args, "--cpus", fmt.Sprint(spec.CPU))
	}
	if spec.MemoryMB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%dm", spec.MemoryMB))
	}
	args = append(args, "--env", jitEnvVar, imageOrDefault(spec.Image))
	args = append(args, runnerCommand...)
	return args, []string{jitEnvVar + "=" + spec.JITConfig}
}

func newOrbstackTool() cliTool {
	docker, orbctl, host := orbstackPaths()
	reachable := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, docker, "--host", host, "version",
			"--format", "{{.Server.Version}}").Run() == nil
	}
	return cliTool{
		name: "orbstack",
		bin:  docker,
		runArgs: func(spec backend.Spec, _, platform string) ([]string, []string) {
			return orbstackRunArgs(host, spec, platform)
		},
		list: func(ctx context.Context) ([]string, error) {
			out, err := exec.CommandContext(ctx, docker, "--host", host, "ps", "--all",
				"--filter", "label="+orbstackLabel, "--format", "{{.Names}}").Output()
			if err != nil {
				return nil, err
			}
			return strings.Fields(string(out)), nil
		},
		rmArgs: func(id string) []string {
			return []string{"--host", host, "rm", "--force", id}
		},
		inspectArgs: func(image string) []string {
			return []string{"--host", host, "image", "inspect", "--format", "{{.Os}}/{{.Architecture}}", image}
		},
		pullArgs: func(image, platform string) []string {
			args := []string{"--host", host, "pull", "--quiet"}
			if platform != "" {
				args = append(args, "--platform", platform)
			}
			return append(args, image)
		},
		health: func() string {
			if docker == "" {
				return "missing"
			}
			if reachable() {
				return "ok"
			}
			// OrbStack is installed but not running (after a reboot, say):
			// start it once and look again.
			if orbctl != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				_ = exec.CommandContext(ctx, orbctl, "start").Run()
				cancel()
				if reachable() {
					return "ok"
				}
			}
			return "broken"
		},
		ownedOnly: true,
	}
}
