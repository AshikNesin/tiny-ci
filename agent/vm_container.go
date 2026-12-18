package agent

import (
	"fmt"

	"github.com/ashiknesin/tiny-ci/backend"
)

// containerRunArgs builds Apple's `container run` invocation for one job
// VM (vm_darwin.go). The JIT config travels in envFile (--env-file), never
// on the command line, where any local user could read it with ps.
func containerRunArgs(spec backend.Spec, envFile, _ string) (args, env []string) {
	args = []string{"run", "--rm", "--name", spec.Name}
	if spec.CPU > 0 {
		args = append(args, "--cpus", fmt.Sprint(spec.CPU))
	}
	if spec.MemoryMB > 0 {
		args = append(args, "--memory", fmt.Sprintf("%dMiB", spec.MemoryMB))
	}
	args = append(args, "--env-file", envFile, imageOrDefault(spec.Image))
	args = append(args, runnerCommand...)
	return args, nil
}
