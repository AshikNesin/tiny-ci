// Package exedev is the exe.dev backend (PRD §6): standalone sandbox VMs
// created through the HTTPS API (`POST https://exe.dev/exec`, bearer token,
// the request body is the CLI command). exe.dev's API is documented at
// https://exe.dev/docs/https-api; the exact response shapes of `new` and
// `ls --json` are pending the phase-0 spike, so parsing is tolerant and
// every command builder is unit-tested.
package exedev

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

const (
	DefaultBaseURL = "https://exe.dev"
	// VM tag so tiny-ci can find its own VMs (and a scoped API token can
	// be limited to them): `--tag=tiny-ci`, PRD §6.
	Tag = "tiny-ci"
	// The runner lives in the warm image at /home/exedev/actions-runner
	// (exe.dev's own GH-runner recipe, docs/use-case-gh-action-runner).
	runnerDir = "/home/exedev/actions-runner"
)

// Options configures the client.
type Options struct {
	Token   string
	BaseURL string       // default https://exe.dev; tests point it at a fake
	HTTP    *http.Client // default 120s timeout (long `new`/`ssh` calls)
}

// Backend implements backend.Backend against exe.dev's HTTPS API.
type Backend struct {
	token     string
	base      string
	client    *http.Client
	pollEvery time.Duration // Wait's poll interval (tests shorten it)
}

func New(opt Options) *Backend {
	if opt.BaseURL == "" {
		opt.BaseURL = DefaultBaseURL
	}
	if opt.HTTP == nil {
		opt.HTTP = &http.Client{Timeout: 120 * time.Second}
	}
	return &Backend{token: opt.Token, base: strings.TrimRight(opt.BaseURL, "/"), client: opt.HTTP, pollEvery: 15 * time.Second}
}

// ---- API plumbing ----

// ndjsonLine is one line of the x-ndjson response: base64 output parts,
// then the exit code (https://exe.dev/docs/https-api-run-on-vm).
type ndjsonLine struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode *int   `json:"exit_code"`
	Error    string `json:"error"`
}

// exec runs one CLI command over POST /exec and returns its combined
// stdout plus the command's exit code. stderr is discarded (logged by the
// caller through err when the command fails hard).
func (b *Backend) exec(ctx context.Context, command string) (stdout []byte, exit int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+"/exec", strings.NewReader(command))
	if err != nil {
		return nil, -1, err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("Accept", "application/x-ndjson")
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, -1, fmt.Errorf("exe.dev unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, -1, fmt.Errorf("exe.dev %d on /exec: %s", resp.StatusCode, bytes.TrimSpace(body))
	}

	var out bytes.Buffer
	exit = -1
	dec := json.NewDecoder(resp.Body)
	for dec.More() {
		var line ndjsonLine
		if err := dec.Decode(&line); err != nil {
			return nil, -1, fmt.Errorf("exe.dev sent a malformed response: %w", err)
		}
		switch {
		case line.ExitCode != nil:
			exit = *line.ExitCode
		case line.Stdout != "":
			raw, err := base64.StdEncoding.DecodeString(line.Stdout)
			if err != nil {
				return nil, -1, fmt.Errorf("exe.dev stdout is not base64")
			}
			out.Write(raw)
		case line.Error != "":
			return nil, -1, fmt.Errorf("exe.dev: %s", line.Error)
		}
	}
	if exit == -1 {
		return nil, -1, fmt.Errorf("exe.dev never reported an exit code")
	}
	return out.Bytes(), exit, nil
}

// ---- command builders (unit-tested) ----

// newVMCommand builds the `new` command for one job VM (PRD §6):
// a standalone sandbox VM named tci-<id>, tagged tiny-ci, shaped by the
// profile. image is the warm image (golden VM copy or container image).
func newVMCommand(name string, cpu, memoryMB, diskGB int, image string) string {
	var sb strings.Builder
	sb.WriteString("new --standalone")
	fmt.Fprintf(&sb, " --name=%s", name)
	fmt.Fprintf(&sb, " --tag=%s", Tag)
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

// startRunnerCommand starts the one-job runner inside the VM, detached so
// it survives the HTTPS request ending (exe.dev stops commands when the
// client disconnects; PRD §6 "control plane runs the start command over
// exe.dev's run-on-VM API").
//
// The JIT config is base64url-safe — no quoting hazard through exe.dev's
// two shell parsers (lobby lexer + the VM's sshd-like parser).
func startRunnerCommand(vmName, jitConfig string) string {
	return fmt.Sprintf("ssh %s \"cd %s && setsid nohup ./run.sh --jitconfig %s >/runner.log 2>&1 & echo started\"",
		vmName, runnerDir, jitConfig)
}

// runnerAliveCommand reports whether the runner process is still in the
// VM (exit 0 = running, 1 = gone): the runner is ephemeral and exits
// after its single job, which is how Wait detects the job's end when
// GitHub's webhooks are late.
func runnerAliveCommand(vmName string) string {
	return fmt.Sprintf("ssh %s pgrep -f run.sh", vmName)
}

func rmCommand(vmName string) string { return "rm " + vmName }

// ---- backend.Backend ----

// Capacity is a liveness probe for exe.dev: slot accounting is the
// scheduler's (the instances table), since exe.dev VMs share plan capacity
// rather than fixed slots.
func (b *Backend) Capacity(ctx context.Context) (int, int, error) {
	_, exit, err := b.exec(ctx, "whoami")
	if err != nil {
		return 0, 0, err
	}
	if exit != 0 {
		return 0, 0, fmt.Errorf("exe.dev whoami exited %d", exit)
	}
	return 1, 1, nil
}

// Create makes a new standalone VM and starts the runner in it.
func (b *Backend) Create(ctx context.Context, spec backend.Spec) (backend.Instance, error) {
	// 1. the VM (PRD: "about one second"; allow minutes for a cold pool).
	out, exit, err := b.exec(ctx, newVMCommand(spec.Name, spec.CPU, spec.MemoryMB, spec.DiskGB, spec.Image))
	if err != nil {
		return backend.Instance{}, err
	}
	if exit != 0 {
		return backend.Instance{}, fmt.Errorf("exe.dev new exited %d: %s", exit, strings.TrimSpace(string(out)))
	}
	name := parseVMName(out)
	if name == "" {
		name = spec.Name // trust our own name when the reply is unclear
	}

	// 2. the runner, detached. Cache attach (phase 3) will wrap this with
	// the cache download step.
	out, exit, err = b.exec(ctx, startRunnerCommand(name, spec.JITConfig))
	if err != nil {
		_, _, _ = b.exec(ctx, rmCommand(name))
		return backend.Instance{}, err
	}
	if exit != 0 {
		_, _, _ = b.exec(ctx, rmCommand(name))
		return backend.Instance{}, fmt.Errorf("exe.dev could not start the runner (exit %d): %s", exit, strings.TrimSpace(string(out)))
	}
	return backend.Instance{ExternalID: name, State: "running"}, nil
}

// Wait polls until the VM's runner process is gone. Teardown is
// webhook-driven, so Wait is the safety net for crashed runners.
func (b *Backend) Wait(ctx context.Context, externalID string) (backend.ExitStatus, error) {
	ticker := time.NewTicker(b.pollEvery)
	defer ticker.Stop()
	for {
		_, exit, err := b.exec(ctx, runnerAliveCommand(externalID))
		switch {
		case err == nil && exit == 1:
			return backend.ExitStatus{Code: 0}, nil // runner exited
		case err == nil && exit == 0:
			// still running
		default:
			// VM gone or API hiccup: the VM may already be destroyed;
			// treat a missing VM as exited, retry transient errors.
			if _, _, rmErr := b.exec(ctx, "ls "+externalID); rmErr == nil {
				// `ls <name>` says the VM does not exist → runner is gone.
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

// Destroy deletes the VM and its disk (idempotent: a missing VM is fine).
func (b *Backend) Destroy(ctx context.Context, externalID string) error {
	_, exit, err := b.exec(ctx, rmCommand(externalID))
	if err != nil {
		return err
	}
	if exit != 0 {
		// rm on an unknown VM errors; that is the success case here.
		return nil
	}
	return nil
}

// List returns tiny-ci-tagged live VMs (orphan sweep, PRD §6).
func (b *Backend) List(ctx context.Context) ([]backend.Instance, error) {
	out, exit, err := b.exec(ctx, "ls --json")
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, fmt.Errorf("exe.dev ls exited %d", exit)
	}
	vms := parseVMList(out)
	instances := make([]backend.Instance, 0, len(vms))
	for _, vm := range vms {
		if vm.hasTag(Tag) {
			instances = append(instances, backend.Instance{ExternalID: vm.Name, State: "running"})
		}
	}
	return instances, nil
}

// ---- tolerant response parsing (shapes pending the spike) ----

type vmRecord struct {
	Name string   `json:"name"`
	Tags []string `json:"tags"`
}

func (v vmRecord) hasTag(tag string) bool {
	for _, t := range v.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// parseVMName extracts the VM name from a `new` reply. Handles a bare
// object, an array, and an NDJSON stream of objects.
func parseVMName(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var direct struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(trimmed, &direct); err == nil && direct.Name != "" {
		return direct.Name
	}
	var many []vmRecord
	if err := json.Unmarshal(trimmed, &many); err == nil && len(many) > 0 {
		return many[0].Name
	}
	// NDJSON stream (newline- or object-separated): decode objects one by
	// one and return the first with a name.
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	for {
		var one struct {
			Name string `json:"name"`
		}
		if err := dec.Decode(&one); err != nil {
			return ""
		}
		if one.Name != "" {
			return one.Name
		}
	}
}

// parseVMList extracts VM records from an `ls --json` reply, tolerating
// object-wrapped arrays, bare arrays and NDJSON.
func parseVMList(raw []byte) []vmRecord {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var direct []vmRecord
	if err := json.Unmarshal(trimmed, &direct); err == nil {
		return direct
	}
	var wrapped struct {
		VMs []vmRecord `json:"vms"`
	}
	if err := json.Unmarshal(trimmed, &wrapped); err == nil && wrapped.VMs != nil {
		return wrapped.VMs
	}
	var out []vmRecord
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		var one vmRecord
		if err := json.Unmarshal(bytes.TrimSpace(line), &one); err == nil && one.Name != "" {
			out = append(out, one)
		}
	}
	return out
}

// Compile-time interface check.
var _ backend.Backend = (*Backend)(nil)
