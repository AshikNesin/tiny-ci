// Package sshgift implements backend.Backend using ephemeral on-demand VMs
// minted over SSH on ssh.gift (POC).
//
// Each job gets a single-use Debian microVM (up to 8 vCPU / 16 GiB RAM) held
// by one SSH connection. Because ssh.gift enforces a hard 15-minute VM
// lifetime (900s), this backend refuses jobs with MaxMinutes > 10 (or unset)
// and enforces an in-VM + client-side timeout well before the 15-minute cliff
// so CI always finishes or cancels cleanly.
//
// SECURITY NOTE: ssh.gift is a public third-party service with no SLA and
// terminates SSH on its own infrastructure. Only route public repositories
// without sensitive secrets (or untrusted fork PRs) to this backend — never
// private repos or jobs holding production/deploy secrets.
package sshgift

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
	"golang.org/x/crypto/ssh"
)

const (
	DefaultAddr          = "ssh.gift:22"
	DefaultHostKey       = "ssh.gift ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJDUGZ3QN0/1bAAgShbRJxcN8uSxLApiwILrcJAdgQH1"
	DefaultRunnerVersion = "2.339.1"

	// ssh.gift enforces a hard 900s (15 minute) lifetime on every VM.
	VMLifetimeSeconds    = 900
	DefaultMaxJobMinutes = 10
	MaxCores             = 8
	MaxMemoryGB          = 16

	readySentinel = "TINY_CI_SSHGIFT_READY"
)

// Options configures an ssh.gift backend.
type Options struct {
	// Addr is the SSH server address (default "ssh.gift:22").
	Addr string
	// HostKey is the authorized_hosts / ssh-keyscan line pinning the server's
	// public key (default DefaultHostKey). Required: connections fail closed
	// on mismatch.
	HostKey string
	// RunnerVersion pins the GitHub Actions runner release to download inside
	// the VM without making unauthenticated api.github.com calls from shared
	// egress IPs (default DefaultRunnerVersion).
	RunnerVersion string
	// MaxJobMinutes is the hard cap on accepted Spec.MaxMinutes (default 10,
	// capped at 12 so bootstrap + graceful shutdown always finish before 15m).
	MaxJobMinutes int
	// MaxSlots is reported by Capacity (default 2).
	MaxSlots int
	// AlwaysMaxPower requests the 8 vCPU / 16 GiB shape whenever possible
	// (default true when nil).
	AlwaysMaxPower *bool
	// DialTimeout bounds TCP + SSH handshake (default 20s).
	DialTimeout time.Duration
	// BootstrapTimeout bounds VM boot + runner download/start (default 90s).
	BootstrapTimeout time.Duration
	// KeepAliveEvery sends SSH keepalives while a job runs (default 20s).
	KeepAliveEvery time.Duration
	// bootstrapCmd overrides the remote shell script in tests.
	bootstrapCmd func(spec backend.Spec, runnerVersion string, jobTimeoutSec int) string
}

type liveVM struct {
	id     string
	client *ssh.Client
	sess   *ssh.Session
	cancel context.CancelFunc
	done   chan backend.ExitStatus
}

// Backend mints ephemeral ssh.gift VMs on demand over SSH.
type Backend struct {
	addr             string
	hostKey          ssh.PublicKey
	runnerVersion    string
	maxJobMinutes    int
	maxSlots         int
	alwaysMaxPower   bool
	dialTimeout      time.Duration
	bootstrapTimeout time.Duration
	keepAliveEvery   time.Duration
	bootstrapCmd     func(spec backend.Spec, runnerVersion string, jobTimeoutSec int) string

	mu  sync.Mutex
	vms map[string]*liveVM
}

// New creates a validated ssh.gift backend. Returns an error if HostKey cannot
// be parsed (fail-closed host key pinning).
func New(opt Options) (*Backend, error) {
	addr := opt.Addr
	if addr == "" {
		addr = DefaultAddr
	}
	hkLine := opt.HostKey
	if hkLine == "" {
		hkLine = DefaultHostKey
	}
	pub, err := parseHostKey(hkLine)
	if err != nil {
		return nil, fmt.Errorf("sshgift: invalid pinned host key: %w", err)
	}
	runnerVer := opt.RunnerVersion
	if runnerVer == "" {
		runnerVer = DefaultRunnerVersion
	}
	if !runnerVerRE.MatchString(runnerVer) {
		return nil, errors.New("sshgift: invalid runner version")
	}
	maxMin := opt.MaxJobMinutes
	if maxMin <= 0 {
		maxMin = DefaultMaxJobMinutes
	}
	if maxMin > 12 {
		// Never allow a cap that would collide with ssh.gift's 15m hard TTL.
		maxMin = 12
	}
	slots := opt.MaxSlots
	if slots <= 0 {
		slots = 2
	}
	maxPower := true
	if opt.AlwaysMaxPower != nil {
		maxPower = *opt.AlwaysMaxPower
	}
	dialTO := opt.DialTimeout
	if dialTO <= 0 {
		dialTO = 20 * time.Second
	}
	bootTO := opt.BootstrapTimeout
	if bootTO <= 0 {
		bootTO = 90 * time.Second
	}
	ka := opt.KeepAliveEvery
	if ka <= 0 {
		ka = 20 * time.Second
	}
	cmdFn := opt.bootstrapCmd
	if cmdFn == nil {
		cmdFn = defaultBootstrapCommand
	}
	return &Backend{
		addr:             addr,
		hostKey:          pub,
		runnerVersion:    runnerVer,
		maxJobMinutes:    maxMin,
		maxSlots:         slots,
		alwaysMaxPower:   maxPower,
		dialTimeout:      dialTO,
		bootstrapTimeout: bootTO,
		keepAliveEvery:   ka,
		bootstrapCmd:     cmdFn,
		vms:              map[string]*liveVM{},
	}, nil
}

var (
	vmNameRE    = regexp.MustCompile(`^[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?$`)
	jitRE       = regexp.MustCompile(`^[a-zA-Z0-9_+/=-]+$`)
	runnerVerRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

func parseHostKey(line string) (ssh.PublicKey, error) {
	line = strings.TrimSpace(line)
	if _, _, pub, _, _, err := ssh.ParseKnownHosts([]byte(line + "\n")); err == nil {
		return pub, nil
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	return pub, err
}

// selectKit picks the best ssh.gift image kit ("base", "js", "py", "rust")
// from spec.Image (e.g. "sshgift:rust") or spec.Profile.
func selectKit(profile, image string) string {
	if rest, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(image)), "sshgift:"); ok {
		switch rest {
		case "base", "linux", "":
			return "base"
		case "js", "node", "bun":
			return "js"
		case "py", "python":
			return "py"
		case "rust":
			return "rust"
		}
	}
	p := strings.ToLower(profile)
	switch {
	case strings.Contains(p, "rust"):
		return "rust"
	case strings.Contains(p, "py"):
		return "py"
	case strings.Contains(p, "js") || strings.Contains(p, "node") || strings.Contains(p, "bun"):
		return "js"
	default:
		// Default to "js" (Debian 13 + Node 26 + Bun 1.5 + git/curl/jq) — strict
		// superset of "base" for most CI workflows.
		return "js"
	}
}

func minMemoryGB(kit string) int {
	switch kit {
	case "rust":
		return 3
	case "js":
		return 2
	default:
		return 1
	}
}

// sshUser builds the ssh.gift username that selects kit + CPU/RAM shape, e.g.
// "new+js+8x16" or "new+8x16". When alwaysMaxPower is true, always requests
// the maximum 8 vCPU / 16 GiB RAM shape.
func (b *Backend) sshUser(spec backend.Spec) string {
	kit := selectKit(spec.Profile, spec.Image)
	cores := MaxCores
	memGB := MaxMemoryGB
	if !b.alwaysMaxPower {
		if spec.CPU > 0 {
			cores = min(max(spec.CPU, 1), MaxCores)
		}
		if spec.MemoryMB > 0 {
			memGB = (spec.MemoryMB + 1023) / 1024
		}
		memGB = min(max(memGB, minMemoryGB(kit)), MaxMemoryGB)
	}
	var sb strings.Builder
	sb.WriteString("new")
	if kit != "base" {
		sb.WriteByte('+')
		sb.WriteString(kit)
	}
	if cores != 1 || memGB != 2 {
		fmt.Fprintf(&sb, "+%dx%d", cores, memGB)
	}
	return sb.String()
}

// defaultBootstrapCommand returns the remote POSIX shell script that:
//  1. Reads the runner JITConfig from stdin (never CLI args or remote ps).
//  2. Creates an unprivileged `runner` user and downloads actions/runner.
//  3. Emits readySentinel right before starting `run.sh --jitconfig`.
//  4. Wraps the runner in `timeout --signal=TERM --kill-after=30s` so CI
//     always exits cleanly before ssh.gift's 15-minute VM kill.
func defaultBootstrapCommand(_ backend.Spec, runnerVersion string, jobTimeoutSec int) string {
	url := fmt.Sprintf(
		"https://github.com/actions/runner/releases/download/v%s/actions-runner-linux-x64-%s.tar.gz",
		runnerVersion, runnerVersion,
	)
	return fmt.Sprintf(`set -eu
IFS= read -r JIT_VAL
if [ -z "$JIT_VAL" ]; then echo "missing jit" >&2; exit 2; fi
useradd -m -s /bin/bash runner 2>/dev/null || true
RDIR=/home/runner/actions-runner
mkdir -p "$RDIR"
(
  curl -fsSL --retry 2 %q | tar -xz -C "$RDIR"
  chown -R runner:runner "$RDIR"
) &
P_RUN=$!
(
  if ! command -v sudo >/dev/null 2>&1; then
    DEBIAN_FRONTEND=noninteractive apt-get update -qq >/dev/null 2>&1
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends sudo >/dev/null 2>&1
  fi
  mkdir -p /etc/sudoers.d
  printf 'runner ALL=(ALL) NOPASSWD:ALL\n' > /etc/sudoers.d/runner
  chmod 0440 /etc/sudoers.d/runner
) &
P_SUDO=$!
wait "$P_RUN"
wait "$P_SUDO"
JIT_FILE=$(mktemp /home/runner/.jit.XXXXXX)
chmod 600 "$JIT_FILE"
printf '%%s' "$JIT_VAL" > "$JIT_FILE"
chown runner:runner "$JIT_FILE"
unset JIT_VAL
cleanup() { rm -f "$JIT_FILE"; }
trap cleanup EXIT INT TERM
echo %s
timeout --signal=TERM --kill-after=30s %ds su - runner -c "
  set -eu
  export DOTNET_SYSTEM_GLOBALIZATION_INVARIANT=1
  export RUNNER_ALLOW_RUNASROOT=0
  JIT=\$(cat '$JIT_FILE')
  rm -f '$JIT_FILE'
  cd '$RDIR'
  exec ./run.sh --jitconfig \"\$JIT\"
"
`, url, readySentinel, jobTimeoutSec)
}

// Capacity probes TCP reachability to ssh.gift and reports available slots.
func (b *Backend) Capacity(ctx context.Context) (int, int, error) {
	dialer := net.Dialer{Timeout: min(b.dialTimeout, 10*time.Second)}
	conn, err := dialer.DialContext(ctx, "tcp", b.addr)
	if err != nil {
		return 0, b.maxSlots, fmt.Errorf("sshgift unreachable: %w", err)
	}
	_ = conn.Close()

	b.mu.Lock()
	used := len(b.vms)
	b.mu.Unlock()
	free := max(b.maxSlots-used, 0)
	return free, b.maxSlots, nil
}

// Create mints a fresh ssh.gift VM over SSH, bootstraps the GitHub Actions
// runner, and returns once the runner is launching. The SSH connection remains
// open in the background until the runner exits, times out, or Destroy is called.
func (b *Backend) Create(ctx context.Context, spec backend.Spec) (backend.Instance, error) {
	if !vmNameRE.MatchString(spec.Name) || len(spec.Name) > 63 {
		return backend.Instance{}, errors.New("sshgift: invalid VM name")
	}
	if spec.Arch != "" && spec.Arch != "amd64" && spec.Arch != "either" {
		return backend.Instance{}, fmt.Errorf("sshgift: unsupported arch %q (amd64 only)", spec.Arch)
	}
	if spec.MaxMinutes <= 0 || spec.MaxMinutes > b.maxJobMinutes {
		return backend.Instance{}, fmt.Errorf(
			"sshgift: job ceiling %dm exceeds safe limit (%dm; ssh.gift hard-kills VMs at 15m)",
			spec.MaxMinutes, b.maxJobMinutes,
		)
	}
	if !jitRE.MatchString(spec.JITConfig) {
		return backend.Instance{}, errors.New("sshgift: invalid runner JIT config")
	}

	b.mu.Lock()
	if _, exists := b.vms[spec.Name]; exists {
		b.mu.Unlock()
		return backend.Instance{}, fmt.Errorf("sshgift: instance %s already exists", spec.Name)
	}
	b.mu.Unlock()

	user := b.sshUser(spec)
	cfg := &ssh.ClientConfig{
		User:            user,
		HostKeyCallback: ssh.FixedHostKey(b.hostKey),
		Timeout:         b.dialTimeout,
	}

	dialCtx, cancelDial := context.WithTimeout(ctx, b.dialTimeout)
	defer cancelDial()
	rawConn, err := (&net.Dialer{Timeout: b.dialTimeout}).DialContext(dialCtx, "tcp", b.addr)
	if err != nil {
		return backend.Instance{}, fmt.Errorf("sshgift dial failed: %w", err)
	}
	// Cancel handshake promptly if ctx expires.
	stopWatch := context.AfterFunc(dialCtx, func() { _ = rawConn.Close() })
	c, chans, reqs, err := ssh.NewClientConn(rawConn, b.addr, cfg)
	stopWatch()
	if err != nil {
		_ = rawConn.Close()
		return backend.Instance{}, fmt.Errorf("sshgift SSH handshake failed: %w", err)
	}
	client := ssh.NewClient(c, chans, reqs)

	sess, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return backend.Instance{}, fmt.Errorf("sshgift new session failed: %w", err)
	}

	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return backend.Instance{}, fmt.Errorf("sshgift stdin pipe: %w", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		_ = client.Close()
		return backend.Instance{}, fmt.Errorf("sshgift stdout pipe: %w", err)
	}
	// Discard stderr after a small bounded capture for diagnostics without
	// ever echoing the JIT config.
	var stderrBuf cappedBuffer
	stderrBuf.limit = 2048
	sess.Stderr = &stderrBuf

	jobTimeoutSec := spec.MaxMinutes * 60
	cmd := b.bootstrapCmd(spec, b.runnerVersion, jobTimeoutSec)
	if err := sess.Start(cmd); err != nil {
		_ = sess.Close()
		_ = client.Close()
		return backend.Instance{}, fmt.Errorf("sshgift start bootstrap: %w", err)
	}

	// Stream JITConfig strictly over stdin, then close stdin so remote `read`
	// returns immediately and nothing keeps stdin open.
	if _, err := io.WriteString(stdin, spec.JITConfig+"\n"); err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		_ = client.Close()
		return backend.Instance{}, errors.New("sshgift: failed to deliver runner credential")
	}
	_ = stdin.Close()

	// Wait for the remote bootstrap to finish downloading/extracting actions/runner
	// and emit readySentinel before reporting the instance running.
	readyCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 4096), 64*1024)
		sawReady := false
		for sc.Scan() {
			if !sawReady && strings.TrimSpace(sc.Text()) == readySentinel {
				sawReady = true
				readyCh <- nil
			}
			// Keep draining stdout for the lifetime of the runner so the remote
			// process never blocks on a full SSH window.
		}
		if !sawReady {
			if err := sc.Err(); err != nil {
				readyCh <- fmt.Errorf("bootstrap stream error: %w", err)
			} else {
				readyCh <- errors.New("remote bootstrap exited before runner started")
			}
		}
	}()

	bootTimer := time.NewTimer(b.bootstrapTimeout)
	defer bootTimer.Stop()
	select {
	case err := <-readyCh:
		if err != nil {
			_ = sess.Close()
			_ = client.Close()
			return backend.Instance{}, fmt.Errorf("sshgift: %w", err)
		}
	case <-bootTimer.C:
		_ = sess.Close()
		_ = client.Close()
		return backend.Instance{}, errors.New("sshgift: bootstrap timed out before runner started")
	case <-ctx.Done():
		_ = sess.Close()
		_ = client.Close()
		return backend.Instance{}, ctx.Err()
	}

	// Hard client-side watchdog: max(MaxMinutes+60s), capped at 13m30s (always
	// 90s ahead of ssh.gift's 15m hard kill).
	watchdogDur := min(time.Duration(spec.MaxMinutes)*time.Minute+time.Minute, 13*time.Minute+30*time.Second)
	vmCtx, vmCancel := context.WithTimeout(context.Background(), watchdogDur)
	vm := &liveVM{
		id:     spec.Name,
		client: client,
		sess:   sess,
		cancel: vmCancel,
		done:   make(chan backend.ExitStatus, 1),
	}

	b.mu.Lock()
	b.vms[spec.Name] = vm
	b.mu.Unlock()

	// Keepalive + watchdog + exit monitor.
	go b.monitorVM(vmCtx, vm)

	return backend.Instance{ExternalID: spec.Name, State: "running"}, nil
}

func (b *Backend) monitorVM(vmCtx context.Context, vm *liveVM) {
	defer func() {
		vm.cancel()
		_ = vm.sess.Close()
		_ = vm.client.Close()
		b.mu.Lock()
		if cur, ok := b.vms[vm.id]; ok && cur == vm {
			delete(b.vms, vm.id)
		}
		b.mu.Unlock()
	}()

	// Watchdog/cancel goroutine closes the SSH connection to destroy the VM.
	stopKill := make(chan struct{})
	go func() {
		ka := time.NewTicker(b.keepAliveEvery)
		defer ka.Stop()
		for {
			select {
			case <-stopKill:
				return
			case <-vmCtx.Done():
				_ = vm.sess.Signal(ssh.SIGTERM)
				_ = vm.sess.Close()
				_ = vm.client.Close()
				return
			case <-ka.C:
				_, _, err := vm.client.SendRequest("keepalive@openssh.com", true, nil)
				if err != nil {
					_ = vm.client.Close()
					return
				}
			}
		}
	}()

	err := vm.sess.Wait()
	close(stopKill)

	var status backend.ExitStatus
	if err != nil {
		var exitErr *ssh.ExitError
		if errors.As(err, &exitErr) {
			status.Code = exitErr.ExitStatus()
		} else {
			status.Code = -1
			status.Err = err.Error()
		}
	}
	vm.done <- status
	close(vm.done)
}

// Wait blocks until the runner inside externalID exits or ctx is cancelled.
func (b *Backend) Wait(ctx context.Context, externalID string) (backend.ExitStatus, error) {
	b.mu.Lock()
	vm, ok := b.vms[externalID]
	b.mu.Unlock()
	if !ok {
		return backend.ExitStatus{Code: 0}, nil
	}
	select {
	case st := <-vm.done:
		return st, nil
	case <-ctx.Done():
		return backend.ExitStatus{}, ctx.Err()
	}
}

// Destroy terminates the SSH session, immediately tearing down the ssh.gift VM.
// Idempotent on unknown or already-exited IDs.
func (b *Backend) Destroy(_ context.Context, externalID string) error {
	b.mu.Lock()
	vm, ok := b.vms[externalID]
	b.mu.Unlock()
	if !ok {
		return nil
	}
	vm.cancel()
	_ = vm.sess.Close()
	_ = vm.client.Close()
	return nil
}

// List returns all currently active ssh.gift VM sessions tracked by this backend.
func (b *Backend) List(_ context.Context) ([]backend.Instance, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]backend.Instance, 0, len(b.vms))
	for id := range b.vms {
		out = append(out, backend.Instance{ExternalID: id, State: "running"})
	}
	return out, nil
}

type cappedBuffer struct {
	limit int
	buf   bytes.Buffer
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.limit - c.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = c.buf.Write(p[:rem])
		} else {
			_, _ = c.buf.Write(p)
		}
	}
	return len(p), nil
}

var _ backend.Backend = (*Backend)(nil)
