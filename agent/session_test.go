package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

func TestDockerRunArgs(t *testing.T) {
	cfg := dockerConfig{Hook: "/d/hook.sh", CA: "/d/ca.crt", Proxy: "http://172.17.0.1:9", CPUs: 3, MemMB: 12000}
	args, env := dockerRunArgs(cfg, backend.Spec{Name: "tci-7", CPU: 8, MemoryMB: 8192, JITConfig: "s3cret"}, "linux/amd64")
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "s3cret") {
		t.Fatalf("JIT config must not be on the command line: %s", joined)
	}
	for _, want := range []string{
		"run --rm --name tci-7 --label " + dockerLabel, "--platform linux/amd64",
		"--cpus 3", "--memory 8192m", // capped, and as asked
		"--volume /d/hook.sh:" + containerHook + ":ro", "--env ACTIONS_RUNNER_HOOK_JOB_STARTED=" + containerHook,
		"--env https_proxy=http://172.17.0.1:9", "--env no_proxy=localhost,127.0.0.1,::1",
		"--volume /d/ca.crt:" + containerCA + ":ro", "--env SSL_CERT_FILE=" + containerCA,
		"--env " + jitEnvVar + " " + defaultRunnerImage,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in: %s", want, joined)
		}
	}
	if len(env) != 1 || env[0] != jitEnvVar+"=s3cret" {
		t.Errorf("env = %v", env)
	}
	plain, _ := dockerRunArgs(dockerConfig{Hook: "/d/h"}, backend.Spec{Name: "x"}, "")
	if s := strings.Join(plain, " "); strings.Contains(s, "proxy") || strings.Contains(s, "SSL_CERT_FILE") || strings.Contains(s, "--cpus") {
		t.Errorf("no proxy, CA or limits expected: %s", s)
	}
}

func TestRepoFromRemote(t *testing.T) {
	for remote, want := range map[string]string{
		"https://github.com/AshikNesin/tiny-ci":     "AshikNesin/tiny-ci",
		"https://github.com/acme/app.git":           "acme/app",
		"git@github.com:acme/my.app.git":            "acme/my.app",
		"http://local_proxy@127.0.0.1:1/git/acme/a": "acme/a",
		"nonsense": "",
	} {
		if got := repoFromRemote(remote); got != want {
			t.Errorf("%s = %q, want %q", remote, got, want)
		}
	}
}

func TestSessionNetForwards(t *testing.T) {
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	go func() {
		for {
			c, err := up.Accept()
			if err != nil {
				return
			}
			go func() { // answers only after the client finished sending
				b, _ := io.ReadAll(c)
				_, _ = c.Write(append([]byte("got "), b...))
				_ = c.Close()
			}()
		}
	}()
	n, err := startSessionNet("http://user:pw@"+up.Addr().String(), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	addr := n.ln.Addr().String()
	if n.ProxyURL != "http://user:pw@"+addr {
		t.Fatalf("proxy url %s", n.ProxyURL)
	}
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte("hello"))
	_ = c.(*net.TCPConn).CloseWrite()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if b, err := io.ReadAll(c); err != nil || string(b) != "got hello" {
		t.Fatalf("%q %v", b, err)
	}
	// A proxy a container can reach by itself is passed on as it is.
	if n, err := startSessionNet("http://10.1.2.3:8080", "127.0.0.1"); err != nil || n.ln != nil || n.ProxyURL != "http://10.1.2.3:8080" {
		t.Fatalf("%+v %v", n, err)
	}
}

// The hook lets exactly the session's own pull request through. The check
// itself runs here; the kill that follows a refusal is cut off first.
func TestJobHook(t *testing.T) {
	if _, err := os.Stat("/usr/bin/jq"); err != nil {
		t.Skip("needs /usr/bin/jq, which the runner image has")
	}
	dir := t.TempDir()
	const branch = `it's $(touch pwned) a "branch"`
	path, err := writeHook(dir, "Acme/App", branch)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	head, _, found := strings.Cut(string(raw), "echo \"tiny-ci: refused")
	if !found || !strings.Contains(string(raw), "kill -KILL -1") {
		t.Fatal("the hook no longer ends the runner")
	}
	safe := filepath.Join(dir, "check.sh")
	if err := os.WriteFile(safe, []byte(head+"\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	event := func(ref, headRepo, baseRepo string) string {
		b, _ := json.Marshal(map[string]any{"pull_request": map[string]any{
			"head": map[string]any{"ref": ref, "repo": map[string]any{"full_name": headRepo}},
			"base": map[string]any{"repo": map[string]any{"full_name": baseRepo}},
		}})
		return string(b)
	}
	for _, tt := range []struct {
		name, event, payload string
		ok                   bool
	}{
		{"own", "pull_request", event(branch, "acme/app", "acme/app"), true},
		{"fork", "pull_request", event(branch, "eve/app", "acme/app"), false},
		{"other branch", "pull_request", event("other", "acme/app", "acme/app"), false},
		{"other base", "pull_request", event(branch, "acme/app", "acme/other"), false},
		{"push", "push", event(branch, "acme/app", "acme/app"), false},
		{"pull_request_target", "pull_request_target", event(branch, "acme/app", "acme/app"), false},
		{"deleted fork", "pull_request", `{"pull_request":{"head":{"ref":"x","repo":null}}}`, false},
		{"not JSON", "pull_request", `nope`, false},
		{"empty", "pull_request", ``, false},
	} {
		file := filepath.Join(dir, "event.json")
		if err := os.WriteFile(file, []byte(tt.payload), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-e", safe)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_EVENT_NAME=" + tt.event, "GITHUB_EVENT_PATH=" + file}
		out, err := cmd.CombinedOutput()
		if (err == nil) != tt.ok {
			t.Errorf("%s: ok = %v, want %v: %s", tt.name, err == nil, tt.ok, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Fatal("a branch name was run as code")
	}
}

func TestWaitJobs(t *testing.T) {
	waitSettle, waitPoll = 30*time.Millisecond, 5*time.Millisecond
	defer func() { waitSettle, waitPoll = 20*time.Second, 5*time.Second }()
	job := func(id int64, name, result string) backend.SessionJob {
		return backend.SessionJob{GithubJobID: id, Name: name, State: "running", Result: result}
	}
	run := func(t *testing.T, steps ...[]backend.SessionJob) (string, error) {
		var n atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer k" || r.URL.Query().Get("sha") != "abc" {
				http.Error(w, "invalid or revoked session key", http.StatusUnauthorized)
				return
			}
			i := int(n.Add(1)) - 1
			if i == 1 {
				http.Error(w, "restarting", http.StatusBadGateway) // a blip is not an answer
				return
			}
			_ = json.NewEncoder(w).Encode(backend.SessionStatus{Jobs: steps[min(i, len(steps)-1)]})
		}))
		defer srv.Close()
		var out bytes.Buffer
		err := WaitJobs(SessionOptions{Server: srv.URL + "/", Key: "k", Repo: "a/b", Branch: "x", SHA: "abc", Timeout: 400 * time.Millisecond, Out: &out})
		return out.String(), err
	}
	code := func(err error) int {
		if e := (*ExitError)(nil); errors.As(err, &e) {
			return e.Code
		}
		return 0
	}
	if out, err := run(t, nil, nil, []backend.SessionJob{job(1, "a", "pending")}, []backend.SessionJob{job(1, "a", "passed")}); err != nil || !strings.Contains(out, "All 1") {
		t.Errorf("passed: %v %s", err, out)
	}
	// A job that needs another shows up after it: not done yet.
	if _, err := run(t, []backend.SessionJob{job(1, "a", "passed")}, nil, []backend.SessionJob{job(1, "a", "passed"), job(2, "b", "pending")}); code(err) != ExitNotYet {
		t.Errorf("late job: %v", err)
	}
	if _, err := run(t, []backend.SessionJob{job(1, "a", "passed"), job(2, "b", "failed")}); code(err) != ExitJobsFailed || !strings.Contains(err.Error(), "actions/jobs/2/logs") {
		t.Errorf("failed: %v", err)
	}
	if _, err := run(t, nil); code(err) != ExitNotYet || !strings.Contains(err.Error(), "seen no jobs") {
		t.Errorf("nothing yet: %v", err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if err := WaitJobs(SessionOptions{Server: srv.URL, Key: "k", Repo: "a/b", Branch: "x", SHA: "abc", Timeout: time.Minute, Out: io.Discard}); err == nil || code(err) != 0 {
		t.Errorf("a server without sessions must fail at once: %v", err)
	}
}

func TestSessionRunningIgnoresOtherProcesses(t *testing.T) {
	if sessionRunning(os.Getpid()) || sessionRunning(0) || sessionRunning(-1) {
		t.Fatal("claims a process that is not a session")
	}
}
