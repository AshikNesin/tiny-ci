package agent

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

func TestOrbstackRunArgs(t *testing.T) {
	args, env := orbstackRunArgs("unix:///x/docker.sock", backend.Spec{
		Name: "tci-7", CPU: 4, MemoryMB: 8192, JITConfig: "s3cret",
	}, "linux/amd64")
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "s3cret") {
		t.Fatalf("JIT config must not be on the command line: %s", joined)
	}
	for _, want := range []string{
		"--host unix:///x/docker.sock run --rm --name tci-7",
		"--label " + orbstackLabel, "--platform linux/amd64", "--cpus 4", "--memory 8192m",
		"--env " + jitEnvVar + " " + defaultRunnerImage,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in: %s", want, joined)
		}
	}
	if len(env) != 1 || env[0] != jitEnvVar+"=s3cret" {
		t.Errorf("env = %v", env)
	}
}

// TestOrbstackLive drives a real OrbStack engine. Run it on a Mac with
// OrbStack: TINY_CI_ORBSTACK_TEST=1 go test ./agent -run OrbstackLive -v
func TestOrbstackLive(t *testing.T) {
	if os.Getenv("TINY_CI_ORBSTACK_TEST") != "1" {
		t.Skip("set TINY_CI_ORBSTACK_TEST=1 to run against OrbStack")
	}
	tool := newOrbstackTool()
	m := newCLIManager(tool)
	if got := m.Tool(); got != "ok" {
		t.Fatalf("Tool() = %q", got)
	}
	_, _, host := orbstackPaths()
	docker := func(args ...string) ([]byte, error) {
		return exec.Command(tool.bin, append([]string{"--host", host}, args...)...).CombinedOutput()
	}

	// A container of the user's own must be invisible and untouchable.
	const mine = "tci-test-not-ours"
	_, _ = docker("rm", "--force", mine)
	if out, err := docker("run", "--detach", "--name", mine, "busybox", "sleep", "300"); err != nil {
		t.Fatalf("start bystander: %v: %s", err, out)
	}
	defer docker("rm", "--force", mine)

	ctx := context.Background()
	const job = "tci-test-job"
	_, _ = docker("rm", "--force", job)
	// The image stands in for the runner: it prints whether the JIT config
	// arrived, then stays up until destroyed.
	spec := backend.Spec{Name: job, CPU: 1, MemoryMB: 256, Image: "busybox", JITConfig: "jit-abc"}
	args, env := tool.runArgs(spec, "", "")
	args = append(args[:len(args)-len(runnerCommand)], "sh", "-c", `test "$`+jitEnvVar+`" = jit-abc && sleep 300`)
	m.tool.runArgs = func(backend.Spec, string, string) ([]string, []string) { return args, env }
	if err := m.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for !contains(m.List(), job) {
		if time.Now().After(deadline) {
			t.Fatalf("job container never listed; List() = %v", m.List())
		}
		time.Sleep(500 * time.Millisecond)
	}
	if contains(m.List(), mine) {
		t.Fatalf("List() returned a container tiny-ci did not start: %v", m.List())
	}

	if err := m.Destroy(ctx, mine); err != nil {
		t.Fatal(err)
	}
	if out, _ := docker("ps", "--filter", "name="+mine, "--format", "{{.Names}}"); !strings.Contains(string(out), mine) {
		t.Fatal("Destroy removed a container tiny-ci did not start")
	}

	waited := make(chan backend.ExitStatus, 1)
	go func() { st, _ := m.Wait(ctx, job); waited <- st }()
	if err := m.Destroy(ctx, job); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waited:
	case <-time.After(30 * time.Second):
		t.Fatal("Wait did not return after Destroy")
	}
	if contains(m.List(), job) {
		t.Fatal("job container still listed after Destroy")
	}
}
