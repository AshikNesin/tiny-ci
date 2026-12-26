package srv

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/ashiknesin/tiny-ci/db"
)

// Server is the tiny-ci control plane (PRD §10): webhooks, router,
// scheduler, agent hub, dashboard.
type Server struct {
	DB       *sql.DB
	Hostname string
	baseURL  string

	uiFS fs.FS // built React UI; nil = the copy embedded from web/dist

	// GitHub API and web hosts (tests point them at a fake), the outbound
	// client and in-memory installation tokens.
	githubAPI    string
	githubWeb    string
	githubHTTP   *http.Client
	githubTokens githubTokenCache

	// exe.dev backend plumbing (tests point exedevBase at a fake).
	exedevBase      string
	exedevHTTP      *http.Client
	exedevRateCents int64 // cents per VM-hour for spend tracking; 0 = off

	// ssh.gift backend plumbing (tests point these at an in-process SSH server).
	sshgiftAddr    string
	sshgiftHostKey string

	scheduler *scheduler
	hub       *agentHub

	// loginLimiter throttles wrong admin passwords per client (ratelimit.go).
	loginLimiter *attemptLimiter

	// demo mode: a fake GitHub and fake VMs animate the dashboard (dev.go).
	demo bool
}

// Options configures a Server at construction time.
type Options struct {
	DBPath   string // sqlite database path
	Hostname string
	BaseURL  string // public base URL (webhooks, GitHub redirects)
	UI       fs.FS  // optional: serve this UI build instead of the embedded one
	Demo     bool   // dev/demo mode: fake GitHub, fake VMs, animated jobs
}

func New(opt Options) (*Server, error) {
	s := &Server{
		Hostname: opt.Hostname,
		baseURL:  opt.BaseURL,
		uiFS:     opt.UI,
		demo:     opt.Demo,
		// 5 wrong passwords in a row, then one more every 12 s.
		loginLimiter: newAttemptLimiter(5, 12*time.Second),
		githubAPI:    defaultGithubAPI,
		githubWeb:    defaultGithubWeb,
		githubHTTP: &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		exedevBase: "https://exe.dev",
		exedevHTTP: &http.Client{Timeout: 120 * time.Second},
	}
	if s.demo {
		// Dev secrets so sealing works without configuration.
		_ = os.Setenv("ALLOW_PLAINTEXT_CREDS", "1")
	}
	if rate := os.Getenv("TINY_CI_EXEDEV_RATE_CENTS"); rate != "" {
		if n, err := strconv.ParseInt(rate, 10, 64); err == nil && n > 0 {
			s.exedevRateCents = n
		}
	}
	if err := s.setUpDatabase(opt.DBPath); err != nil {
		return nil, err
	}
	s.hub = newAgentHub(s)
	s.scheduler = newScheduler(s, s.hub)
	if opt.Demo {
		if err := s.startDemo(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Start runs the background loops (scheduler); Serve calls it.
func (s *Server) Start() { s.scheduler.start() }

func (s *Server) Stop() { s.scheduler.stop() }

func (s *Server) setUpDatabase(dbPath string) error {
	wdb, err := db.Open(dbPath)
	if err != nil {
		return fmt.Errorf("failed to open db: %w", err)
	}
	s.DB = wdb
	if err := db.RunMigrations(wdb); err != nil {
		return fmt.Errorf("failed to run migrations: %w", err)
	}
	if err := s.seedProviderPresets(); err != nil {
		return fmt.Errorf("seed providers: %w", err)
	}
	return nil
}

// Serve runs the HTTP server with the configured routes until ctx ends, then
// lets requests in flight finish. Jobs outlive it: their runners talk to
// GitHub directly, and the next start picks them up from the database.
func (s *Server) Serve(ctx context.Context, addr string) error {
	s.Start()
	defer s.Stop()
	stype := "exedev + sshgift + agent"
	if s.demo {
		stype = "demo (fake GitHub + fake VMs)"
	}
	slog.Info("starting tiny-ci", "addr", addr, "backends", stype, "base-url", s.baseURL)
	srv := &http.Server{
		Addr:    addr,
		Handler: s.handler(),
		// Bound slow clients; no read/write deadline because the agent
		// WebSocket is long-lived.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	slog.Info("stopping tiny-ci")
	grace, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(grace); err != nil {
		_ = srv.Close()
		return fmt.Errorf("stopped with requests still running: %w", err)
	}
	return nil
}
