// Package exedev implements backend.Backend using the exe.dev HTTPS API.
package exedev

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

const (
	DefaultBaseURL = "https://exe.dev"
	Tag            = "tiny-ci"
	runnerDir      = "/home/exedev/actions-runner"
)

type Options struct {
	Token   string
	BaseURL string
	HTTP    *http.Client
}

type Backend struct {
	token     string
	base      string
	client    *http.Client
	pollEvery time.Duration
	// startTimeout bounds the "start the runner" SSH request. It must
	// return at once (the runner is detached); if it does not, whether
	// the runner is up is checked instead of trusting the request.
	startTimeout time.Duration
}

func New(opt Options) *Backend {
	if opt.BaseURL == "" {
		opt.BaseURL = DefaultBaseURL
	}
	// `new` can take up to nine minutes. Callers may set a shorter context.
	if opt.HTTP == nil {
		opt.HTTP = &http.Client{Timeout: 10 * time.Minute}
	}
	return &Backend{
		token: opt.Token, base: strings.TrimRight(opt.BaseURL, "/"), client: opt.HTTP,
		pollEvery: 15 * time.Second, startTimeout: 60 * time.Second,
	}
}

type ndjsonLine struct {
	Stdout   *string `json:"stdout"`
	Stderr   *string `json:"stderr"`
	ExitCode *int    `json:"exit_code"`
	Error    *string `json:"error"`
}

// Ordinary commands return a JSON value directly. Only ssh requests negotiate
// NDJSON, whose output records contain base64 and must end with a terminal event.
func (b *Backend) exec(ctx context.Context, command string) ([]byte, int, error) {
	ssh := strings.HasPrefix(command, "ssh ")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+"/exec", strings.NewReader(command))
	if err != nil {
		return nil, -1, err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	if ssh {
		req.Header.Set("Accept", "application/x-ndjson")
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, -1, fmt.Errorf("exe.dev request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Do not echo a response which might contain a runner credential.
		return nil, -1, fmt.Errorf("exe.dev /exec returned HTTP %d", resp.StatusCode)
	}
	if !ssh {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
		if err != nil {
			return nil, -1, fmt.Errorf("exe.dev reading response: %w", err)
		}
		if len(raw) > 8<<20 {
			return nil, -1, errors.New("exe.dev JSON response too large")
		}
		if !json.Valid(raw) {
			return nil, -1, errors.New("exe.dev sent invalid JSON")
		}
		return raw, 0, nil
	}
	var out, stderr bytes.Buffer
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 4096), 8<<20)
	finished := false
	exit := -1
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if finished {
			return nil, -1, errors.New("exe.dev SSH data after terminal event")
		}
		var event ndjsonLine
		if err := json.Unmarshal(line, &event); err != nil {
			return nil, -1, fmt.Errorf("exe.dev malformed SSH event: %w", err)
		}
		count := 0
		if event.Stdout != nil {
			count++
		}
		if event.Stderr != nil {
			count++
		}
		if event.ExitCode != nil {
			count++
		}
		if event.Error != nil {
			count++
		}
		if count != 1 {
			return nil, -1, errors.New("exe.dev invalid SSH event")
		}
		switch {
		case event.Stdout != nil || event.Stderr != nil:
			s := event.Stdout
			target := &out
			if s == nil {
				s = event.Stderr
				target = &stderr
			}
			decoded, err := base64.StdEncoding.DecodeString(*s)
			if err != nil {
				return nil, -1, errors.New("exe.dev SSH output is not base64")
			}
			_, _ = target.Write(decoded)
		case event.Error != nil:
			// Error text may contain command arguments, including the JIT config.
			return nil, -1, errors.New("exe.dev SSH stream reported an error")
		case event.ExitCode != nil:
			if *event.ExitCode < 0 {
				return nil, -1, errors.New("exe.dev SSH exit code is invalid")
			}
			exit = *event.ExitCode
			finished = true
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, -1, fmt.Errorf("exe.dev reading SSH stream: %w", err)
	}
	if !finished {
		return nil, -1, errors.New("exe.dev SSH stream ended without exit status")
	}
	// Callers care about the status, and start failure must not expose JIT data.
	return out.Bytes(), exit, nil
}

func newVMCommand(name string, cpu, memoryMB, diskGB int, image string) string {
	var sb strings.Builder
	sb.WriteString("new")
	fmt.Fprintf(&sb, " --name=%s --tag=%s", name, Tag)
	if cpu > 0 {
		fmt.Fprintf(&sb, " --cpu=%d", cpu)
	}
	if memoryMB > 0 {
		fmt.Fprintf(&sb, " --memory=%dMB", memoryMB)
	}
	if diskGB > 0 {
		fmt.Fprintf(&sb, " --disk=%dGB", diskGB)
	}
	if image != "" {
		fmt.Fprintf(&sb, " --image=%s", image)
	}
	return sb.String()
}

// startRunnerCommand starts the runner fully detached: stdin too comes
// from /dev/null, so nothing the runner holds keeps the SSH exec stream
// open. (With stdin inherited, exe.dev's stream stayed open as long as the
// runner lived, the request hit the client timeout ten minutes into the
// job, and Create then destroyed the VM under the running job.)
//
// It also lets the single-use VM overcommit memory (best effort): tools
// such as oxlint reserve several GiB of address space per thread and
// abort when the kernel's heuristic refuses the reservation.
func startRunnerCommand(vmName, jitConfig string) string {
	return fmt.Sprintf("ssh %s \"sudo -n sysctl -q -w vm.overcommit_memory=1 >/dev/null 2>&1; cd %s && setsid nohup ./run.sh --jitconfig %s </dev/null >/tmp/tiny-ci-runner.log 2>&1 & echo started\"", vmName, runnerDir, jitConfig)
}
func runnerAliveCommand(vmName string) string { return fmt.Sprintf("ssh %s pgrep -f run.sh", vmName) }
func rmCommand(vmName string) string          { return "rm " + vmName }

// cpVMCommand copies a warm base VM for one job (exe.dev's CI recipe: the
// copy inherits the runner install and caches already on the base).
func cpVMCommand(base, name string, cpu, memoryMB int) string {
	var sb strings.Builder
	sb.WriteString("cp " + base + " " + name)
	if cpu > 0 {
		fmt.Fprintf(&sb, " --cpu=%d", cpu)
	}
	if memoryMB > 0 {
		fmt.Fprintf(&sb, " --memory=%dMB", memoryMB)
	}
	sb.WriteString(" --tag=" + Tag)
	return sb.String()
}

var vmNameRE = regexp.MustCompile(`^[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?$`)
var imageRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@+\-]*$`)
var jitRE = regexp.MustCompile(`^[a-zA-Z0-9_+/=-]+$`)

func validVMName(s string) bool { return len(s) > 0 && len(s) <= 63 && vmNameRE.MatchString(s) }

func (b *Backend) Capacity(ctx context.Context) (int, int, error) {
	_, _, err := b.exec(ctx, "whoami")
	if err != nil {
		return 0, 0, err
	}
	return 1, 1, nil
}

func (b *Backend) Create(ctx context.Context, spec backend.Spec) (backend.Instance, error) {
	if !validVMName(spec.Name) {
		return backend.Instance{}, errors.New("invalid exe.dev VM name")
	}
	isWarmBase := strings.HasPrefix(spec.Image, "vm:")
	if spec.Image != "" && !isWarmBase && !imageRE.MatchString(spec.Image) {
		return backend.Instance{}, errors.New("invalid exe.dev image")
	}
	if !jitRE.MatchString(spec.JITConfig) {
		return backend.Instance{}, errors.New("invalid runner JIT config")
	}
	if spec.CPU < 0 || spec.MemoryMB < 0 || spec.DiskGB < 0 {
		return backend.Instance{}, errors.New("invalid VM resources")
	}
	// vm:<base-vm> copies a warm base VM (exe.dev's recommended CI shape):
	// no registry pull at job time, boot in about a second.
	createCmd := newVMCommand(spec.Name, spec.CPU, spec.MemoryMB, spec.DiskGB, spec.Image)
	if isWarmBase {
		createCmd = cpVMCommand(strings.TrimPrefix(spec.Image, "vm:"), spec.Name, spec.CPU, spec.MemoryMB)
	}
	out, _, err := b.exec(ctx, createCmd)
	if err != nil {
		return backend.Instance{}, fmt.Errorf("exe.dev creation failed or is indeterminate; reconcile %s before retry: %w", spec.Name, err)
	}
	var created struct {
		VMName string `json:"vm_name"`
	}
	if err := json.Unmarshal(out, &created); err != nil || created.VMName != spec.Name {
		// Never delete an unverified or different name. A VM may have been
		// created despite a truncated/malformed response: manual reconciliation.
		return backend.Instance{}, fmt.Errorf("exe.dev creation response did not confirm %s; reconcile before retry", spec.Name)
	}
	// 2. the runner, detached. `new` returns before the VM materializes
	// (first boot can lag creation while the image settles), so poll
	// existence first, then start the runner and retry until SSH answers.
	started := false
	var startErr error
	deadline := time.Now().Add(150 * time.Second)
	exists := func() bool {
		_, lsExit, lsErr := b.exec(ctx, "ls "+spec.Name)
		return lsErr == nil && lsExit == 0
	}
	for attempt := 0; !started && time.Now().Before(deadline); attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				startErr = ctx.Err()
			case <-time.After(12 * time.Second):
			}
			if startErr != nil {
				break
			}
			if !exists() {
				continue // VM not materialized yet
			}
			if _, aliveExit, aliveErr := b.exec(ctx, runnerAliveCommand(spec.Name)); aliveErr == nil && aliveExit == 0 {
				started = true
				break
			}
		}
		if !exists() {
			startErr = errors.New("VM not materialized yet")
			continue
		}
		startCtx, cancelStart := context.WithTimeout(ctx, b.startTimeout)
		_, exit, err := b.exec(startCtx, startRunnerCommand(spec.Name, spec.JITConfig))
		cancelStart()
		if err == nil && exit == 0 {
			started = true
			startErr = nil
			break
		}
		// A start request that errored or timed out may still have started
		// the runner (and it may already be running a job): never destroy
		// a VM without asking first.
		if ctx.Err() == nil {
			if _, aliveExit, aliveErr := b.exec(ctx, runnerAliveCommand(spec.Name)); aliveErr == nil && aliveExit == 0 {
				started = true
				startErr = nil
				break
			}
		}
		if err != nil {
			startErr = err
		} else {
			startErr = fmt.Errorf("runner start exited %d", exit)
		}
	}
	if !started && startErr == nil {
		startErr = errors.New("runner did not start within the wait window")
	}
	if startErr != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if cleanupErr := b.Destroy(cleanupCtx, spec.Name); cleanupErr != nil {
			return backend.Instance{}, fmt.Errorf("runner start failed: %v; cleanup of %s failed: %w", startErr, spec.Name, cleanupErr)
		}
		return backend.Instance{}, fmt.Errorf("runner start failed (VM cleaned up): %w", startErr)
	}
	return backend.Instance{ExternalID: spec.Name, State: "running"}, nil
}

type vmRecord struct {
	Name   string   `json:"vm_name"`
	Tags   []string `json:"tags"`
	Status string   `json:"status"`
}

func (v vmRecord) hasTag(tag string) bool {
	for _, t := range v.Tags {
		if t == tag {
			return true
		}
	}
	return false
}
func parseVMList(raw []byte) ([]vmRecord, error) {
	var reply struct {
		VMs json.RawMessage `json:"vms"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || len(reply.VMs) == 0 || bytes.Equal(bytes.TrimSpace(reply.VMs), []byte("null")) {
		return nil, errors.New("exe.dev ls returned an invalid VM list")
	}
	var vms []vmRecord
	if err := json.Unmarshal(reply.VMs, &vms); err != nil {
		return nil, fmt.Errorf("exe.dev ls returned invalid VM records: %w", err)
	}
	for _, vm := range vms {
		if vm.Name == "" {
			return nil, errors.New("exe.dev ls returned a VM without vm_name")
		}
	}
	return vms, nil
}
func (b *Backend) allVMs(ctx context.Context) ([]vmRecord, error) {
	out, _, err := b.exec(ctx, "ls --json")
	if err != nil {
		return nil, err
	}
	return parseVMList(out)
}
func (b *Backend) exists(ctx context.Context, name string) (bool, error) {
	vms, err := b.allVMs(ctx)
	if err != nil {
		return false, err
	}
	for _, vm := range vms {
		if vm.Name == name {
			return true, nil
		}
	}
	return false, nil
}
func (b *Backend) Wait(ctx context.Context, externalID string) (backend.ExitStatus, error) {
	if !validVMName(externalID) {
		return backend.ExitStatus{}, errors.New("invalid exe.dev VM name")
	}
	ticker := time.NewTicker(b.pollEvery)
	defer ticker.Stop()
	for {
		_, exit, err := b.exec(ctx, runnerAliveCommand(externalID))
		if err == nil && exit == 1 {
			return backend.ExitStatus{Code: 0}, nil
		}
		if err != nil || exit != 0 {
			exists, lsErr := b.exists(ctx, externalID)
			if lsErr == nil && !exists {
				return backend.ExitStatus{Code: 0}, nil
			}
		}
		select {
		case <-ctx.Done():
			return backend.ExitStatus{}, ctx.Err()
		case <-ticker.C:
		}
	}
}
func (b *Backend) Destroy(ctx context.Context, externalID string) error {
	if !validVMName(externalID) {
		return errors.New("invalid exe.dev VM name")
	}
	_, _, rmErr := b.exec(ctx, rmCommand(externalID))
	if rmErr == nil {
		return nil
	}
	exists, lsErr := b.exists(ctx, externalID)
	if lsErr != nil {
		return fmt.Errorf("exe.dev rm failed: %v; cannot confirm absence: %w", rmErr, lsErr)
	}
	if !exists {
		return nil
	}
	return fmt.Errorf("exe.dev rm failed and VM still exists: %w", rmErr)
}
func (b *Backend) List(ctx context.Context) ([]backend.Instance, error) {
	vms, err := b.allVMs(ctx)
	if err != nil {
		return nil, err
	}
	instances := make([]backend.Instance, 0, len(vms))
	for _, vm := range vms {
		if vm.hasTag(Tag) {
			state := vm.Status
			if state == "" {
				state = "running"
			}
			instances = append(instances, backend.Instance{ExternalID: vm.Name, State: state})
		}
	}
	return instances, nil
}

var _ backend.Backend = (*Backend)(nil)
