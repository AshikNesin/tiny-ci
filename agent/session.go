package agent

// `tiny-ci session`: lends the machine this runs on to tiny-ci for one pull
// request's jobs (docs/cloud-sessions.md). It is meant for a coding agent
// in a cloud session, so every command returns within the agent's command
// limit: start leaves a background process behind, and wait gives up with
// its own exit code to be run again.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

// Exit codes of the session commands.
const (
	ExitJobsFailed = 1
	ExitUsage      = 2
	ExitNotYet     = 3
)

// ExitError is an error with the exit code to end with.
type ExitError struct {
	Code int
	Msg  string
}

func (e *ExitError) Error() string { return e.Msg }

// injectedKey is sent when no key is set: Claude's cloud proxy puts the
// real one, kept as a network secret, in its place.
const injectedKey = "set-by-the-network-secret"

// SessionOptions come from flags, the environment and git.
type SessionOptions struct {
	Server, Key  string
	Repo, Branch string
	SHA          string
	Image        string // default: what the control plane names
	Timeout      time.Duration
	Out          io.Writer
}

// Fill completes repo, branch and commit from the current git checkout.
func (o *SessionOptions) Fill() error {
	o.Server = strings.TrimRight(o.Server, "/")
	if o.Server == "" {
		return &ExitError{ExitUsage, "set TINY_CI_SERVER (or --server) to tiny-ci's address"}
	}
	if o.Key == "" {
		o.Key = injectedKey
	}
	if o.Repo == "" {
		out, err := git("remote", "get-url", "origin")
		if err != nil {
			return &ExitError{ExitUsage, "no git remote named origin here; run this in the repository, or pass --repo owner/name"}
		}
		if o.Repo = repoFromRemote(out); o.Repo == "" {
			return &ExitError{ExitUsage, "cannot read owner/name from the origin remote; pass --repo owner/name"}
		}
	}
	if o.Branch == "" {
		out, err := git("branch", "--show-current")
		if err != nil || out == "" {
			return &ExitError{ExitUsage, "not on a branch; check out the pull request's branch, or pass --branch"}
		}
		o.Branch = out
	}
	if o.SHA == "" {
		o.SHA, _ = git("rev-parse", "HEAD")
	}
	return nil
}

func git(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(out)), err
}

var remoteRE = regexp.MustCompile(`[/:]([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)

// repoFromRemote reads owner/name off an https, ssh or proxied remote URL.
func repoFromRemote(remote string) string {
	m := remoteRE.FindStringSubmatch(strings.TrimSpace(remote))
	if m == nil {
		return ""
	}
	return m[1] + "/" + m[2]
}

// ---- the background process's state file ----

type sessionState struct {
	PID    int    `json:"pid"`
	ID     string `json:"id"`
	Server string `json:"server"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	// Env identifies the proxy and key the process was started with.
	Env   string `json:"env"`
	Phase string `json:"phase"`
	Ready bool   `json:"ready"`
	Error string `json:"error,omitempty"`
}

// sessionDir is private to the user: it holds the session's log.
func sessionDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "tiny-ci", "session")
	return dir, os.MkdirAll(dir, 0o700)
}

func readState(dir string) (sessionState, bool) {
	var st sessionState
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil || json.Unmarshal(raw, &st) != nil {
		return st, false
	}
	return st, sessionRunning(st.PID)
}

func (st sessionState) write(dir string) error {
	raw, _ := json.Marshal(st)
	tmp := filepath.Join(dir, "state.json.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "state.json"))
}

// sessionRunning: is pid one of our background processes? A reused pid
// must never be signalled.
func sessionRunning(pid int) bool {
	if !processAlive(pid) {
		return false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), "\x00session\x00run\x00")
}

func envFingerprint(key string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(proxyFromEnv()+"\x00"+key)))[:16]
}

// ---- start ----

// StartSession makes sure a session for the current branch is attached.
// Running it again is safe: it joins the one that is already there, and
// replaces one for another branch.
func StartSession(o SessionOptions) error {
	if err := o.Fill(); err != nil {
		return err
	}
	dir, err := sessionDir()
	if err != nil {
		return err
	}
	st, running := readState(dir)
	if running && (st.Server != o.Server || !strings.EqualFold(st.Repo, o.Repo) || st.Branch != o.Branch || st.Env != envFingerprint(o.Key)) {
		fmt.Fprintf(o.Out, "Ending the session for %s (%s)\n", st.Repo, st.Branch)
		if err := stopProcess(st.PID); err != nil {
			return err
		}
		running = false
	}
	if !running {
		var check backend.SessionCheck
		if err := o.get("/api/session/check", url.Values{"repo": {o.Repo}, "branch": {o.Branch}}, &check); err != nil {
			return err
		}
		if o.Image == "" {
			o.Image = check.Image
		}
		o.Repo = check.Repo
		if err := o.spawn(dir); err != nil {
			return err
		}
	}
	return o.awaitReady(dir)
}

// spawn starts `session run` in the background. The key travels in the
// environment, never on the command line.
func (o SessionOptions) spawn(dir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logf, err := os.OpenFile(filepath.Join(dir, "session.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	_ = os.Remove(filepath.Join(dir, "state.json"))
	cmd := exec.Command(exe, "session", "run", "--server", o.Server, "--repo", o.Repo, "--branch", o.Branch, "--image", o.Image)
	cmd.Env = append(os.Environ(), "TINY_CI_SESSION_KEY="+o.Key)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = logf, logf
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the session: %w", err)
	}
	st := sessionState{PID: cmd.Process.Pid, Server: o.Server, Repo: o.Repo, Branch: o.Branch, Env: envFingerprint(o.Key), Phase: "starting"}
	// The process writes its own state from here on; only fill the gap.
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		_ = st.write(dir)
	}
	go func() { _ = cmd.Wait() }() // reap it if it ends while we watch
	return nil
}

func (o SessionOptions) awaitReady(dir string) error {
	log := filepath.Join(dir, "session.log")
	shown := ""
	for deadline := time.Now().Add(o.Timeout); ; {
		st, running := readState(dir)
		switch {
		case st.Error != "":
			return fmt.Errorf("the session did not start: %s (log: %s)", st.Error, log)
		case !running:
			return fmt.Errorf("the session's process ended; see %s", log)
		case st.Ready:
			fmt.Fprintf(o.Out, "Attached: jobs of pull requests from %s (%s) run on this machine\n", st.Repo, st.Branch)
			return nil
		}
		if st.Phase != shown {
			fmt.Fprintln(o.Out, strings.ToUpper(st.Phase[:1])+st.Phase[1:]+"…")
			shown = st.Phase
		}
		if time.Now().After(deadline) {
			return &ExitError{ExitNotYet, "still getting ready (" + st.Phase + "); run `tiny-ci session start` again to keep waiting"}
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// ---- run (the background process) ----

// RunSession serves jobs until ctx ends, then removes what it started.
func RunSession(ctx context.Context, o SessionOptions) error {
	dir, err := sessionDir()
	if err != nil {
		return err
	}
	st := sessionState{
		PID: os.Getpid(), ID: randomHex(16), Server: o.Server, Repo: o.Repo, Branch: o.Branch,
		Env: envFingerprint(o.Key), Phase: "starting Docker",
	}
	fail := func(err error) error {
		st.Ready, st.Error = false, err.Error()
		_ = st.write(dir)
		return err
	}
	if err := st.write(dir); err != nil {
		return err
	}
	vm, cleanup, err := sessionVMs(ctx, o, dir, func(phase string) { st.Phase = phase; _ = st.write(dir) })
	if err != nil {
		return fail(err)
	}
	defer cleanup()

	st.Phase = "connecting to tiny-ci"
	_ = st.write(dir)
	host, _ := os.Hostname()
	ag := New(Config{
		Server: o.Server, Token: o.Key, Name: host, Slots: 1,
		Session: &SessionInfo{ID: st.ID, Repo: o.Repo, Branch: o.Branch},
		OnConnect: func(connected bool) {
			if st.Ready != connected {
				st.Ready = connected
				_ = st.write(dir)
			}
		},
	}, vm)
	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- ag.Run(runCtx) }()
	select {
	case err := <-done:
		return fail(err) // refused: a revoked key, or the repo's switch is off
	case <-ctx.Done():
		ag.Bye()
	}
	cancel()
	<-done
	_ = os.Remove(filepath.Join(dir, "state.json"))
	return nil
}

// sessionVMs prepares the machine: Docker, the proxy for containers, the
// job hook and the runner image. cleanup removes the jobs' containers.
func sessionVMs(ctx context.Context, o SessionOptions, dir string, phase func(string)) (VMManager, func(), error) {
	if os.Getenv("TINY_CI_FAKE_VMS") == "1" {
		return newFakeManager(), func() {}, nil
	}
	bin, err := ensureDocker(dir)
	if err != nil {
		return nil, nil, err
	}
	hook, err := writeHook(dir, o.Repo, o.Branch)
	if err != nil {
		return nil, nil, err
	}
	ca, err := copyCA(dir)
	if err != nil {
		return nil, nil, err
	}
	ip, err := bridgeIP(bin)
	if err != nil {
		return nil, nil, err
	}
	netw, err := startSessionNet(proxyFromEnv(), ip)
	if err != nil {
		return nil, nil, err
	}
	cpus, mem := jobLimits()
	m := newCLIManager(newDockerTool(dockerConfig{
		Bin: bin, Hook: hook, CA: ca, Proxy: netw.ProxyURL, CPUs: cpus, MemMB: mem,
	}))
	phase("downloading the runner image (about a minute the first time)")
	if err := m.prepare(ctx, o.Image); err != nil {
		netw.Close()
		return nil, nil, err
	}
	return m, func() {
		for _, name := range m.List() {
			_ = m.Destroy(context.Background(), name)
		}
		netw.Close()
	}, nil
}

// prepare fetches an image before the first job needs it.
func (m *cliManager) prepare(ctx context.Context, image string) error {
	for {
		_, err := m.ensureImage(ctx, imageOrDefault(image), "either")
		if err == nil || !strings.Contains(err.Error(), "still downloading") {
			return err
		}
	}
}

// copyCA copies the machine's CA bundle to where a container's user can
// read it. "" when the machine uses the ordinary certificates.
func copyCA(dir string) (string, error) {
	src := os.Getenv("SSL_CERT_FILE")
	if src == "" {
		return "", nil
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		return "", fmt.Errorf("read the machine's CA bundle: %w", err)
	}
	dst := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		return "", err
	}
	return dst, os.Chmod(dst, 0o644)
}

// ---- stop ----

// StopSession detaches. A job running here is ended with it.
func StopSession(o SessionOptions) error {
	dir, err := sessionDir()
	if err != nil {
		return err
	}
	st, running := readState(dir)
	if !running {
		fmt.Fprintln(o.Out, "No session is attached.")
		return nil
	}
	if err := stopProcess(st.PID); err != nil {
		return err
	}
	fmt.Fprintf(o.Out, "Detached from %s (%s)\n", st.Repo, st.Branch)
	return nil
}

func stopProcess(pid int) error {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return err
	}
	for range 90 {
		if !sessionRunning(pid) {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("the session (process %d) is still shutting down", pid)
}

// ---- wait ----

// waitSettle: how long every known job must stay finished before the
// commit counts as done, so a job that `needs` another has time to appear.
var waitSettle = 20 * time.Second

var waitPoll = 5 * time.Second

// WaitJobs waits for the current commit's tiny-ci jobs, wherever they run.
func WaitJobs(o SessionOptions) error {
	if err := o.Fill(); err != nil {
		return err
	}
	if o.SHA == "" {
		return &ExitError{ExitUsage, "no commit here; run this in the repository, or pass --sha"}
	}
	deadline := time.Now().Add(o.Timeout)
	shown := map[int64]string{}
	var status backend.SessionStatus
	var doneSince time.Time
	for {
		var next backend.SessionStatus
		err := o.get("/api/session/status", url.Values{"repo": {o.Repo}, "sha": {o.SHA}}, &next)
		if refused := (*refusedError)(nil); errors.As(err, &refused) {
			return err
		}
		if err == nil { // otherwise: a blip, ask again
			status = next
			for _, j := range status.Jobs {
				if line := jobLine(j); shown[j.GithubJobID] != line {
					fmt.Fprintln(o.Out, line)
					shown[j.GithubJobID] = line
				}
			}
			switch {
			case count(status.Jobs, "pending") > 0 || len(status.Jobs) == 0:
				doneSince = time.Time{}
			case doneSince.IsZero():
				doneSince = time.Now()
			case time.Since(doneSince) >= waitSettle:
				if n := count(status.Jobs, "failed"); n > 0 {
					return &ExitError{ExitJobsFailed, failureHelp(o.Repo, status.Jobs, n)}
				}
				fmt.Fprintf(o.Out, "All %d tiny-ci jobs passed for %.7s\n", len(status.Jobs), o.SHA)
				return nil
			}
		}
		if time.Now().After(deadline) {
			switch {
			case err != nil:
				return &ExitError{ExitNotYet, "could not reach tiny-ci: " + err.Error()}
			case len(status.Jobs) == 0:
				return &ExitError{ExitNotYet, fmt.Sprintf("tiny-ci has seen no jobs for %.7s: is it pushed, with a pull request open?", o.SHA)}
			}
			return &ExitError{ExitNotYet, "still running; run `tiny-ci session wait` again to keep waiting"}
		}
		time.Sleep(waitPoll)
	}
}

func count(jobs []backend.SessionJob, result string) int {
	n := 0
	for _, j := range jobs {
		if j.Result == result {
			n++
		}
	}
	return n
}

func jobLine(j backend.SessionJob) string {
	line := j.Name + ": "
	switch {
	case j.Result != "pending":
		line += j.Result
		if j.Result == "failed" && j.Conclusion != "" && j.Conclusion != "failure" {
			line += " (" + j.Conclusion + ")"
		} else if j.Conclusion == "" && j.Note != "" {
			line += " (" + j.Note + ")"
		}
	default:
		line += strings.ReplaceAll(j.State, "_", " ")
	}
	if j.Host != "" {
		line += " on " + j.Host
	}
	return line
}

func failureHelp(repo string, jobs []backend.SessionJob, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d of %d tiny-ci jobs failed. Read a job's log with:", n, len(jobs))
	for _, j := range jobs {
		if j.Result == "failed" {
			fmt.Fprintf(&b, "\n  gh api repos/%s/actions/jobs/%d/logs   # %s", repo, j.GithubJobID, j.Name)
		}
	}
	return b.String()
}

// get calls one of the control plane's session endpoints.
func (o SessionOptions) get(path string, query url.Values, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.Server+path+"?"+query.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+o.Key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach tiny-ci: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return json.Unmarshal(body, out)
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return &refusedError{status: resp.StatusCode, msg: strings.TrimSpace(string(body))}
	}
	return fmt.Errorf("tiny-ci answered %d", resp.StatusCode)
}
