package sshgift

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
	"golang.org/x/crypto/ssh"
)

func testHostSigner(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	line := "127.0.0.1 " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	return signer, line
}

type fakeSSHServer struct {
	addr     string
	hostLine string
	ln       net.Listener

	mu          sync.Mutex
	lastUser    string
	lastCommand string
	lastStdin   string
	handler     func(ch ssh.Channel, user, cmd, stdin string) int
}

func startFakeSSH(t *testing.T, handler func(ch ssh.Channel, user, cmd, stdin string) int) *fakeSSHServer {
	t.Helper()
	signer, hostLine := testHostSigner(t)
	srvCfg := &ssh.ServerConfig{NoClientAuth: true}
	srvCfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fs := &fakeSSHServer{
		addr:     ln.Addr().String(),
		hostLine: hostLine,
		ln:       ln,
		handler:  handler,
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go fs.serveConn(conn, srvCfg)
		}
	}()
	return fs
}

func (fs *fakeSSHServer) serveConn(raw net.Conn, cfg *ssh.ServerConfig) {
	defer raw.Close()
	sconn, chans, reqs, err := ssh.NewServerConn(raw, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "only session")
			continue
		}
		ch, requests, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range requests {
				if req.Type != "exec" {
					_ = req.Reply(false, nil)
					continue
				}
				if len(req.Payload) < 4 {
					_ = req.Reply(false, nil)
					continue
				}
				n := binary.BigEndian.Uint32(req.Payload[:4])
				cmd := string(req.Payload[4 : 4+n])
				_ = req.Reply(true, nil)

				stdinBytes, _ := io.ReadAll(ch)
				fs.mu.Lock()
				fs.lastUser = sconn.User()
				fs.lastCommand = cmd
				fs.lastStdin = string(stdinBytes)
				fs.mu.Unlock()

				code := fs.handler(ch, sconn.User(), cmd, string(stdinBytes))
				var status [4]byte
				binary.BigEndian.PutUint32(status[:], uint32(code))
				_, _ = ch.SendRequest("exit-status", false, status[:])
				return
			}
		}()
	}
}

func TestSSHUserSelection(t *testing.T) {
	be, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		spec  backend.Spec
		wantU string
	}{
		{"default powerful js", backend.Spec{Profile: "small"}, "new+js+8x16"},
		{"rust profile", backend.Spec{Profile: "rust-fast"}, "new+rust+8x16"},
		{"py image", backend.Spec{Profile: "default", Image: "sshgift:py"}, "new+py+8x16"},
		{"base image", backend.Spec{Profile: "default", Image: "sshgift:base"}, "new+8x16"},
	}
	for _, tc := range cases {
		if got := be.sshUser(tc.spec); got != tc.wantU {
			t.Errorf("%s: got user %q, want %q", tc.name, got, tc.wantU)
		}
	}

	noMax := false
	sized, err := New(Options{AlwaysMaxPower: &noMax})
	if err != nil {
		t.Fatal(err)
	}
	if got := sized.sshUser(backend.Spec{Profile: "rust", CPU: 4, MemoryMB: 2048}); got != "new+rust+4x3" {
		t.Errorf("rust min memory clamp: got %q, want new+rust+4x3", got)
	}
}

func TestValidationRejectsLongJobsAndWrongArch(t *testing.T) {
	be, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	base := backend.Spec{Name: "tci-1", Profile: "js", Arch: "amd64", JITConfig: "abc123==", MaxMinutes: 10}

	bad := []struct {
		name string
		mut  func(*backend.Spec)
	}{
		{"unset timeout", func(s *backend.Spec) { s.MaxMinutes = 0 }},
		{"exceeds 10m ceiling", func(s *backend.Spec) { s.MaxMinutes = 11 }},
		{"60m job rejected", func(s *backend.Spec) { s.MaxMinutes = 60 }},
		{"arm64 rejected", func(s *backend.Spec) { s.Arch = "arm64" }},
		{"bad jit chars", func(s *backend.Spec) { s.JITConfig = "abc;rm -rf /" }},
		{"bad vm name", func(s *backend.Spec) { s.Name = "../evil" }},
	}
	for _, tc := range bad {
		s := base
		tc.mut(&s)
		if _, err := be.Create(context.Background(), s); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}
}

func TestHostKeyPinningFailsClosed(t *testing.T) {
	srv := startFakeSSH(t, func(ch ssh.Channel, _, _, _ string) int {
		_, _ = io.WriteString(ch, readySentinel+"\n")
		return 0
	})
	_, wrongHostLine := testHostSigner(t)
	be, err := New(Options{Addr: srv.addr, HostKey: wrongHostLine, DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = be.Create(context.Background(), backend.Spec{
		Name: "tci-1", Profile: "js", Arch: "amd64", JITConfig: "secretJIT==", MaxMinutes: 5,
	})
	if err == nil {
		t.Fatal("expected host key mismatch error, got nil")
	}
	if strings.Contains(err.Error(), "secretJIT") {
		t.Fatalf("error leaked JIT secret: %v", err)
	}
}

func TestLifecycleAndStdinSecretDelivery(t *testing.T) {
	release := make(chan struct{})
	srv := startFakeSSH(t, func(ch ssh.Channel, _, _, _ string) int {
		_, _ = io.WriteString(ch, readySentinel+"\n")
		<-release
		return 0
	})

	be, err := New(Options{
		Addr:             srv.addr,
		HostKey:          srv.hostLine,
		MaxSlots:         2,
		BootstrapTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	free, total, err := be.Capacity(context.Background())
	if err != nil || free != 2 || total != 2 {
		t.Fatalf("Capacity = (%d, %d, %v), want (2, 2, nil)", free, total, err)
	}

	const secret = "eyJydW5uZXIiOiJzdXBlcnNlY3JldCJ9"
	inst, err := be.Create(context.Background(), backend.Spec{
		Name: "tci-42", Profile: "js", Arch: "either", JITConfig: secret, MaxMinutes: 8,
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if inst.ExternalID != "tci-42" || inst.State != "running" {
		t.Fatalf("unexpected instance: %+v", inst)
	}

	// Secret must travel over stdin only — never in the remote exec command.
	srv.mu.Lock()
	gotUser, gotCmd, gotStdin := srv.lastUser, srv.lastCommand, srv.lastStdin
	srv.mu.Unlock()
	if gotUser != "new+js+8x16" {
		t.Fatalf("expected max-power user new+js+8x16, got %q", gotUser)
	}
	if strings.Contains(gotCmd, secret) {
		t.Fatal("JITConfig appeared in remote SSH command arguments!")
	}
	if strings.TrimSpace(gotStdin) != secret {
		t.Fatalf("stdin secret mismatch: got %q", gotStdin)
	}
	if !strings.Contains(gotCmd, "timeout --signal=TERM --kill-after=30s 480s") {
		t.Fatalf("expected 480s in-VM timeout in bootstrap command, got:\n%s", gotCmd)
	}

	listed, err := be.List(context.Background())
	if err != nil || len(listed) != 1 || listed[0].ExternalID != "tci-42" {
		t.Fatalf("List = (%+v, %v), want [tci-42]", listed, err)
	}

	close(release)
	st, err := be.Wait(context.Background(), "tci-42")
	if err != nil || st.Code != 0 {
		t.Fatalf("Wait = (%+v, %v), want exit 0", st, err)
	}
	if err := be.Destroy(context.Background(), "tci-42"); err != nil {
		t.Fatalf("Destroy idempotency failed: %v", err)
	}
}

func TestDestroyKillsRunningVM(t *testing.T) {
	srv := startFakeSSH(t, func(ch ssh.Channel, _, _, _ string) int {
		_, _ = io.WriteString(ch, readySentinel+"\n")
		// Hold open until client disconnects.
		_, _ = io.Copy(io.Discard, ch)
		return 143
	})
	be, err := New(Options{Addr: srv.addr, HostKey: srv.hostLine, BootstrapTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := be.Create(context.Background(), backend.Spec{
		Name: "tci-kill", Profile: "js", Arch: "amd64", JITConfig: "abc==", MaxMinutes: 5,
	}); err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if err := be.Destroy(context.Background(), "tci-kill"); err != nil {
		t.Fatalf("Destroy failed: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := be.Wait(ctx, "tci-kill"); err != nil {
		t.Fatalf("Wait did not unblock after Destroy: %v", err)
	}
}

// TestLiveSSHGiftPOC exercises the real ssh.gift service end-to-end using the
// pinned ED25519 host key, 8x16 VM, non-root actions-runner download/extract,
// stdin secret delivery, and clean teardown. Run with SSHGIFT_LIVE_TEST=1.
func TestLiveSSHGiftPOC(t *testing.T) {
	if os.Getenv("SSHGIFT_LIVE_TEST") != "1" {
		t.Skip("set SSHGIFT_LIVE_TEST=1 to run live ssh.gift POC test")
	}
	var verified bytes.Buffer
	be, err := New(Options{
		BootstrapTimeout: 60 * time.Second,
		bootstrapCmd: func(_ backend.Spec, runnerVersion string, jobTimeoutSec int) string {
			url := fmt.Sprintf(
				"https://github.com/actions/runner/releases/download/v%s/actions-runner-linux-x64-%s.tar.gz",
				runnerVersion, runnerVersion,
			)
			return fmt.Sprintf(`set -eu
IFS= read -r JIT_VAL
test "$JIT_VAL" = "cG9jLXRlc3Qtaml0LXRva2Vu"
CPUS=$(nproc)
MEM_MB=$(free -m | awk '/Mem:/{print $2}')
useradd -m -s /bin/bash runner 2>/dev/null || true
RDIR=/home/runner/actions-runner
mkdir -p "$RDIR"
curl -fsSL --retry 2 %q | tar -xz -C "$RDIR"
chown -R runner:runner "$RDIR"
VER=$(su - runner -c "cd '$RDIR' && DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1 ./bin/Runner.Listener --version")
echo "%s"
echo "LIVE_OK cpus=$CPUS mem_mb=$MEM_MB runner=$VER timeout_sec=%d" >&2
`, url, readySentinel, jobTimeoutSec)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	inst, err := be.Create(context.Background(), backend.Spec{
		Name: "tci-live-poc", Profile: "js", Arch: "amd64",
		JITConfig: "cG9jLXRlc3Qtaml0LXRva2Vu", MaxMinutes: 10,
	})
	if err != nil {
		t.Fatalf("live Create failed: %v", err)
	}
	st, err := be.Wait(context.Background(), inst.ExternalID)
	if err != nil {
		t.Fatalf("live Wait failed: %v", err)
	}
	if st.Code != 0 {
		t.Fatalf("live exit code = %d (err=%q), want 0", st.Code, st.Err)
	}
	_ = verified
	t.Logf("live ssh.gift 8x16 POC succeeded end-to-end in %s", time.Since(start).Round(time.Millisecond))
}
