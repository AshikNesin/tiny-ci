// tiny-ci: your own GitHub Actions runners, one fresh machine per job.
//
// serve   the control plane (webhooks, router, scheduler, dashboard)
// agent   the Mac-side agent (dials out, creates per-job VMs)
// join    exchange a dashboard join code for an agent token
// session run a pull request's jobs on the machine its coding agent uses
// version print the version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ashiknesin/tiny-ci/agent"
	"github.com/ashiknesin/tiny-ci/srv"
)

var version = "0.1.0"

// envOr lets each flag be overridden by an environment variable:
// TINY_CI_<UPPERCASE_NAME>. Flags win when both are given explicitly.
func envOr(k, def string) string {
	if v := os.Getenv(k); strings.TrimSpace(v) != "" {
		return v
	}
	return def
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code := 1
		if e := (*agent.ExitError)(nil); errors.As(err, &e) {
			code = e.Code
		}
		os.Exit(code)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "serve":
		return cmdServe(args[1:])
	case "agent":
		return cmdAgent(args[1:])
	case "join":
		return cmdJoin(args[1:])
	case "session":
		return cmdSession(args[1:])
	case "version":
		fmt.Println("tiny-ci " + version)
		return nil
	case "help", "-h", "--help":
		return usage()
	default:
		return usage()
	}
}

func usage() error {
	fmt.Fprint(os.Stderr, `tiny-ci — your own GitHub Actions runners, one fresh machine per job

Usage:
  tiny-ci serve [flags]        run the control plane
  tiny-ci agent [flags]        run the Mac agent
  tiny-ci join <code> [flags]  exchange a join code for an agent token
                               (also: tiny-ci agent join <code> [flags])
  tiny-ci session start|wait|stop
                               run a pull request's jobs on this machine
                               (in a cloud coding session)
  tiny-ci version

Serve flags:
  -listen     address to listen on (env TINY_CI_LISTEN, default :9700)
  -db         sqlite database path (default db.sqlite3)
  -base-url   public https URL GitHub reaches (env TINY_CI_BASE_URL)
  -demo       animate the dashboard with a fake GitHub and fake VMs

Agent flags:
  -config     agent config path (default ~/.config/tiny-ci/agent.json)
  -fake       fake VMs (development; also TINY_CI_FAKE_VMS=1)
  -slots      concurrent VM slots on this machine
  -vm-tool    auto, container or orbstack (env TINY_CI_VM_TOOL; default:
              "vm_tool" in the config, then auto: Apple's container if
              installed, otherwise OrbStack)

Join flags:
  -server     control plane base URL (required; env TINY_CI_SERVER)
  -name       machine name shown in the dashboard (default: hostname)
  -install    also install the launchd service (macOS)
  -config     where to store the token (default ~/.config/tiny-ci/agent.json)

Session commands (run them in the repository, on the pull request's branch):
  start       attach this machine; returns once it is ready, or with exit
              code 3 when it needs longer (run it again)
  wait        wait for the current commit's tiny-ci jobs; exit code 0: all
              passed, 1: one failed, 3: not finished yet (run it again)
  stop        detach; a job running here is ended

Session flags:
  -server     control plane base URL (env TINY_CI_SERVER)
  -timeout    how long start and wait may take (default 9m)
  -repo, -branch, -sha   default: the git checkout's
  The session key is read from TINY_CI_SESSION_KEY. Without it, the
  environment's network secret for the server is expected to supply it.
`)
	return nil
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", envOr("TINY_CI_LISTEN", ":9700"), "address to listen on")
	dbPath := fs.String("db", "db.sqlite3", "sqlite database path")
	baseURL := fs.String("base-url", envOr("TINY_CI_BASE_URL", "http://localhost:9700"), "public base URL for webhooks and GitHub redirects")
	demo := fs.Bool("demo", false, "dev mode: fake GitHub, fake VMs, animated jobs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *demo && !flagSet(fs, "db") {
		// Never the production default: the demo seeds fake credentials.
		*dbPath = filepath.Join(os.TempDir(), "tinyci-demo.sqlite3")
	}
	hostname, err := os.Hostname()
	if err != nil {
		hostname = "unknown"
	}
	server, err := srv.New(srv.Options{
		DBPath: *dbPath, Hostname: hostname, BaseURL: *baseURL, Demo: *demo,
	})
	if err != nil {
		return fmt.Errorf("create server: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		server.Stop()
	}()
	return server.Serve(*listen)
}

func cmdAgent(args []string) error {
	// `tiny-ci agent join <code>` is the spelling the dashboard and the
	// PRD show; it is the same command as `tiny-ci join <code>`.
	if len(args) > 0 && args[0] == "join" {
		return cmdJoin(args[1:])
	}
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	configPath := fs.String("config", agent.DefaultConfigPath(), "agent config path")
	fake := fs.Bool("fake", false, "use fake VMs (development)")
	slots := fs.Int("slots", 0, "concurrent VM slots on this machine (default: agent.json, else 2)")
	vmTool := fs.String("vm-tool", envOr("TINY_CI_VM_TOOL", ""), "auto, container or orbstack (default: agent.json, then auto)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := agent.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	// Only an explicit --slots overrides agent.json: the launchd service
	// passes none, so the file is where a Mac's slot count is set.
	if flagSet(fs, "slots") && *slots > 0 {
		cfg.Slots = *slots
	}
	if *fake {
		_ = os.Setenv("TINY_CI_FAKE_VMS", "1")
	}
	if *vmTool != "" {
		cfg.VMTool = *vmTool
	}
	vm, err := agent.NewVMManager(cfg.VMTool)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Printf("tiny-ci agent %s: serving %s (slots: %d)\n", version, cfg.Server, cfg.Slots)
	return agent.New(cfg, vm).Run(ctx)
}

func cmdJoin(args []string) error {
	fs := flag.NewFlagSet("join", flag.ExitOnError)
	server := fs.String("server", envOr("TINY_CI_SERVER", ""), "control plane base URL")
	name := fs.String("name", "", "machine name shown in the dashboard")
	install := fs.Bool("install", false, "also install the launchd service (macOS)")
	configPath := fs.String("config", agent.DefaultConfigPath(), "agent config path")
	// The flag package stops at the first positional argument, so parse
	// again after the code: `join <code> --server … --install` (the order
	// the README shows) works as well as flags-first.
	code := ""
	for {
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		if code == "" {
			code = fs.Arg(0)
		}
		args = fs.Args()[1:]
	}
	return agent.Join(*server, code, *name, *configPath, *install)
}

func cmdSession(args []string) error {
	if len(args) == 0 {
		return &agent.ExitError{Code: agent.ExitUsage, Msg: "usage: tiny-ci session start|wait|stop"}
	}
	fs := flag.NewFlagSet("session "+args[0], flag.ExitOnError)
	o := agent.SessionOptions{Key: os.Getenv("TINY_CI_SESSION_KEY"), Out: os.Stdout}
	fs.StringVar(&o.Server, "server", envOr("TINY_CI_SERVER", ""), "control plane base URL")
	fs.StringVar(&o.Repo, "repo", "", "owner/name (default: the origin remote)")
	fs.StringVar(&o.Branch, "branch", "", "the pull request's branch (default: the current one)")
	fs.StringVar(&o.SHA, "sha", "", "commit to wait for (default: HEAD)")
	fs.StringVar(&o.Image, "image", "", "runner image to fetch (default: the default profile's)")
	fs.DurationVar(&o.Timeout, "timeout", 9*time.Minute, "how long to wait")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "start":
		return agent.StartSession(o)
	case "wait":
		return agent.WaitJobs(o)
	case "stop":
		return agent.StopSession(o)
	case "run": // the background process start leaves behind
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return agent.RunSession(ctx, o)
	}
	return &agent.ExitError{Code: agent.ExitUsage, Msg: "unknown session command " + args[0] + "; use start, wait or stop"}
}

// flagSet reports whether name was given on the command line.
func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}
