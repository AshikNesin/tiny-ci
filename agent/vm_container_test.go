package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ci/backend"
)

func TestContainerRunArgsKeepJITOffArgv(t *testing.T) {
	args, _ := containerRunArgs(backend.Spec{Name: "tci-7", CPU: 2, MemoryMB: 4096, JITConfig: "s3cret"}, "/tmp/x/env", "")
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "s3cret") {
		t.Fatalf("JIT config on the command line: %s", joined)
	}
	if !strings.Contains(joined, "--env-file /tmp/x/env "+defaultRunnerImage) {
		t.Fatalf("args: %s", joined)
	}
}

// The env file exists, private, while the VM runs and is gone after.
func TestCLIManagerEnvFileLifecycle(t *testing.T) {
	var seen string
	m := newCLIManager(cliTool{
		name: "test", bin: "/bin/sh", envFile: true,
		runArgs: func(spec backend.Spec, envFile, _ string) ([]string, []string) {
			seen = envFile
			// Prove the file is readable by the tool, then exit.
			return []string{"-c", "grep -q '^" + jitEnvVar + "=jit-1$' " + envFile}, nil
		},
		list:   func(context.Context) ([]string, error) { return nil, nil },
		rmArgs: func(string) []string { return []string{"-c", "true"} },
	})
	if err := m.Create(t.Context(), backend.Spec{Name: "tci-1", JITConfig: "jit-1"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Dir(seen))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("env dir: %v %v", info, err)
	}
	st, err := m.Wait(t.Context(), "tci-1")
	if err != nil || st.Code != 0 {
		t.Fatalf("the tool could not read the env file: %+v %v", st, err)
	}
	if _, err := os.Stat(seen); !os.IsNotExist(err) {
		t.Fatalf("env file left behind: %v", err)
	}
}
