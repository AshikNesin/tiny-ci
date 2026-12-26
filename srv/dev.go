package srv

// Demo mode (`tiny-ci serve -demo`): a fake GitHub API, a fake exe.dev
// backend (per-job timers instead of VMs), a real in-process agent with
// fake VMs connected through the real hub, and a simulator that feeds
// signed webhooks through the real intake. Everything the dashboard shows
// is produced by the real pipeline — just with no GitHub, no Mac and no
// exe.dev behind it. Nothing in this file runs in production mode.

import (
	"bytes"
	"context"
	"crypto/hmac"
	cryptorand "crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/ashiknesin/tiny-ci/agent"
	"github.com/ashiknesin/tiny-ci/backend"
	"github.com/ashiknesin/tiny-ci/backend/fake"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

const (
	demoWebhookSecret = "demo-webhook-secret"
	demoAgentToken    = "tci_agent_demo0000000000000000000000000000"
	demoAdminPassword = "demo-password"
	demoSessionKey    = "tcs_demo0000000000000000000000000000000000"
	demoSessionID     = "de30000000000000000000000000de30"
	demoSessionBranch = "claude/fix-login"
)

// demoDBKey marks a database the demo created (config table).
const demoDBKey = "demo_database"

// claimDemoDB refuses a database that holds real setup (an admin
// password or a GitHub App) unless the demo created it, and marks a fresh
// one as the demo's.
func (s *Server) claimDemoDB() error {
	ctx := context.Background()
	q := dbgen.New(s.DB)
	if v, err := q.GetConfig(ctx, demoDBKey); err == nil && v == "1" {
		return nil
	}
	_, appErr := q.GetGithubApp(ctx)
	if !s.setupNeeded() || appErr == nil {
		return errors.New("refusing to run the demo on a database with real setup (admin password or GitHub App): " +
			"the demo would replace its GitHub App credentials; point -db at a scratch file")
	}
	return s.setConfig(ctx, demoDBKey, "1")
}

// demoRepo is one repository the fake GitHub serves.
type demoRepo struct {
	ID            int64
	Owner, Name   string
	Visibility    string
	DefaultBranch string
}

var demoRepos = []demoRepo{
	{ID: 500001, Owner: "ashiknesin", Name: "tiny-ci", Visibility: "private", DefaultBranch: "main"},
	{ID: 500002, Owner: "ashiknesin", Name: "release-hub", Visibility: "private", DefaultBranch: "main"},
	{ID: 500003, Owner: "ashiknesin", Name: "playground", Visibility: "public", DefaultBranch: "main"},
}

// startDemo wires the fake GitHub, seeds the database, starts the
// in-process agent and the job simulator.
func (s *Server) startDemo() error {
	// 0. The demo overwrites the GitHub App and seeds a well-known agent
	// token: only ever on a database the demo itself created.
	if err := s.claimDemoDB(); err != nil {
		return err
	}
	// Fake VMs stand in for exe.dev; the Mac is a real in-process agent.
	s.scheduler.backends.factory = func(row dbgen.Backend) (backend.Backend, error) {
		if row.Kind == "exedev" || row.Kind == "sshgift" {
			return fake.New(fake.Options{RunSeconds: 9, Slots: int(row.Slots)}), nil
		}
		return s.productionBackends(row)
	}
	// 1. Fake GitHub API (its key backs the sealed app credentials).
	key, err := rsa.GenerateKey(cryptorand.Reader, 2048)
	if err != nil {
		return err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	sealedKey, err := encryptSecret(pemBytes)
	if err != nil {
		return err
	}
	sealedWebhook, err := encryptSecret([]byte(demoWebhookSecret))
	if err != nil {
		return err
	}
	fakeGH := newFakeGithub()
	s.githubAPI = fakeGH.URL
	s.githubWeb = fakeGH.URL

	// 2. Seed: the app, installation, repos, profiles, backends, routes,
	// an agent and an admin password.
	q := dbgen.New(s.DB)
	if _, err := q.InsertGithubApp(context.Background(), dbgen.InsertGithubAppParams{
		AppID: 99001, Slug: "tiny-ci-demo", PrivateKey: sealedKey, WebhookSecret: sealedWebhook,
	}); err != nil {
		return err
	}
	if _, err := q.UpsertInstallation(context.Background(), dbgen.UpsertInstallationParams{
		ID: 900001, AccountLogin: "ashiknesin", AccountType: "User",
	}); err != nil {
		return err
	}
	for _, r := range demoRepos {
		if err := upsertRepo(context.Background(), q, 900001, githubRepo{
			ID: r.ID, FullName: r.Owner + "/" + r.Name,
			Owner: r.Owner, Name: r.Name, Visibility: r.Visibility, DefaultBranch: r.DefaultBranch,
		}); err != nil {
			return err
		}
	}
	if err := seedDemoConfig(q); err != nil {
		return err
	}

	// 3. The mux the demo talks to (the same routes Serve will mount).
	mux := s.routes()
	internal := httptest.NewServer(mux)

	// 4. A real agent with fake VMs, connected through the real hub.
	ag := agent.New(agent.Config{
		Server: internal.URL, Token: demoAgentToken, Name: "mac-mini.local", Slots: 3,
	}, agent.NewFakeManager())
	go func() {
		if err := ag.Run(context.Background()); err != nil {
			slog.Warn("demo: agent stopped", "error", err)
		}
	}()

	// A coding agent's cloud session on release-hub, the same way.
	if err := seedDemoSession(q); err != nil {
		return err
	}
	session := agent.New(agent.Config{
		Server: internal.URL, Token: demoSessionKey, Name: "claude-cloud", Slots: 1,
		Session: &agent.SessionInfo{ID: demoSessionID, Repo: demoSessionRepo.Owner + "/" + demoSessionRepo.Name, Branch: demoSessionBranch},
	}, agent.NewFakeManager())
	go func() {
		if err := session.Run(context.Background()); err != nil {
			slog.Warn("demo: session stopped", "error", err)
		}
	}()

	// 5. History + the simulator.
	if err := seedDemoHistory(s.DB); err != nil {
		return err
	}
	go runDemoSimulator(s, mux, fakeGH)
	slog.Info("demo mode: fake GitHub + fake VMs; sign in with password " + demoAdminPassword)
	return nil
}

var demoSessionRepo = demoRepos[1]

func seedDemoSession(q *dbgen.Queries) error {
	ctx := context.Background()
	repo, err := q.GetRepo(ctx, demoSessionRepo.ID)
	if err != nil {
		return err
	}
	if err := q.UpdateRepoSettings(ctx, dbgen.UpdateRepoSettingsParams{
		ForkPolicy: repo.ForkPolicy, AllowHost: repo.AllowHost, CacheWriteBranches: repo.CacheWriteBranches,
		AllowedProfiles: repo.AllowedProfiles, ConcurrencyLimit: repo.ConcurrencyLimit, AllowSessions: 1, ID: repo.ID,
	}); err != nil {
		return err
	}
	if _, err := q.GetSessionKeyByHash(ctx, hashToken(demoSessionKey)); err == nil {
		return nil // seeded by an earlier run
	}
	_, err = q.CreateSessionKey(ctx, dbgen.CreateSessionKeyParams{
		Name: "Claude cloud", KeyHash: hashToken(demoSessionKey), RepoIds: fmt.Sprintf("[%d]", repo.ID),
	})
	return err
}

func seedDemoConfig(q *dbgen.Queries) error {
	ctx := context.Background()
	if hash, err := q.GetConfig(ctx, "admin_password_hash"); err != nil || hash == "" {
		b, err := bcrypt.GenerateFromPassword([]byte(demoAdminPassword), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		if err := q.SetConfig(ctx, dbgen.SetConfigParams{Key: "admin_password_hash", Value: string(b), UpdatedAt: time.Now()}); err != nil {
			return err
		}
	}
	// Profiles.
	profiles := []dbgen.UpsertProfileParams{
		{Name: "default", Description: "Linux, either arch — fits most jobs", Arch: "either", Cpu: 4, MemoryMb: 8192, DiskGb: 20, MaxJobMinutes: 60, Image: "ghcr.io/ashiknesin/tinyci-runner:linux-either"},
		{Name: "large", Description: "8 vCPU / 16 GB for heavy builds", Arch: "either", Cpu: 8, MemoryMb: 16384, DiskGb: 40, MaxJobMinutes: 90, Image: "ghcr.io/ashiknesin/tinyci-runner:linux-large"},
		{Name: "arm64", Description: "arm64 native builds and multi-arch images", Arch: "arm64", Cpu: 4, MemoryMb: 8192, DiskGb: 20, MaxJobMinutes: 60, Image: "ghcr.io/ashiknesin/tinyci-runner:linux-arm64"},
	}
	for _, p := range profiles {
		if _, err := q.UpsertProfile(ctx, p); err != nil {
			return err
		}
	}
	if rows, err := q.ListBackends(ctx); err == nil && len(rows) == 0 {
		// Backends: an exe.dev sandbox + a Mac mini.
		res, err := q.CreateBackend(ctx, dbgen.CreateBackendParams{
			Kind: "exedev", Name: "exe.dev sandbox", Slots: 8, Arch: "either", SpendCapCents: 2000,
			SealedToken: strPtr("plain:ZGVtby10b2tlbg=="),
		})
		if err != nil {
			return err
		}
		exedevID, _ := res.LastInsertId()
		res, err = q.CreateBackend(ctx, dbgen.CreateBackendParams{
			Kind: "agent", Name: "Mac mini", Slots: 3, Arch: "arm64",
		})
		if err != nil {
			return err
		}
		macID, _ := res.LastInsertId()
		if _, err := q.CreateAgent(ctx, dbgen.CreateAgentParams{
			BackendID: macID, Name: "mac-mini.local", TokenHash: hashToken(demoAgentToken),
		}); err != nil {
			return err
		}
		// The PRD §3 default rules: public → exe.dev; release-hub large →
		// exe.dev; private → Mac first, overflow after 60 s.
		rules := []struct {
			position                  int64
			repo, visibility, profile string
			backends                  string
			overflow                  int64
		}{
			{0, "", "public", "", fmt.Sprintf(`[{"backendId":%d,"slots":0}]`, exedevID), 0},
			{1, "ashiknesin/release-hub", "private", "large", fmt.Sprintf(`[{"backendId":%d,"slots":0}]`, exedevID), 0},
			{2, "", "private", "", fmt.Sprintf(`[{"backendId":%d,"slots":0},{"backendId":%d,"slots":0}]`, macID, exedevID), 60},
		}
		for _, rule := range rules {
			if _, err := q.CreateRoute(ctx, dbgen.CreateRouteParams{
				Position: rule.position, MatchRepo: rule.repo, MatchVisibility: rule.visibility,
				MatchProfile: rule.profile, BackendsJson: rule.backends, OverflowWaitSeconds: rule.overflow,
				Strategy: "ordered", ProvidersJson: "[]",
			}); err != nil {
				return err
			}
		}
	}
	// Demo: turn on a few free-tier providers and round-robin the private rule
	// so the dashboard shows the pool. Direct runs-on: tiny-ci jobs still
	// only use local hosts; relay jobs can land on a provider.
	if rows, err := q.ListProviders(ctx); err == nil {
		for _, p := range rows {
			if p.Slug == "groundbox" || p.Slug == "runloft" || p.Slug == "checklane" {
				_ = q.SetProviderEnabled(ctx, dbgen.SetProviderEnabledParams{Enabled: 1, ID: p.ID})
			}
			if p.Slug == "groundbox" {
				_ = q.AddProviderUsage(ctx, dbgen.AddProviderUsageParams{
					UsageMonth: utcMonth(time.Now()), UsageMinutes: 420, UsageStarts: 38,
					UsageDay: utcDay(time.Now()), UsageDayStarts: 6, ID: p.ID,
				})
			}
		}
	}
	if routes, err := q.ListRoutes(ctx); err == nil {
		for _, rt := range routes {
			if rt.MatchVisibility == "private" && rt.MatchRepo == "" {
				_ = q.UpdateRoute(ctx, dbgen.UpdateRouteParams{
					MatchRepo: rt.MatchRepo, MatchVisibility: rt.MatchVisibility, MatchProfile: rt.MatchProfile,
					BackendsJson: rt.BackendsJson, OverflowWaitSeconds: rt.OverflowWaitSeconds,
					Strategy: "round_robin", ProvidersJson: "[]", ID: rt.ID,
				})
			}
		}
	}
	return nil
}

// seedDemoHistory: a day of finished jobs, so the Overview and Jobs pages
// are alive immediately.
func seedDemoHistory(db *sql.DB) error {
	ctx := context.Background()
	q := dbgen.New(db)
	ledger := jobLedger{db: db}
	type past struct {
		repo, profile, job, conclusion, backend string
		minutesAgo, seconds, waited             int
	}
	history := []past{
		{"ashiknesin/tiny-ci", "default", "test", "success", "Mac mini", 14, 74, 3},
		{"ashiknesin/tiny-ci", "default", "lint", "success", "Mac mini", 14, 21, 3},
		{"ashiknesin/release-hub", "large", "build-web", "success", "exe.dev sandbox", 26, 143, 6},
		{"ashiknesin/release-hub", "default", "test", "failure", "Mac mini", 41, 58, 3},
		{"ashiknesin/playground", "default", "test", "success", "exe.dev sandbox", 55, 66, 5},
		{"ashiknesin/playground", "default", "fork-pr", "success", "exe.dev sandbox", 70, 39, 5},
	}
	// The rest of the day, the same on every run: busy hours around a quiet
	// stretch 10 to 16 hours ago.
	rng := rand.New(rand.NewPCG(7, 11))
	jobs := []string{"test", "lint", "build", "integration", "e2e", "docs"}
	for hour := 1; hour < 24; hour++ {
		n := 1 + rng.IntN(7)
		if hour > 9 && hour < 17 {
			n = rng.IntN(2)
		}
		for range n {
			repo := demoRepos[rng.IntN(len(demoRepos))]
			p := past{
				repo: repo.Owner + "/" + repo.Name, profile: "default", job: jobs[rng.IntN(len(jobs))],
				conclusion: "success", backend: "Mac mini",
				minutesAgo: hour*60 + 10 + rng.IntN(50), seconds: 18 + rng.IntN(170), waited: 2 + rng.IntN(9),
			}
			if repo.Visibility == "public" || rng.IntN(4) == 0 {
				p.backend = "exe.dev sandbox"
			}
			switch rng.IntN(12) {
			case 0:
				p.conclusion = "failure"
			case 1:
				p.conclusion = "cancelled"
			}
			history = append(history, p)
		}
	}
	slices.SortStableFunc(history, func(a, b past) int { return b.minutesAgo - a.minutesAgo })
	backends, _ := q.ListBackends(ctx)
	byName := map[string]int64{}
	for _, b := range backends {
		byName[b.Name] = b.ID
	}
	repos, _ := q.ListRepos(ctx)
	repoByName := map[string]dbgen.Repo{}
	for _, r := range repos {
		repoByName[r.FullName] = r
	}
	for i, h := range history {
		repo := repoByName[h.repo]
		queued := time.Now().Add(-time.Duration(h.minutesAgo) * time.Minute)
		started := queued.Add(time.Duration(h.waited) * time.Second)
		finished := started.Add(time.Duration(h.seconds) * time.Second)
		cleaned := finished.Add(2 * time.Second)
		var hit int64 = 1
		if i%3 == 0 {
			hit = 0
		}
		name := "tci-" + strconv.Itoa(8000+i)
		runnerID := int64(600000 + i)
		res, err := q.InsertJob(ctx, dbgen.InsertJobParams{
			GithubJobID: 800000 + int64(i), RepoID: repo.ID, FullName: h.repo,
			RunID: 700000 + int64(i), RunAttempt: 1, JobName: h.job,
			HtmlUrl: "https://github.com/" + h.repo + "/actions/runs/" + strconv.FormatInt(700000+int64(i), 10),
			Labels:  `["tiny-ci"]`, Profile: h.profile, QueuedAt: &queued,
		})
		if err != nil {
			return err
		}
		jobID, _ := res.LastInsertId()
		bid := byName[h.backend]
		instRes, instErr := q.InsertInstance(ctx, dbgen.InsertInstanceParams{BackendID: bid, ExternalID: name, JobID: &jobID})
		if instErr != nil {
			return instErr
		}
		instanceID, _ := instRes.LastInsertId()
		if _, err := q.SetInstanceRunning(ctx, dbgen.SetInstanceRunningParams{ExternalID: name, ID: instanceID}); err != nil {
			return err
		}
		// The same lifecycle a real job walks, through the ledger.
		for _, m := range []jobMove{
			{From: "queued", To: "provisioning", Event: "routed to " + h.backend, Set: func(q *dbgen.Queries) error {
				return q.SetJobRoute(ctx, dbgen.SetJobRouteParams{BackendID: &bid, ID: jobID})
			}},
			{From: "provisioning", To: "runner_online", Event: h.backend + " · " + name, Set: func(q *dbgen.Queries) error {
				return q.SetJobProvisioned(ctx, dbgen.SetJobProvisionedParams{
					InstanceID: &instanceID, RunnerName: name, RunnerID: &runnerID, ProvisionedAt: &started, ID: jobID,
				})
			}},
			{From: "runner_online", To: "running", Event: name, Set: func(q *dbgen.Queries) error {
				return q.SetJobRunner(ctx, dbgen.SetJobRunnerParams{RunnerName: name, StartedAt: &started, ID: jobID})
			}},
			{From: "running", To: "completed", Event: h.conclusion, Set: func(q *dbgen.Queries) error {
				return q.SetJobConclusion(ctx, dbgen.SetJobConclusionParams{Conclusion: h.conclusion, FinishedAt: &finished, ID: jobID})
			}},
			{From: "completed", To: "cleaned", Note: "job completed", Set: func(q *dbgen.Queries) error {
				return q.SetJobCleaned(ctx, dbgen.SetJobCleanedParams{CleanedAt: &cleaned, ID: jobID})
			}},
		} {
			if ok, err := ledger.move(ctx, jobID, m); !ok || err != nil {
				return fmt.Errorf("demo history %s→%s: %v", m.From, m.To, err)
			}
		}
		// The moves happened then, not now.
		for state, at := range map[string]time.Time{
			"queued": queued, "provisioning": queued.Add(time.Second), "runner_online": started.Add(-time.Second),
			"running": started, "completed": finished, "cleaned": cleaned,
		} {
			if _, err := db.ExecContext(ctx, "UPDATE job_events SET at = ? WHERE job_id = ? AND state = ?", at.UTC(), jobID, state); err != nil {
				return err
			}
		}
		cacheMode := "read-write"
		if h.repo == "ashiknesin/playground" {
			cacheMode = "read-only"
		}
		if err := q.SetJobCacheMode(ctx, dbgen.SetJobCacheModeParams{CacheMode: cacheMode, ID: jobID}); err != nil {
			return err
		}
		if err := q.SetJobCacheResult(ctx, dbgen.SetJobCacheResultParams{CacheHit: &hit, ID: jobID}); err != nil {
			return err
		}
		// The history is over: the VM is long gone.
		if err := q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: &cleaned, ID: instanceID}); err != nil {
			return err
		}
		if err := q.SetJobRunContext(ctx, dbgen.SetJobRunContextParams{
			HeadBranch: "main", Event: "push", ID: jobID,
		}); err != nil {
			return err
		}
		_ = q.CreateCacheIfMissing(ctx, dbgen.CreateCacheIfMissingParams{RepoID: repo.ID, BackendID: bid, Location: "cache"})
		_ = q.TouchCacheUse(ctx, dbgen.TouchCacheUseParams{Hits: 3, Misses: 1, LastUseAt: &finished, RepoID: repo.ID, BackendID: bid})
		if h.conclusion == "success" {
			_ = q.SetCacheWrite(ctx, dbgen.SetCacheWriteParams{
				Location: "cache", SizeBytes: int64(400_000_000 + i%5*313_000_000),
				LastWriteAt: &finished, RepoID: repo.ID, BackendID: bid,
			})
		}
	}
	return nil
}

func strPtr(s string) *string { return &s }

func randInt(lo, hi int) int { return lo + rand.IntN(hi-lo) }

// ---- the fake GitHub ----

type fakeRun struct {
	Event      string
	HeadBranch string
	HeadRepo   string
}

// fakeGithub serves the endpoints tiny-ci calls: installation tokens,
// JIT runner config, runner deletion, run details, installation/repo
// listings and webhook redelivery (empty).
type fakeGithub struct {
	*httptest.Server
	mu      sync.Mutex
	runs    map[int64]fakeRun
	runners *fakeRunnerHub
}

func (f *fakeGithub) addRun(id int64, run fakeRun) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[id] = run
}

func (f *fakeGithub) run(id int64) fakeRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.runs[id]; ok {
		return r
	}
	return fakeRun{Event: "push", HeadBranch: "main"}
}

func newFakeGithub() *fakeGithub {
	f := &fakeGithub{runs: map[int64]fakeRun{}, runners: newFakeRunnerHub()}
	mux := http.NewServeMux()
	f.runners.mount(mux)

	handleJSON := func(pattern string, fn http.HandlerFunc) { mux.HandleFunc(pattern, fn) }

	handleJSON("/app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		writeFakeJSON(w, map[string]any{"token": "demo-installation-token", "expires_at": time.Now().Add(time.Hour)})
	})
	handleJSON("/repos/{owner}/{repo}/actions/runners/generate-jitconfig", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name   string   `json:"name"`
			Labels []string `json:"labels"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		id := time.Now().UnixNano() % 900000
		encoded := "demo-jit-" + body.Name
		if isRelayLabel(body.Labels) {
			rid, jit, err := f.runners.mint(body.Name, body.Labels)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			id, encoded = rid, jit
		}
		writeFakeJSON(w, map[string]any{
			"runner":             map[string]any{"id": id, "name": body.Name},
			"encoded_jit_config": encoded,
			"expires_in":         3600,
		})
	})
	mux.HandleFunc("/repos/{owner}/{repo}/actions/runners/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	handleJSON("/repos/{owner}/{repo}/actions/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		run := f.run(id)
		headRepo := r.PathValue("owner") + "/" + r.PathValue("repo")
		if run.HeadRepo != "" {
			headRepo = run.HeadRepo
		}
		writeFakeJSON(w, map[string]any{
			"event":           run.Event,
			"head_branch":     run.HeadBranch,
			"head_repository": map[string]string{"full_name": headRepo},
		})
	})
	handleJSON("/app/installations", func(w http.ResponseWriter, r *http.Request) {
		writeFakeJSON(w, []map[string]any{{
			"id": 900001, "account": map[string]string{"login": "ashiknesin", "type": "User"},
		}})
	})
	handleJSON("/installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		repos := make([]map[string]any, 0, len(demoRepos))
		for _, d := range demoRepos {
			repos = append(repos, map[string]any{
				"id": d.ID, "full_name": d.Owner + "/" + d.Name, "name": d.Name,
				"owner":      map[string]string{"login": d.Owner},
				"visibility": d.Visibility, "default_branch": d.DefaultBranch,
			})
		}
		writeFakeJSON(w, map[string]any{"repositories": repos})
	})
	handleJSON("/app/hook/deliveries", func(w http.ResponseWriter, r *http.Request) {
		writeFakeJSON(w, []map[string]any{})
	})

	f.Server = httptest.NewServer(mux)
	f.runners.setBase(f.URL)
	return f
}

func writeFakeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// ---- the job simulator ----

// runDemoSimulator feeds signed workflow_job webhooks through the real
// intake, following each job through queued → in_progress → completed.
func runDemoSimulator(s *Server, mux *http.ServeMux, gh *fakeGithub) {
	time.Sleep(2 * time.Second) // let the agent connect and the hub settle
	jobCounter := int64(900000)
	jobNames := []string{"test", "lint", "build", "integration", "docs", "e2e"}
	for {
		for range 2 + rand.IntN(3) {
			jobCounter++
			go simulateJob(s, mux, gh, jobCounter, jobNames[rand.IntN(len(jobNames))])
		}
		time.Sleep(time.Duration(4+rand.IntN(6)) * time.Second)
	}
}

func simulateJob(s *Server, mux *http.ServeMux, gh *fakeGithub, jobID int64, jobName string) {
	repo := demoRepos[rand.IntN(len(demoRepos))]
	fork := repo.Visibility == "public" && rand.IntN(4) == 0
	branch := repo.DefaultBranch
	if !fork && rand.IntN(4) == 0 {
		branch = "feature-" + strconv.Itoa(rand.IntN(20))
	}
	labels := []string{"self-hosted", "linux", "tiny-ci"}
	if rand.IntN(5) == 0 {
		labels = append(labels, "tiny-ci-large")
	}
	relay := rand.IntN(3) == 0
	if relay {
		labels = []string{"tiny-ci-relay", "linux", "x64"}
	}
	runID := jobID - 800000
	// Some of release-hub's jobs are the cloud session's pull request.
	session := repo.ID == demoSessionRepo.ID && rand.IntN(3) == 0
	if session {
		branch, labels = demoSessionBranch, []string{"tiny-ci-pr-42"}
		gh.addRun(runID, fakeRun{Event: "pull_request", HeadBranch: branch})
	} else if fork {
		gh.addRun(runID, fakeRun{Event: "pull_request", HeadBranch: branch, HeadRepo: "stranger/" + repo.Name})
	} else {
		gh.addRun(runID, fakeRun{Event: "push", HeadBranch: branch})
	}

	repoJSON := func() map[string]any {
		return map[string]any{
			"id": repo.ID, "full_name": repo.Owner + "/" + repo.Name, "name": repo.Name,
			"owner":      map[string]string{"login": repo.Owner, "type": "User"},
			"visibility": repo.Visibility, "default_branch": repo.DefaultBranch,
		}
	}
	runURL := "https://github.com/" + repo.Owner + "/" + repo.Name + "/actions/runs/" + strconv.FormatInt(runID, 10)

	// 1. queued
	sendDemoWebhook(mux, "workflow_job", map[string]any{
		"action": "queued",
		"workflow_job": map[string]any{
			"id": jobID, "run_id": runID, "run_attempt": 1, "name": jobName,
			"html_url": runURL, "head_branch": branch, "status": "queued", "labels": labels,
		},
		"repository":   repoJSON(),
		"installation": map[string]any{"id": 900001},
	})

	if relay {
		simulateRelayFollowup(s, mux, gh, jobID, runID, repo, branch, jobName, repoJSON, runURL)
		return
	}

	// 2. wait until the pipeline reaches runner_online (or a terminal state)
	runnerName := ""
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		job, err := dbgen.New(s.DB).GetJobByGithubID(context.Background(), jobID)
		if err == nil {
			switch job.State {
			case "runner_online", "running":
				runnerName = job.RunnerName
			case "refused", "failed":
				return
			}
			if runnerName != "" {
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	if runnerName == "" {
		return
	}

	// 3. in_progress — GitHub naming the runner that took the job
	sendDemoWebhook(mux, "workflow_job", map[string]any{
		"action": "in_progress",
		"workflow_job": map[string]any{
			"id": jobID, "run_id": runID, "status": "in_progress", "labels": labels,
			"runner_name": runnerName, "runner_id": 1,
		},
		"repository":   repoJSON(),
		"installation": map[string]any{"id": 900001},
	})

	time.Sleep(time.Duration(3+rand.IntN(5)) * time.Second)

	conclusion := "success"
	if rand.IntN(6) == 0 {
		conclusion = "failure"
	}
	// 4. completed
	sendDemoWebhook(mux, "workflow_job", map[string]any{
		"action": "completed",
		"workflow_job": map[string]any{
			"id": jobID, "run_id": runID, "status": "completed", "conclusion": conclusion,
			"labels": labels, "runner_name": runnerName,
		},
		"repository":   repoJSON(),
		"installation": map[string]any{"id": 900001},
	})
}

// simulateRelayFollowup waits for the relay to answer, then runs the
// downstream job on the label the relay returned.
func simulateRelayFollowup(s *Server, mux *http.ServeMux, gh *fakeGithub, relayID, runID int64, repo demoRepo, branch, jobName string, repoJSON func() map[string]any, runURL string) {
	label := ""
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		job, err := dbgen.New(s.DB).GetJobByGithubID(context.Background(), relayID)
		if err == nil && (job.State == "cleaned" || job.State == "completed") {
			label = job.RunnerLabel
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if label == "" {
		return
	}
	downID := relayID + 500000
	gh.addRun(runID, fakeRun{Event: "push", HeadBranch: branch})
	sendDemoWebhook(mux, "workflow_job", map[string]any{
		"action": "queued",
		"workflow_job": map[string]any{
			"id": downID, "run_id": runID, "run_attempt": 1, "name": jobName,
			"html_url": runURL, "head_branch": branch, "status": "queued", "labels": []string{label},
		},
		"repository":   repoJSON(),
		"installation": map[string]any{"id": 900001},
	})
	runnerName := "provider"
	if strings.HasPrefix(label, "tiny-ci-r-") {
		deadline = time.Now().Add(30 * time.Second)
		runnerName = ""
		for time.Now().Before(deadline) {
			job, err := dbgen.New(s.DB).GetJobByGithubID(context.Background(), downID)
			if err == nil && (job.State == "runner_online" || job.State == "running") {
				runnerName = job.RunnerName
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if runnerName == "" {
			return
		}
	} else {
		time.Sleep(400 * time.Millisecond)
	}
	sendDemoWebhook(mux, "workflow_job", map[string]any{
		"action": "in_progress",
		"workflow_job": map[string]any{
			"id": downID, "run_id": runID, "status": "in_progress", "labels": []string{label},
			"runner_name": runnerName, "runner_id": 1,
		},
		"repository":   repoJSON(),
		"installation": map[string]any{"id": 900001},
	})
	time.Sleep(time.Duration(3+rand.IntN(5)) * time.Second)
	conclusion := "success"
	if rand.IntN(6) == 0 {
		conclusion = "failure"
	}
	sendDemoWebhook(mux, "workflow_job", map[string]any{
		"action": "completed",
		"workflow_job": map[string]any{
			"id": downID, "run_id": runID, "status": "completed", "conclusion": conclusion,
			"labels": []string{label}, "runner_name": runnerName,
		},
		"repository":   repoJSON(),
		"installation": map[string]any{"id": 900001},
	})
}

// sendDemoWebhook signs and posts one webhook to the real intake.
func sendDemoWebhook(mux *http.ServeMux, event string, payload map[string]any) {
	body, _ := json.Marshal(payload)
	mac := hmac.New(sha256.New, []byte(demoWebhookSecret))
	mac.Write(body)
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("demo-%d", time.Now().UnixNano()))
	req.Header.Set("X-Hub-Signature-256", "sha256="+fmt.Sprintf("%x", mac.Sum(nil)))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
}
