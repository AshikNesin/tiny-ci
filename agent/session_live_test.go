package agent

import (
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

// TestDockerLive drives this machine's real Docker engine with the real
// runner image: TINY_CI_DOCKER_TEST=1 go test ./agent -run DockerLive -v
func TestDockerLive(t *testing.T) {
	if os.Getenv("TINY_CI_DOCKER_TEST") != "1" {
		t.Skip("set TINY_CI_DOCKER_TEST=1 to run against Docker")
	}
	const image = "ghcr.io/ashiknesin/tinyci-runner:linux-amd64"
	dir, ctx := t.TempDir(), context.Background()
	vm, cleanup, err := sessionVMs(ctx, SessionOptions{Repo: "acme/app", Branch: "feature", Image: image, Out: io.Discard}, dir, func(p string) { t.Log(p) })
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	m := vm.(*cliManager)
	bin := m.tool.bin

	// The runner starts, reads its (bogus) JIT config and says why it quits.
	if err := vm.Create(ctx, backend.Spec{Name: "tci-live-1", JITConfig: "bogus", CPU: 64, MemoryMB: 1 << 20, Image: image}); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	st, err := vm.Wait(wctx, "tci-live-1")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("bogus JIT config: exit %d: %s", st.Code, st.Err)
	if st.Err == "" {
		t.Error("no reason given")
	}

	// The same container, running a probe in place of the runner.
	probe := func(name, script string) (string, error) {
		args, _ := m.tool.runArgs(backend.Spec{Name: name, JITConfig: "x", Image: image}, "", "linux/amd64")
		args = append(args[:len(args)-len(runnerCommand)], "/bin/bash", "-c", script)
		pctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		out, err := exec.CommandContext(pctx, bin, args...).CombinedOutput()
		return string(out), err
	}
	out, err := probe("tci-live-2", `set -e
curl -fsS -m 20 -o /dev/null -w 'actions %{http_code}\n' https://broker.actions.githubusercontent.com/health
curl -fsS -m 20 -o /dev/null -w 'npm %{http_code}\n' https://registry.npmjs.org/left-pad
/home/exedev/actions-runner/externals/node24/bin/node -e 'const s=require("tls");console.log("node ok")'
git ls-remote https://github.com/actions/checkout HEAD | wc -l`)
	t.Logf("network:\n%s", out)
	if err != nil {
		t.Errorf("a job container has no working network: %v", err)
	}

	// The hook ends the whole container, so an always() step never runs.
	out, err = probe("tci-live-3", `echo '{}' > /tmp/e.json
export GITHUB_EVENT_NAME=pull_request GITHUB_EVENT_PATH=/tmp/e.json
( bash -e `+containerHook+`; sleep 5; echo ALWAYS-$((40+2)) ) & wait; echo runner gone`)
	t.Logf("refusal: %v\n%s", err, out)
	if strings.Contains(out, "ALWAYS-42") || !strings.Contains(out, "takes no other jobs") {
		t.Error("the hook did not end the job")
	}
	out, err = probe("tci-live-4", `echo '{"pull_request":{"head":{"ref":"feature","repo":{"full_name":"Acme/app"}},"base":{"repo":{"full_name":"acme/app"}}}}' > /tmp/e.json
GITHUB_EVENT_NAME=pull_request GITHUB_EVENT_PATH=/tmp/e.json bash -e `+containerHook)
	if err != nil {
		t.Errorf("its own job was refused: %v\n%s", err, out)
	}
	if names := vm.List(); len(names) != 0 {
		t.Errorf("containers left behind: %v", names)
	}
}
