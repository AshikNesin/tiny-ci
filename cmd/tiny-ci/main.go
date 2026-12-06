// tiny-ci: your own GitHub Actions runners, one fresh machine per job.
//
// serve   the control plane (webhooks, router, scheduler, dashboard)
// agent   the Mac-side agent (dials out, creates per-job VMs)
// join    exchange a dashboard join code for an agent token
// version print the version
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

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
		os.Exit(1)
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

Join flags:
  -server     control plane base URL (required)
  -name       machine name shown in the dashboard (default: hostname)
  -install    also install the launchd service (macOS)
  -config     where to store the token (default ~/.config/tiny-ci/agent.json)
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
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	configPath := fs.String("config", agent.DefaultConfigPath(), "agent config path")
	fake := fs.Bool("fake", false, "use fake VMs (development)")
	slots := fs.Int("slots", 2, "concurrent VM slots on this machine")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := agent.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	if *slots > 0 {
		cfg.Slots = *slots
	}
	if *fake {
		_ = os.Setenv("TINY_CI_FAKE_VMS", "1")
	}
	vm, err := agent.NewVMManager()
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
	server := fs.String("server", "", "control plane base URL")
	name := fs.String("name", "", "machine name shown in the dashboard")
	install := fs.Bool("install", false, "also install the launchd service (macOS)")
	configPath := fs.String("config", agent.DefaultConfigPath(), "agent config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	code := ""
	if fs.NArg() > 0 {
		code = fs.Arg(0)
	}
	return agent.Join(*server, code, *name, *configPath, *install)
}
