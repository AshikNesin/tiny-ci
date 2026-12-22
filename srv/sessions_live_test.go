package srv

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// TestSessionCommandLive runs the real binary against this server and the
// machine's real Docker. The fake GitHub's JIT config is not valid, so the
// runner quits, and the job must then move on to the normal routes.
// TINY_CI_DOCKER_TEST=1 go test ./srv -run SessionCommandLive -v
func TestSessionCommandLive(t *testing.T) {
	if os.Getenv("TINY_CI_DOCKER_TEST") != "1" {
		t.Skip("set TINY_CI_DOCKER_TEST=1 to run against Docker")
	}
	e := newSessionEnv(t)
	if _, err := e.DB.Exec("UPDATE profiles SET image = 'ghcr.io/ashiknesin/tinyci-runner:linux-amd64'"); err != nil {
		t.Fatal(err)
	}
	bin, cache := filepath.Join(t.TempDir(), "tiny-ci"), t.TempDir()
	if out, err := exec.Command("go", "build", "-o", bin, "../cmd/tiny-ci").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	run := func(want int, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"session"}, args...)...)
		cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cache, "TINY_CI_SERVER="+e.url, "TINY_CI_SESSION_KEY="+e.key)
		out, err := cmd.CombinedOutput()
		t.Logf("$ tiny-ci session %s\n%s", strings.Join(args, " "), out)
		if code := cmd.ProcessState.ExitCode(); code != want {
			t.Fatalf("exit %d, want %d (%v)", code, want, err)
		}
		return string(out)
	}
	pr := []string{"--repo", "Acme/App", "--branch", "feature"}
	run(1, "start", "--repo", "acme/app", "--branch", "main") // the default branch
	defer run(0, "stop")
	if out := run(0, append([]string{"start"}, pr...)...); !strings.Contains(out, "Attached") {
		t.Fatal(out)
	}
	run(0, append([]string{"start"}, pr...)...) // again: joins it
	live, _ := dbgen.New(e.DB).ListLiveCISessions(context.Background())
	if len(live) != 1 {
		t.Fatalf("sessions: %+v", live)
	}

	e.prJob(7901, "feature", "")
	var job dbgen.Job
	e.eventually("moved on to exe.dev", func() bool {
		job, _ = dbgen.New(e.DB).GetJobByGithubID(context.Background(), 7901)
		return job.State == "runner_online" && *job.BackendID == e.exeID
	})
	var story strings.Builder
	events, _ := dbgen.New(e.DB).ListJobEvents(context.Background(), job.ID)
	for _, ev := range events {
		story.WriteString(ev.State + ": " + ev.Note + "\n")
	}
	t.Log(story.String())
	if !strings.Contains(story.String(), "routed to Cloud session feature") || !strings.Contains(story.String(), "not a valid Base-64") {
		t.Error("the job never ran in the session's Docker")
	}
	wait := append([]string{"wait", "--sha", "abc123", "--timeout", "1s"}, pr...)
	run(3, wait...)
	e.sendJob("completed", 7901, e.repo, []string{"tiny-ci-pr-42"}, map[string]any{"conclusion": "failure"})
	time.Sleep(200 * time.Millisecond)
	wait[4] = "40s"
	if out := run(1, wait...); !strings.Contains(out, "actions/jobs/7901/logs") {
		t.Error(out)
	}
	raw, _ := os.ReadFile(filepath.Join(cache, "tiny-ci", "session", "session.log"))
	if strings.Contains(string(raw), e.key) || strings.Contains(string(raw), "JIT-tci") {
		t.Error("a secret is in the session's log")
	}
}
