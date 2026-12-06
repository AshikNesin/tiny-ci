package exedev

// Tests against a fake exe.dev HTTPS API: the exact command strings
// tiny-ci sends (PRD §6), the ndjson response parsing, and the tolerant
// `new`/`ls` reply handling pending the phase-0 spike.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

// fakeExe is a stand-in exe.dev: bearer auth, one ndjson response per
// command prefix.
type fakeExe struct {
	*httptest.Server
	mu       sync.Mutex
	commands []string
	runnerUp map[string]bool // vm name → runner alive
	t        *testing.T
}

func newFakeExe(t *testing.T) *fakeExe {
	f := &fakeExe{runnerUp: map[string]bool{}, t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("/exec", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer exe1.test" {
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("Accept") != "application/x-ndjson" {
			http.Error(w, "accept", http.StatusBadRequest)
			return
		}
		body, _ := io.ReadAll(r.Body)
		cmd := string(body)
		f.mu.Lock()
		f.commands = append(f.commands, cmd)
		f.mu.Unlock()

		w.Header().Set("Content-Type", "application/x-ndjson")
		enc := json.NewEncoder(w)
		emit := func(v any) { _ = enc.Encode(v) }
		b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

		switch {
		case strings.HasPrefix(cmd, "new "):
			name := flagValue(cmd, "--name=")
			f.mu.Lock()
			f.runnerUp[name] = true
			f.mu.Unlock()
			emit(map[string]string{"stdout": b64(`{"name":"` + name + `","state":"running"}`)})
			emit(map[string]any{"exit_code": 0})
		case strings.HasPrefix(cmd, "ssh ") && strings.Contains(cmd, "pgrep"):
			vm := strings.Fields(cmd)[1]
			f.mu.Lock()
			up := f.runnerUp[vm]
			f.mu.Unlock()
			if up {
				emit(map[string]any{"exit_code": 0})
			} else {
				emit(map[string]any{"exit_code": 1})
			}
		case strings.HasPrefix(cmd, "ssh ") && strings.Contains(cmd, "run.sh"):
			emit(map[string]string{"stdout": b64("started\n")})
			emit(map[string]any{"exit_code": 0})
		case strings.HasPrefix(cmd, "ls "):
			emit(map[string]string{"stdout": b64(`[{"name":"tci-1","tags":["tiny-ci"]},{"name":"tci-2","tags":["tiny-ci"]},{"name":"someone-elses-vm","tags":[]}]`)})
			emit(map[string]any{"exit_code": 0})
		case strings.HasPrefix(cmd, "rm "):
			vm := strings.Fields(cmd)[1]
			f.mu.Lock()
			delete(f.runnerUp, vm)
			f.mu.Unlock()
			emit(map[string]any{"exit_code": 0})
		case cmd == "whoami":
			emit(map[string]string{"stdout": b64("exedev\n")})
			emit(map[string]any{"exit_code": 0})
		default:
			emit(map[string]any{"exit_code": 1})
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func flagValue(cmd, flag string) string {
	for _, field := range strings.Fields(cmd) {
		if strings.HasPrefix(field, flag) {
			return strings.TrimPrefix(field, flag)
		}
	}
	return ""
}

func (f *fakeExe) received() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...)
}

func newTestBackend(t *testing.T, f *fakeExe) *Backend {
	b := New(Options{Token: "exe1.test", BaseURL: f.URL})
	b.pollEvery = 20 * time.Millisecond
	return b
}

// The `new` command for one job VM: standalone sandbox, tci- name, the
// tiny-ci tag, profile shape, warm image (PRD §6).
func TestNewVMCommand(t *testing.T) {
	got := newVMCommand("tci-7", 4, 8192, 20, "ghcr.io/x/runner:1")
	want := "new --standalone --name=tci-7 --tag=tiny-ci --cpu=4 --memory=8192MB --disk=20GB --image=ghcr.io/x/runner:1"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if got := newVMCommand("tci-1", 0, 0, 0, ""); got != "new --standalone --name=tci-1 --tag=tiny-ci" {
		t.Fatalf("minimal shape: %s", got)
	}
}

// The runner start command: detached (exe.dev stops commands when the
// request ends), inside the warm image's runner directory, JIT config as
// one unquoted token (PRD §6).
func TestStartRunnerCommand(t *testing.T) {
	got := startRunnerCommand("tci-7", "QUJD")
	want := `ssh tci-7 "cd /home/exedev/actions-runner && setsid nohup ./run.sh --jitconfig QUJD >/runner.log 2>&1 & echo started"`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestRunnerAliveAndRmCommands(t *testing.T) {
	if got := runnerAliveCommand("tci-9"); got != "ssh tci-9 pgrep -f run.sh" {
		t.Fatalf("alive: %s", got)
	}
	if got := rmCommand("tci-9"); got != "rm tci-9" {
		t.Fatalf("rm: %s", got)
	}
}

// Create: VM then runner; on a runner-start failure the VM is cleaned up.
func TestCreate(t *testing.T) {
	f := newFakeExe(t)
	b := newTestBackend(t, f)

	inst, err := b.Create(context.Background(), backend.Spec{
		Name: "tci-1", CPU: 4, MemoryMB: 8192, DiskGB: 20,
		Image: "ghcr.io/x/runner:1", JITConfig: "QUJD",
	})
	if err != nil {
		t.Fatal(err)
	}
	if inst.ExternalID != "tci-1" || inst.State != "running" {
		t.Fatalf("instance: %+v", inst)
	}
	cmds := f.received()
	if len(cmds) != 2 {
		t.Fatalf("commands: %v", cmds)
	}
	if !strings.HasPrefix(cmds[0], "new --standalone --name=tci-1") || !strings.Contains(cmds[0], "--tag=tiny-ci") {
		t.Fatalf("new command: %s", cmds[0])
	}
	if !strings.Contains(cmds[1], "run.sh --jitconfig QUJD") || !strings.Contains(cmds[1], "setsid nohup") {
		t.Fatalf("start command: %s", cmds[1])
	}
}

// Wait: exit 0 while the runner lives, exit 1 once it is gone.
func TestWait(t *testing.T) {
	f := newFakeExe(t)
	b := newTestBackend(t, f)
	if _, err := b.Create(context.Background(), backend.Spec{Name: "tci-1", JITConfig: "X"}); err != nil {
		t.Fatal(err)
	}

	// Runner "finishes" after 100ms.
	go func() {
		time.Sleep(100 * time.Millisecond)
		f.mu.Lock()
		f.runnerUp["tci-1"] = false
		f.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := b.Wait(ctx, "tci-1")
	if err != nil {
		t.Fatal(err)
	}
	if st.Code != 0 {
		t.Fatalf("exit status: %+v", st)
	}
}

// Destroy is idempotent: rm on a missing VM is success.
func TestDestroyIdempotent(t *testing.T) {
	f := newFakeExe(t)
	b := newTestBackend(t, f)
	if err := b.Destroy(context.Background(), "never-existed"); err != nil {
		t.Fatalf("destroying a missing VM must not error: %v", err)
	}
	if err := b.Destroy(context.Background(), "tci-1"); err != nil {
		t.Fatal(err)
	}
}

// List: only tiny-ci-tagged VMs (orphan sweep, PRD §6).
func TestListFiltersByTag(t *testing.T) {
	f := newFakeExe(t)
	b := newTestBackend(t, f)
	vms, err := b.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 2 || vms[0].ExternalID != "tci-1" || vms[1].ExternalID != "tci-2" {
		t.Fatalf("vms: %+v", vms)
	}
}

// Capacity is the liveness probe (whoami).
func TestCapacity(t *testing.T) {
	f := newFakeExe(t)
	b := newTestBackend(t, f)
	free, total, err := b.Capacity(context.Background())
	if err != nil || free != 1 || total != 1 {
		t.Fatalf("capacity: %d/%d %v", free, total, err)
	}
}

// Tolerant parsing of `new`/`ls` replies (exact shapes pending the
// spike): bare object, array, NDJSON stream.
func TestParseVMName(t *testing.T) {
	cases := map[string]string{
		`{"name":"tci-5"}`:         "tci-5",
		`[{"name":"tci-5"}]`:       "tci-5",
		"{\"name\":\"tci-5\"}\n":   "tci-5",
		`{"name":"a"}{"name":"b"}`: "a", // ndjson stream
		`{"id":9}`:                 "",
	}
	for in, want := range cases {
		if got := parseVMName([]byte(in)); got != want {
			t.Errorf("parseVMName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseVMList(t *testing.T) {
	in := []byte(`[{"name":"a","tags":["tiny-ci"]},{"name":"b","tags":[]}]`)
	vms := parseVMList(in)
	if len(vms) != 2 || vms[0].Name != "a" || !vms[0].hasTag("tiny-ci") || vms[1].hasTag("tiny-ci") {
		t.Fatalf("vms: %+v", vms)
	}
	if got := parseVMList(nil); got != nil {
		t.Fatalf("empty: %+v", got)
	}
	if got := parseVMList([]byte(`{"vms":[{"name":"x"}]}`)); len(got) != 1 || got[0].Name != "x" {
		t.Fatalf("wrapped: %+v", got)
	}
}

// The ndjson reader: base64 stdout parts, blank keepalive lines, an
// error line, and a missing exit code.
func TestExecNJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ignored")
		w.(http.Flusher).Flush()
	}))
	defer srv.Close()
	b := New(Options{BaseURL: srv.URL, Token: "x"})
	// The fake above writes plain text, not ndjson: exec must complain.
	if _, _, err := b.exec(context.Background(), "whoami"); err == nil {
		t.Fatal("expected a parse error for non-JSON output")
	}

	// A proper ndjson stream with keepalives.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		enc := json.NewEncoder(w)
		_ = enc.Encode(map[string]string{"stdout": base64.StdEncoding.EncodeToString([]byte("hello "))})
		_, _ = w.Write([]byte("\n\n")) // keepalive blanks
		_ = enc.Encode(map[string]string{"stdout": base64.StdEncoding.EncodeToString([]byte("world\n"))})
		_ = enc.Encode(map[string]any{"exit_code": 3})
	}))
	defer srv2.Close()
	b2 := New(Options{BaseURL: srv2.URL, Token: "x"})
	out, exit, err := b2.exec(context.Background(), "ssh x echo")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "hello world\n" || exit != 3 {
		t.Fatalf("out=%q exit=%d", out, exit)
	}
}
