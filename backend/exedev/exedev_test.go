package exedev

import (
	"context"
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

type fakeExe struct {
	*httptest.Server
	mu       sync.Mutex
	commands []string
	handler  func(string, http.ResponseWriter, *http.Request)
}

func newFake(t *testing.T, handler func(string, http.ResponseWriter, *http.Request)) *fakeExe {
	t.Helper()
	f := &fakeExe{handler: handler}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/exec" || r.Header.Get("Authorization") != "Bearer exe1.test" {
			t.Error("wrong HTTP request")
			http.Error(w, "bad request", 400)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		cmd := string(raw)
		f.mu.Lock()
		f.commands = append(f.commands, cmd)
		f.mu.Unlock()
		if strings.HasPrefix(cmd, "ssh ") {
			if r.Header.Get("Accept") != "application/x-ndjson" {
				t.Errorf("SSH Accept = %q", r.Header.Get("Accept"))
			}
		} else if r.Header.Get("Accept") == "application/x-ndjson" {
			t.Errorf("non-SSH negotiated NDJSON: %s", cmd)
		}
		f.handler(cmd, w, r)
	}))
	t.Cleanup(f.Close)
	return f
}
func (f *fakeExe) received() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...)
}
func testBackend(f *fakeExe) *Backend {
	b := New(Options{Token: "exe1.test", BaseURL: f.URL})
	b.pollEvery = 5 * time.Millisecond
	return b
}
func send(w http.ResponseWriter, s string) { _, _ = fmt.Fprint(w, s) }

func TestCommands(t *testing.T) {
	want := "new --name=tci-7 --tag=tiny-ci --cpu=4 --memory=8192MB --disk=20GB --image=ghcr.io/x/runner:1"
	if got := newVMCommand("tci-7", 4, 8192, 20, "ghcr.io/x/runner:1"); got != want {
		t.Fatalf("got %s", got)
	}
	if got := cpVMCommand("tci-base", "tci-7", 4, 8192); got != "cp tci-base tci-7 --cpu=4 --memory=8192MB --tag=tiny-ci" {
		t.Fatalf("got %s", got)
	}
	if got := startRunnerCommand("tci-7", "QUJD"); !strings.Contains(got, "setsid nohup") || !strings.Contains(got, ">/tmp/tiny-ci-runner.log") {
		t.Fatal(got)
	}
	// Fully detached: an inherited stdin kept exe.dev's stream open for the
	// runner's whole life.
	if got := startRunnerCommand("tci-7", "QUJD"); !strings.Contains(got, "</dev/null") {
		t.Fatalf("runner stdin must come from /dev/null: %s", got)
	}
}

// A start request whose stream never ends (the runner holding it open)
// must not make Create destroy a VM whose runner is up and maybe running a
// job: it checks the runner instead. This was the "killed ten minutes into
// the job" failure, reported as "reading SSH stream: context deadline exceeded".
func TestCreateKeepsVMWhenStartStreamHangs(t *testing.T) {
	f := newFake(t, func(cmd string, w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(cmd, "new "):
			send(w, `{"vm_name":"tci-1"}`)
		case cmd == "ls tci-1":
			send(w, `{"vms":[{"vm_name":"tci-1","status":"running","tags":["tiny-ci"]}]}`)
		case strings.Contains(cmd, "run.sh --jitconfig"):
			send(w, "{\"stdout\":\"c3RhcnRlZAo=\"}\n") // "started", then no exit event
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case strings.Contains(cmd, "pgrep -f run.sh"):
			send(w, "{\"stdout\":\"NDIK\"}\n{\"exit_code\":0}\n")
		case strings.HasPrefix(cmd, "rm "):
			t.Error("Create destroyed a VM whose runner is alive")
			send(w, `{"vm_name":"tci-1"}`)
		default:
			http.Error(w, "unknown", 422)
		}
	})
	b := testBackend(f)
	b.startTimeout = 100 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		_, err := b.Create(context.Background(), backend.Spec{Name: "tci-1", JITConfig: "QUJD", Image: "ubuntu:22.04"})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("create: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Create waited on the start stream instead of checking the runner")
	}
}
func TestOrdinaryJSONAndLifecycle(t *testing.T) {
	f := newFake(t, func(cmd string, w http.ResponseWriter, r *http.Request) {
		switch {
		case cmd == "whoami":
			send(w, `{"email":"test@example.com"}`)
		case strings.HasPrefix(cmd, "new "):
			send(w, `{"vm_name":"tci-1","ssh_dest":"tci-1.exe.xyz"}`)
		case strings.HasPrefix(cmd, "ssh "):
			send(w, "{\"stdout\":\"c3RhcnRlZAo=\"}\n{\"exit_code\":0}\n")
		case cmd == "ls --json":
			send(w, `{"vms":[{"vm_name":"tci-1","status":"running","tags":["tiny-ci"]},{"vm_name":"other"}]}`)
		case cmd == "ls tci-1": // Create's "has the VM materialized?" check
			send(w, `{"vms":[{"vm_name":"tci-1","status":"running","tags":["tiny-ci"]}]}`)
		case cmd == "rm tci-1":
			send(w, `{"vm_name":"tci-1"}`)
		default:
			http.Error(w, "unknown", 422)
		}
	})
	b := testBackend(f)
	if free, total, err := b.Capacity(context.Background()); err != nil || free != 1 || total != 1 {
		t.Fatalf("capacity %d %d %v", free, total, err)
	}
	inst, err := b.Create(context.Background(), backend.Spec{Name: "tci-1", JITConfig: "QUJD", Image: "ubuntu:22.04"})
	if err != nil || inst.ExternalID != "tci-1" {
		t.Fatalf("create %+v %v", inst, err)
	}
	list, err := b.List(context.Background())
	if err != nil || len(list) != 1 || list[0].ExternalID != "tci-1" {
		t.Fatalf("list %+v %v", list, err)
	}
	if err := b.Destroy(context.Background(), "tci-1"); err != nil {
		t.Fatal(err)
	}
}
func TestSSHStream(t *testing.T) {
	tests := []struct {
		name, body string
		exit       int
		out        string
		bad        bool
	}{
		{"success", "{\"stdout\":\"aGVsbG8g\"}\n\n{\"stderr\":\"b29wcw==\"}\n{\"stdout\":\"d29ybGQK\"}\n{\"exit_code\":3}\n", 3, "hello world\n", false},
		{"missing terminal", "{\"stdout\":\"eA==\"}\n", 0, "", true},
		{"error", "{\"error\":\"connection lost\"}\n", 0, "", true},
		{"bad stdout", "{\"stdout\":\"!\"}\n{\"exit_code\":0}\n", 0, "", true},
		{"bad stderr", "{\"stderr\":\"!\"}\n{\"exit_code\":0}\n", 0, "", true},
		{"malformed", "{\"stdout\":\"eA==\"\n", 0, "", true},
		{"unknown", "{\"other\":1}\n{\"exit_code\":0}\n", 0, "", true},
		{"after exit", "{\"exit_code\":0}\n{\"stdout\":\"eA==\"}\n", 0, "", true},
		{"ambiguous record", "{\"stdout\":\"eA==\",\"exit_code\":0}\n", 0, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, func(_ string, w http.ResponseWriter, _ *http.Request) { send(w, tt.body) })
			out, exit, err := testBackend(f).exec(context.Background(), "ssh tci-1 echo hi")
			if tt.bad {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil || string(out) != tt.out || exit != tt.exit {
				t.Fatalf("out %q exit %d err %v", out, exit, err)
			}
		})
	}
}
func TestInvalidOrdinaryJSONAndList(t *testing.T) {
	for _, body := range []string{"not JSON", `{}`, `{"vms":null}`, `{"vms":[{"name":"tci-1"}]}`, `{"vms":"oops"}`} {
		t.Run(body, func(t *testing.T) {
			f := newFake(t, func(_ string, w http.ResponseWriter, _ *http.Request) { send(w, body) })
			if _, err := testBackend(f).List(context.Background()); err == nil {
				t.Fatal("expected invalid list error")
			}
		})
	}
	f := newFake(t, func(_ string, w http.ResponseWriter, _ *http.Request) { send(w, `{"vms":[]}`) })
	if list, err := testBackend(f).List(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("list %v %v", list, err)
	}
}
func TestCreateNeverCleansUnconfirmedName(t *testing.T) {
	for _, body := range []string{`{"vm_name":"other"}`, `{"name":"tci-1"}`, `{}`, "bad"} {
		t.Run(body, func(t *testing.T) {
			f := newFake(t, func(_ string, w http.ResponseWriter, _ *http.Request) { send(w, body) })
			_, err := testBackend(f).Create(context.Background(), backend.Spec{Name: "tci-1", JITConfig: "QUJD"})
			if err == nil {
				t.Fatal("expected error")
			}
			if cmds := f.received(); len(cmds) != 1 || !strings.HasPrefix(cmds[0], "new ") {
				t.Fatalf("commands %v", cmds)
			}
		})
	}
	f := newFake(t, func(_ string, w http.ResponseWriter, _ *http.Request) { http.Error(w, "already exists", 422) })
	if _, err := testBackend(f).Create(context.Background(), backend.Spec{Name: "tci-1", JITConfig: "QUJD"}); err == nil || len(f.received()) != 1 {
		t.Fatalf("err=%v cmds=%v", err, f.received())
	}
}
func TestCreateCleanupUsesFreshContextAndSurfacesFailure(t *testing.T) {
	for _, cleanupFails := range []bool{false, true} {
		t.Run(fmt.Sprint(cleanupFails), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := newFake(t, func(cmd string, w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(cmd, "new "):
					send(w, `{"vm_name":"tci-1"}`)
				case strings.HasPrefix(cmd, "ssh "):
					cancel()
					send(w, "{\"exit_code\":1}\n")
				case cmd == "rm tci-1":
					if cleanupFails {
						http.Error(w, "denied", 403)
					} else {
						send(w, `{}`)
					}
				case cmd == "ls --json":
					send(w, `{"vms":[{"vm_name":"tci-1","tags":["tiny-ci"]}]}`)
				}
			})
			_, err := testBackend(f).Create(ctx, backend.Spec{Name: "tci-1", JITConfig: "QUJD"})
			if err == nil {
				t.Fatal("expected error")
			}
			if cleanupFails && !strings.Contains(err.Error(), "cleanup of tci-1 failed") {
				t.Fatal(err)
			}
			cmds := strings.Join(f.received(), "|")
			if !strings.Contains(cmds, "rm tci-1") {
				t.Fatal(cmds)
			}
		})
	}
}
func TestDestroyRequiresConfirmedAbsence(t *testing.T) {
	for _, tc := range []struct {
		list    string
		wantErr bool
	}{{`{"vms":[]}`, false}, {`{"vms":[{"vm_name":"tci-1"}]}`, true}, {`{}`, true}} {
		t.Run(tc.list, func(t *testing.T) {
			f := newFake(t, func(cmd string, w http.ResponseWriter, _ *http.Request) {
				if strings.HasPrefix(cmd, "rm ") {
					http.Error(w, "error", 422)
				} else {
					send(w, tc.list)
				}
			})
			err := testBackend(f).Destroy(context.Background(), "tci-1")
			if (err != nil) != tc.wantErr {
				t.Fatalf("error %v", err)
			}
		})
	}
}
func TestWaitDoesNotConflateListSuccessWithAbsence(t *testing.T) {
	for _, tc := range []struct {
		list    string
		wantErr bool
	}{{`{"vms":[]}`, false}, {`{"vms":[{"vm_name":"tci-1"}]}`, true}, {`{}`, true}} {
		t.Run(tc.list, func(t *testing.T) {
			f := newFake(t, func(cmd string, w http.ResponseWriter, _ *http.Request) {
				if strings.HasPrefix(cmd, "ssh ") {
					http.Error(w, "temporary", 500)
				} else {
					send(w, tc.list)
				}
			})
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			_, err := testBackend(f).Wait(ctx, "tci-1")
			if (err != nil) != tc.wantErr {
				t.Fatalf("error %v", err)
			}
		})
	}
}
func TestInputValidationPreventsCommandInjection(t *testing.T) {
	f := newFake(t, func(_ string, w http.ResponseWriter, _ *http.Request) { send(w, `{}`) })
	b := testBackend(f)
	for _, spec := range []backend.Spec{{Name: "x;rm y", JITConfig: "QUJD"}, {Name: "tci-1", JITConfig: "$(oops)"}, {Name: "tci-1", Image: "image --flag", JITConfig: "QUJD"}} {
		if _, err := b.Create(context.Background(), spec); err == nil {
			t.Fatalf("accepted %+v", spec)
		}
	}
	if err := b.Destroy(context.Background(), "x;rm y"); err == nil {
		t.Fatal("accepted unsafe name")
	}
	if len(f.received()) != 0 {
		t.Fatal(f.received())
	}
}
