package agent

// The cloud session's vmManager: each job is a container on the session's
// own Docker engine (docs/cloud-sessions.md). The machine reaches the
// internet only through an HTTPS proxy on its loopback, with its own CA,
// so a job container gets that proxy (sessionNet forwards to it from the
// Docker bridge) and that CA.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
)

const (
	dockerLabel   = "dev.tinyci.session=1"
	dockerStart   = 30 * time.Second
	containerCA   = "/etc/tinyci/ca.crt"
	containerHook = "/etc/tinyci/job-started.sh"
)

// caEnvVars: where common tools look for a CA bundle.
var caEnvVars = []string{
	"SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO",
	"REQUESTS_CA_BUNDLE", "PIP_CERT", "AWS_CA_BUNDLE", "DENO_CERT", "NIX_SSL_CERT_FILE",
}

// dockerConfig is what every job container of a session is started with.
type dockerConfig struct {
	Bin   string
	Hook  string // host path of the job-started script (session_hook.go)
	CA    string // host path of the CA bundle; "" when there is none
	Proxy string // proxy URL as a container reaches it; "" when there is none
	CPUs  int    // most CPUs and memory one job may have
	MemMB int
}

// dockerRunArgs builds the `docker run` invocation. The JIT config is
// passed by name only, so it never appears on a command line.
func dockerRunArgs(cfg dockerConfig, spec backend.Spec, platform string) (args, env []string) {
	args = []string{"run", "--rm", "--name", spec.Name, "--label", dockerLabel}
	if platform != "" {
		args = append(args, "--platform", platform)
	}
	// A profile may ask for more than this machine has; Docker refuses that.
	if n := atMost(spec.CPU, cfg.CPUs); n > 0 {
		args = append(args, "--cpus", strconv.Itoa(n))
	}
	if n := atMost(spec.MemoryMB, cfg.MemMB); n > 0 {
		args = append(args, "--memory", fmt.Sprintf("%dm", n))
	}
	args = append(args, "--volume", cfg.Hook+":"+containerHook+":ro",
		"--env", "ACTIONS_RUNNER_HOOK_JOB_STARTED="+containerHook)
	if cfg.Proxy != "" {
		for _, k := range []string{"https_proxy", "HTTPS_PROXY"} {
			args = append(args, "--env", k+"="+cfg.Proxy)
		}
		// Everything but the container itself goes through the proxy: it has
		// no other way out, whatever the machine's own no_proxy lists.
		for _, k := range []string{"no_proxy", "NO_PROXY"} {
			args = append(args, "--env", k+"=localhost,127.0.0.1,::1")
		}
	}
	if cfg.CA != "" {
		args = append(args, "--volume", cfg.CA+":"+containerCA+":ro")
		for _, k := range caEnvVars {
			args = append(args, "--env", k+"="+containerCA)
		}
	}
	args = append(args, "--env", jitEnvVar, imageOrDefault(spec.Image))
	args = append(args, runnerCommand...)
	return args, []string{jitEnvVar + "=" + spec.JITConfig}
}

// atMost is want capped at limit; 0 means unset for either.
func atMost(want, limit int) int {
	if limit > 0 && (want <= 0 || want > limit) {
		return limit
	}
	return want
}

func newDockerTool(cfg dockerConfig) cliTool {
	return cliTool{
		name: "docker",
		bin:  cfg.Bin,
		runArgs: func(spec backend.Spec, _, platform string) ([]string, []string) {
			return dockerRunArgs(cfg, spec, platform)
		},
		list: func(ctx context.Context) ([]string, error) {
			out, err := exec.CommandContext(ctx, cfg.Bin, "ps", "--all",
				"--filter", "label="+dockerLabel, "--format", "{{.Names}}").Output()
			if err != nil {
				return nil, err
			}
			return strings.Fields(string(out)), nil
		},
		rmArgs: func(id string) []string { return []string{"rm", "--force", id} },
		inspectArgs: func(image string) []string {
			return []string{"image", "inspect", "--format", "{{.Os}}/{{.Architecture}}", image}
		},
		pullArgs: func(image, platform string) []string {
			args := []string{"pull", "--quiet"}
			if platform != "" {
				args = append(args, "--platform", platform)
			}
			return append(args, image)
		},
		health: func() string {
			if dockerReachable(cfg.Bin) {
				return "ok"
			}
			return "broken"
		},
		ownedOnly: true,
		// The machine lives for hours and its disk is small: use the image
		// it has.
		noRefresh: true,
	}
}

func dockerReachable(bin string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, bin, "version", "--format", "{{.Server.Version}}").Run() == nil
}

// ensureDocker finds the docker CLI and starts the engine if it is not
// running (a cloud session has it installed but stopped). The engine keeps
// running after the session stops: other containers may use it by then.
func ensureDocker(logDir string) (string, error) {
	bin, err := exec.LookPath("docker")
	if err != nil {
		return "", fmt.Errorf("docker is not installed on this machine")
	}
	if dockerReachable(bin) {
		return bin, nil
	}
	dockerd, err := exec.LookPath("dockerd")
	if err != nil {
		return "", fmt.Errorf("docker is not running and dockerd is not installed")
	}
	logPath := filepath.Join(logDir, "dockerd.log")
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer logf.Close()
	cmd := exec.Command(dockerd)
	cmd.Stdout, cmd.Stderr = logf, logf
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start dockerd: %w", err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	for deadline := time.Now().Add(dockerStart); time.Now().Before(deadline); {
		if dockerReachable(bin) {
			return bin, nil
		}
		select {
		case <-exited:
			return "", fmt.Errorf("dockerd did not start; see %s", logPath)
		case <-time.After(500 * time.Millisecond):
		}
	}
	return "", fmt.Errorf("dockerd is not answering after %s; see %s", dockerStart, logPath)
}

// sessionNet is a job container's way out: when the machine's proxy listens
// on loopback, which a container cannot reach, a forwarder on the Docker
// bridge passes connections on to it. Only containers on this machine can
// reach the bridge address.
type sessionNet struct {
	ln net.Listener
	// ProxyURL is what containers use ("" when the machine has no proxy).
	ProxyURL string
}

// proxyFromEnv is the machine's HTTPS proxy ("" for none).
func proxyFromEnv() string {
	if v := os.Getenv("https_proxy"); v != "" {
		return v
	}
	return os.Getenv("HTTPS_PROXY")
}

func startSessionNet(proxy, listenIP string) (*sessionNet, error) {
	if proxy == "" {
		return &sessionNet{}, nil
	}
	u, err := url.Parse(proxy)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("cannot read the machine's https_proxy setting")
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return &sessionNet{ProxyURL: proxy}, nil // reachable as it is
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	target := net.JoinHostPort(host, port)
	ln, err := net.Listen("tcp", net.JoinHostPort(listenIP, "0"))
	if err != nil {
		return nil, fmt.Errorf("forward to the machine's proxy: %w", err)
	}
	u.Host = ln.Addr().String()
	n := &sessionNet{ln: ln, ProxyURL: u.String()}
	go n.serve(target)
	return n, nil
}

func (n *sessionNet) serve(target string) {
	for {
		c, err := n.ln.Accept()
		if err != nil {
			return
		}
		go forward(c, target)
	}
}

func forward(c net.Conn, target string) {
	defer c.Close()
	up, err := net.DialTimeout("tcp", target, 10*time.Second)
	if err != nil {
		slog.Warn("session: proxy unreachable", "error", err)
		return
	}
	defer up.Close()
	// Each direction ends on its own: a client may finish sending long
	// before the answer is complete.
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if t, ok := dst.(*net.TCPConn); ok {
			_ = t.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(up, c)
	go pipe(c, up)
	<-done
	<-done
}

func (n *sessionNet) Close() {
	if n.ln != nil {
		_ = n.ln.Close()
	}
}

// bridgeIP is the machine's own address on Docker's default network.
func bridgeIP(bin string) (string, error) {
	out, err := exec.Command(bin, "network", "inspect", "bridge",
		"--format", "{{(index .IPAM.Config 0).Gateway}}").Output()
	ip := strings.TrimSpace(string(out))
	if err != nil || net.ParseIP(ip) == nil {
		return "", fmt.Errorf("cannot find Docker's bridge network address")
	}
	return ip, nil
}

// jobLimits leaves the agent itself a CPU and a quarter of the memory.
func jobLimits() (cpus, memMB int) {
	cpus = max(1, runtime.NumCPU()-1)
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return cpus, 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
			if kb, err := strconv.Atoi(f[1]); err == nil {
				return cpus, kb / 1024 * 3 / 4
			}
		}
	}
	return cpus, 0
}
