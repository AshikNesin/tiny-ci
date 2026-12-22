package agent

// cliManager runs job VMs through a container CLI. Two tools speak nearly
// the same command line, so they share this manager and differ only in a
// cliTool: Apple's `container` (vm_darwin.go) and OrbStack's Docker engine
// (vm_orbstack.go). One foreground `run --rm` process per job; when it
// exits, the runner has exited.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

// jitEnvVar carries the JIT config into the VM (PRD §6), so it never
// needs shell quoting.
const jitEnvVar = "TINYCI_JIT_CONFIG"

// runnerDirs are where images keep actions/runner: GitHub's
// actions-runner image uses /home/runner, tiny-ci's own runner image
// (.github/runner-image.Dockerfile, shared with exe.dev) uses
// /home/exedev/actions-runner.
var runnerDirs = []string{"/home/runner/actions-runner", "/home/runner", "/home/exedev/actions-runner", "/actions-runner"}

// runnerCommand starts the ephemeral runner inside the image. An image
// without a runner fails with a line that names the problem, which
// becomes the job's exit reason (see outputTail).
var runnerCommand = []string{"/bin/sh", "-c", `for d in ` + strings.Join(runnerDirs, " ") + `; do
  if [ -x "$d/run.sh" ]; then cd "$d" && exec ./run.sh --jitconfig "$` + jitEnvVar + `"; fi
done
echo "tiny-ci: no actions/runner (run.sh) in this image; looked in ` + strings.Join(runnerDirs, ", ") + `" >&2
exit 127`}

// pullWait is how long Create waits for a missing image before it gives
// up on this attempt. It stays under the control plane's create timeout
// (backend/remote, 3 min) so the failure arrives with its reason; the
// pull itself carries on, and a later attempt finds the image.
var pullWait = 2 * time.Minute

// refreshEvery is how often a present image is pulled again, in the
// background, so a rebuilt tag (the weekly runner-image build that keeps
// actions/runner current) reaches the Mac.
const refreshEvery = 24 * time.Hour

const defaultRunnerImage = "ghcr.io/actions/actions-runner:latest"

// cliTool is what differs between the container CLIs.
type cliTool struct {
	name string // shown in logs: "container" | "orbstack"
	bin  string // absolute path: launchd gives the agent a minimal PATH
	// runArgs builds the `run` invocation and any extra environment for
	// the CLI process itself. envFile is set when the tool takes the job's
	// secrets from a file (see envFile below). platform ("linux/amd64"),
	// when set, is the image variant ensureImage chose.
	runArgs func(spec backend.Spec, envFile, platform string) (args, env []string)
	// envFile: the tool reads the JIT config from a private file
	// (--env-file) because it cannot inherit it from its own environment.
	// The file lives in a 0700 directory and is removed when the VM ends.
	envFile bool
	// list returns the names of this tool's live job VMs.
	list func(ctx context.Context) ([]string, error)
	// rmArgs builds the invocation that force-removes one VM.
	rmArgs func(id string) []string
	// inspectArgs and pullArgs, when set, make Create fetch a missing
	// image itself before it starts the VM, so a failed pull fails Create
	// with the tool's error instead of looking like a runner that came
	// online and quit. inspect prints the local image's "os/arch".
	inspectArgs func(image string) []string
	pullArgs    func(image, platform string) []string
	// health reports "ok" | "missing" | "broken".
	health func() string
	// ownedOnly makes Destroy refuse ids that list does not return. Set
	// where the tool is shared with the user's own containers.
	ownedOnly bool
	// noRefresh keeps a present image as it is (see refreshEvery).
	noRefresh bool
}

type cliManager struct {
	tool cliTool

	mu      sync.Mutex
	procs   map[string]*exec.Cmd
	secrets map[string]string        // VM name → its env-file directory
	tails   map[string]*outputTail   // VM name → the end of its output
	pulls   map[string]*pullInFlight // image → its running pull
	pulled  map[string]time.Time     // image → when this process last pulled it
	// noNative: native sibling tags (see ensureNative) that could not be
	// pulled, and when.
	noNative map[string]time.Time

	healthMu sync.Mutex
	healthAt time.Time
	healthV  string
}

func newCLIManager(tool cliTool) *cliManager {
	return &cliManager{
		tool: tool, procs: map[string]*exec.Cmd{}, secrets: map[string]string{},
		tails: map[string]*outputTail{}, pulls: map[string]*pullInFlight{}, pulled: map[string]time.Time{},
		noNative: map[string]time.Time{},
	}
}

// Tool is asked on every ping, so the answer is cached briefly.
func (m *cliManager) Tool() string {
	m.healthMu.Lock()
	defer m.healthMu.Unlock()
	if m.healthV == "" || time.Since(m.healthAt) > 30*time.Second {
		m.healthV, m.healthAt = m.tool.health(), time.Now()
	}
	return m.healthV
}

func (m *cliManager) Create(ctx context.Context, spec backend.Spec) error {
	if spec.JITConfig == "" {
		return fmt.Errorf("no JIT config in spec")
	}
	if spec.Name == "" {
		return fmt.Errorf("no VM name in spec")
	}
	spec.Image = imageOrDefault(spec.Image)
	platform, err := m.ensureNative(ctx, &spec)
	if err != nil {
		return fmt.Errorf("%s: %w", m.tool.name, err)
	}
	var envFile string
	if m.tool.envFile {
		dir, err := writeSecretEnv(spec.JITConfig)
		if err != nil {
			return fmt.Errorf("%s: %w", m.tool.name, err)
		}
		envFile = filepath.Join(dir, "env")
		m.mu.Lock()
		m.secrets[spec.Name] = dir
		m.mu.Unlock()
	}
	args, env := m.tool.runArgs(spec, envFile, platform)
	cmd := exec.Command(m.tool.bin, args...)
	cmd.Env = append(toolEnv(m.tool.bin), env...)
	// The tool's own output goes to the agent log, line by line, and its
	// last lines are kept as the exit reason.
	logw := slog.NewLogLogger(slog.Default().Handler().WithAttrs(
		[]slog.Attr{slog.String("vm", spec.Name)}), slog.LevelInfo).Writer()
	tail := &outputTail{}
	out := io.MultiWriter(logw, tail)
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		m.removeSecrets(spec.Name)
		return fmt.Errorf("%s start: %w", m.tool.name, err)
	}
	m.mu.Lock()
	m.procs[spec.Name] = cmd
	m.tails[spec.Name] = tail
	m.mu.Unlock()
	return nil
}

func (m *cliManager) Wait(ctx context.Context, externalID string) (backend.ExitStatus, error) {
	m.mu.Lock()
	cmd := m.procs[externalID]
	m.mu.Unlock()
	if cmd == nil {
		return backend.ExitStatus{Code: 0}, nil
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		m.mu.Lock()
		delete(m.procs, externalID)
		tail := m.tails[externalID]
		delete(m.tails, externalID)
		m.mu.Unlock()
		m.removeSecrets(externalID)
		st := backend.ExitStatus{}
		if exitErr, ok := err.(*exec.ExitError); ok {
			st.Code = exitErr.ExitCode()
		}
		if tail != nil {
			st.Err = tail.String()
		}
		return st, nil
	case <-ctx.Done():
		return backend.ExitStatus{}, ctx.Err()
	}
}

func (m *cliManager) Destroy(ctx context.Context, externalID string) error {
	m.mu.Lock()
	cmd, started := m.procs[externalID]
	delete(m.procs, externalID)
	m.mu.Unlock()

	dctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if m.tool.ownedOnly && !started {
		// Not started by this process (an agent restart, an orphan sweep):
		// only remove it if the tool says it is one of ours.
		names, err := m.tool.list(dctx)
		if err != nil || !contains(names, externalID) {
			return nil
		}
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	_ = exec.CommandContext(dctx, m.tool.bin, m.tool.rmArgs(externalID)...).Run()
	m.removeSecrets(externalID)
	return nil
}

// writeSecretEnv writes the JIT config to <new 0700 dir>/env (0600) and
// returns the directory.
func writeSecretEnv(jit string) (string, error) {
	dir, err := os.MkdirTemp("", "tinyci-job-")
	if err != nil {
		return "", fmt.Errorf("secret env dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "env"), []byte(jitEnvVar+"="+jit+"\n"), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("secret env file: %w", err)
	}
	return dir, nil
}

func (m *cliManager) removeSecrets(name string) {
	m.mu.Lock()
	dir := m.secrets[name]
	delete(m.secrets, name)
	m.mu.Unlock()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func (m *cliManager) List() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	names, err := m.tool.list(ctx)
	if err != nil {
		return nil
	}
	return names
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func imageOrDefault(image string) string {
	if image == "" {
		return defaultRunnerImage
	}
	return image
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// toolEnv is the environment the container CLI runs in. launchd starts the
// agent with PATH=/usr/bin:/bin:/usr/sbin:/sbin, where docker cannot find
// the credential helper its config names ("credsStore": "osxkeychain"),
// and then fails every pull, even of a public image, with
// `exec: "docker-credential-osxkeychain": executable file not found`.
// The CLI's own directory (OrbStack ships its helpers beside docker) and
// the usual install locations go first.
func toolEnv(bin string) []string {
	dirs := []string{filepath.Dir(bin), "/usr/local/bin", "/opt/homebrew/bin"}
	env := os.Environ()
	path := os.Getenv("PATH")
	for i := len(dirs) - 1; i >= 0; i-- {
		if !contains(filepath.SplitList(path), dirs[i]) {
			path = dirs[i] + string(os.PathListSeparator) + path
		}
	}
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "PATH=") {
			out = append(out, kv)
		}
	}
	return append(out, "PATH="+strings.TrimSuffix(path, string(os.PathListSeparator)))
}

// pullInFlight is one image pull that Creates of that image share.
type pullInFlight struct {
	done chan struct{}
	err  error
}

// ensureImage makes sure image is present before a VM starts from it, and
// returns the platform to run it as. The profile's arch picks the variant;
// for "either", the machine's own arch is preferred and the other one,
// emulated (OrbStack runs amd64 under Rosetta), is used when the image has
// no native variant (see ensureNative for tiny-ci's own). A pull that
// outlasts pullWait keeps going in the background. A present image is used
// as is, and refreshed in the background once a day.
func (m *cliManager) ensureImage(ctx context.Context, image, arch string) (string, error) {
	if m.tool.inspectArgs == nil || m.tool.pullArgs == nil {
		return "", nil // the tool's run pulls by itself
	}
	want := archPlatform(arch)
	ictx, cancel := context.WithTimeout(ctx, 30*time.Second)
	out, err := exec.CommandContext(ictx, m.tool.bin, m.tool.inspectArgs(image)...).Output()
	cancel()
	if have := strings.TrimSpace(string(out)); err == nil && have != "" && (want == "" || have == want) {
		m.mu.Lock()
		if !m.tool.noRefresh && time.Since(m.pulled[image+"@"+have]) > refreshEvery {
			m.startPull(image, have)
		}
		m.mu.Unlock()
		return have, nil
	}
	deadline := time.Now().Add(pullWait)
	err = m.awaitPull(ctx, image, want, deadline)
	if err != nil && want == "" && strings.Contains(err.Error(), "no matching manifest") {
		other := otherPlatform()
		slog.Info("agent: image has no native variant; running it emulated", "image", image, "platform", other)
		if err = m.awaitPull(ctx, image, other, deadline); err == nil {
			return other, nil
		}
	}
	return want, err
}

// awaitPull starts or joins a pull and waits for it until deadline.
func (m *cliManager) awaitPull(ctx context.Context, image, platform string, deadline time.Time) error {
	m.mu.Lock()
	p := m.startPull(image, platform)
	m.mu.Unlock()
	select {
	case <-p.done:
		return p.err
	case <-time.After(time.Until(deadline)):
		return fmt.Errorf("image %s is still downloading; a later attempt will use it", image)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// startPull starts a pull of image (as platform, "" for the default)
// unless one is running; m.mu is held.
func (m *cliManager) startPull(image, platform string) *pullInFlight {
	key := image + "@" + platform
	p := m.pulls[key]
	if p == nil {
		p = &pullInFlight{done: make(chan struct{})}
		m.pulls[key] = p
		m.pulled[key] = time.Now() // an attempt counts: no retry storm
		go m.pull(key, image, platform, p)
	}
	return p
}

// ensureNative is ensureImage for spec, preferring a native image: when the
// profile takes either arch and its image's tag names the other arch
// (tinyci-runner:linux-amd64), the same tag naming this machine's arch
// (tinyci-runner:linux-arm64) runs instead, if it can be pulled. tiny-ci's
// amd64 image is built on exe.dev's amd64-only base, and runs on an Apple
// silicon Mac only under Rosetta, several times slower. spec.Image becomes
// the image that runs. A profile of arch amd64 keeps its image, emulated.
func (m *cliManager) ensureNative(ctx context.Context, spec *backend.Spec) (string, error) {
	native := nativeSibling(spec.Image, spec.Arch)
	if native == "" || m.tool.inspectArgs == nil {
		return m.ensureImage(ctx, spec.Image, spec.Arch)
	}
	m.mu.Lock()
	missing := time.Since(m.noNative[native]) < refreshEvery
	m.mu.Unlock()
	if !missing {
		platform, err := m.ensureImage(ctx, native, runtime.GOARCH)
		if err == nil {
			spec.Image = native
			return platform, nil
		}
		if strings.Contains(err.Error(), "still downloading") {
			return "", err // the pull goes on; a later attempt runs it
		}
		// No such tag (yet): run the profile's own image, and ask again
		// after a day rather than on every job.
		slog.Warn("agent: no native image; running the profile's image", "image", spec.Image, "native", native, "error", err)
		m.mu.Lock()
		m.noNative[native] = time.Now()
		m.mu.Unlock()
	}
	return m.ensureImage(ctx, spec.Image, spec.Arch)
}

// nativeSibling is image with the other arch in its tag replaced by this
// machine's (":linux-amd64-v2.339.1" → ":linux-arm64-v2.339.1"), for a
// profile of arch "either"; "" when there is none.
func nativeSibling(image, arch string) string {
	if arch != "either" && arch != "" {
		return ""
	}
	other := strings.TrimPrefix(otherPlatform(), "linux/")
	colon := strings.LastIndex(image, ":")
	if colon < 0 || strings.Contains(image, "@") || strings.Contains(image[colon:], "/") {
		return ""
	}
	parts := strings.Split(image[colon+1:], "-")
	found := false
	for i, p := range parts {
		if p == other {
			parts[i], found = runtime.GOARCH, true
		}
	}
	if !found {
		return ""
	}
	return image[:colon+1] + strings.Join(parts, "-")
}

// archPlatform maps a profile arch to an image platform ("" for either).
func archPlatform(arch string) string {
	switch arch {
	case "amd64", "arm64":
		return "linux/" + arch
	}
	return ""
}

// otherPlatform is the non-native Linux platform for this machine.
func otherPlatform() string {
	if runtime.GOARCH == "arm64" {
		return "linux/amd64"
	}
	return "linux/arm64"
}

func (m *cliManager) pull(key, image, platform string, p *pullInFlight) {
	defer func() {
		m.mu.Lock()
		delete(m.pulls, key)
		m.mu.Unlock()
		close(p.done)
	}()
	slog.Info("agent: pulling image", "tool", m.tool.name, "image", image, "platform", platform)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.tool.bin, m.tool.pullArgs(image, platform)...)
	cmd.Env = toolEnv(m.tool.bin)
	tail := &outputTail{}
	cmd.Stdout, cmd.Stderr = tail, tail
	if err := cmd.Run(); err != nil {
		reason := tail.String()
		if reason == "" {
			reason = err.Error()
		}
		p.err = fmt.Errorf("could not pull image %s: %s", image, reason)
		slog.Warn("agent: image pull failed", "tool", m.tool.name, "image", image, "error", reason)
		return
	}
	slog.Info("agent: image pulled", "tool", m.tool.name, "image", image)
}

// outputTail keeps the last few lines a process printed: the runner's or
// the tool's own explanation of why it stopped ("runner version is
// deprecated", "no such image", …). It is what the dashboard shows in
// place of a bare "runner exited". The JIT config never reaches it: it
// travels in the environment or an env file, never on a command line.
type outputTail struct {
	mu      sync.Mutex
	lines   []string
	partial string
}

const (
	tailLines = 4
	tailChars = 500
)

func (t *outputTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	text := t.partial + string(p)
	parts := strings.Split(text, "\n")
	t.partial = parts[len(parts)-1]
	if len(t.partial) > 4096 {
		t.partial = t.partial[len(t.partial)-4096:]
	}
	for _, line := range parts[:len(parts)-1] {
		t.add(line)
	}
	return len(p), nil
}

func (t *outputTail) add(line string) {
	line = strings.TrimSpace(strings.TrimRight(line, "\r"))
	if line == "" {
		return
	}
	t.lines = append(t.lines, line)
	if len(t.lines) > tailLines {
		t.lines = t.lines[len(t.lines)-tailLines:]
	}
}

// String is the kept lines joined on one line, at most tailChars long
// (the end is kept: the last words are usually the reason).
func (t *outputTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := t.lines
	if p := strings.TrimSpace(t.partial); p != "" {
		lines = append(append([]string(nil), lines...), p)
		if len(lines) > tailLines {
			lines = lines[len(lines)-tailLines:]
		}
	}
	s := strings.Join(lines, " | ")
	if len(s) > tailChars {
		s = "…" + s[len(s)-tailChars:]
	}
	return s
}
