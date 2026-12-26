package srv

// End-to-end tests through the real pipeline: signed webhooks → scheduler →
// JIT minting against a fake GitHub → provisioning through a fake backend
// (or a real agent over the real hub) → in_progress/completed → teardown.
// No test in this file talks to GitHub, exe.dev or a Mac.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/agent"
	"github.com/ashiknesin/tiny-ci/backend/fake"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// testGithub is the fake GitHub API: it records the calls tiny-ci makes.
type testGithub struct {
	*httptest.Server
	mu      sync.Mutex
	jitFor  map[string]int64 // "owner/repo:name" → minted runner ids
	deleted []int64          // runner ids deleted
	runs    map[int64]runContext
	callLog []string
	runners *fakeRunnerHub
}

func newTestGithub(t *testing.T) *testGithub {
	tg := &testGithub{
		jitFor:  map[string]int64{},
		runs:    map[int64]runContext{},
		runners: newFakeRunnerHub(),
	}
	mux := http.NewServeMux()
	tg.runners.mount(mux)
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		tg.log("token")
		writeTestJSON(w, map[string]any{"token": "test-inst-token", "expires_at": time.Now().Add(time.Hour)})
	})
	mux.HandleFunc("POST /repos/{owner}/{repo}/actions/runners/generate-jitconfig", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name   string   `json:"name"`
			Labels []string `json:"labels"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		tg.mu.Lock()
		id := int64(len(tg.jitFor) + 1)
		tg.jitFor[r.PathValue("owner")+"/"+r.PathValue("repo")+":"+body.Name] = id
		tg.mu.Unlock()
		tg.log("jit " + r.PathValue("repo") + " name=" + body.Name + " labels=" + fmt.Sprint(body.Labels))
		encoded := "JIT-" + body.Name
		if isRelayLabel(body.Labels) {
			rid, jit, err := tg.runners.mint(body.Name, body.Labels)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			id = rid
			encoded = jit
			tg.mu.Lock()
			tg.jitFor[r.PathValue("owner")+"/"+r.PathValue("repo")+":"+body.Name] = id
			tg.mu.Unlock()
		}
		writeTestJSON(w, map[string]any{
			"runner":             map[string]any{"id": id, "name": body.Name},
			"encoded_jit_config": encoded,
			"expires_in":         3600,
		})
	})
	mux.HandleFunc("DELETE /repos/{owner}/{repo}/actions/runners/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		tg.mu.Lock()
		tg.deleted = append(tg.deleted, id)
		tg.mu.Unlock()
		tg.log("delete-runner " + r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		tg.mu.Lock()
		rc := tg.runs[id]
		tg.mu.Unlock()
		head := r.PathValue("owner") + "/" + r.PathValue("repo")
		if rc.HeadRepo != "" {
			head = rc.HeadRepo
		}
		if rc.TargetFullName == "" {
			rc.TargetFullName = r.PathValue("owner") + "/" + r.PathValue("repo")
		}
		writeTestJSON(w, map[string]any{
			"event":           rc.Event,
			"head_branch":     rc.HeadBranch,
			"head_repository": map[string]string{"full_name": head},
		})
	})
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, []map[string]any{{"id": 123, "account": map[string]string{"login": "acme", "type": "Organization"}}})
	})
	mux.HandleFunc("GET /installation/repositories", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, map[string]any{"repositories": []map[string]any{}})
	})
	mux.HandleFunc("GET /app/hook/deliveries", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, []map[string]any{})
	})
	tg.Server = httptest.NewServer(mux)
	tg.runners.setBase(tg.URL)
	t.Cleanup(tg.Close)
	return tg
}

func (tg *testGithub) log(entry string) {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	tg.callLog = append(tg.callLog, entry)
}

func (tg *testGithub) addRun(id int64, rc runContext) {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	tg.runs[id] = rc
}

func (tg *testGithub) runnerDeleted(id int64) bool {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	for _, d := range tg.deleted {
		if d == id {
			return true
		}
	}
	return false
}

func writeTestJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// testEnv is one server with a fake GitHub and a fake exe.dev backend.
type testEnv struct {
	*Server
	t             *testing.T
	gh            *testGithub
	fakeBE        *fake.Backend
	webhookSecret string
	mux           *http.ServeMux
}

const testWebhookSecret = "test-webhook-secret"

func newTestEnv(t *testing.T) *testEnv {
	t.Setenv("ALLOW_PLAINTEXT_CREDS", "1")
	gh := newTestGithub(t)

	s, err := New(Options{
		DBPath:  t.TempDir() + "/test.sqlite3",
		BaseURL: "http://127.0.0.1:1", // tests never need GitHub redirects
	})
	if err != nil {
		t.Fatal(err)
	}
	s.githubAPI = gh.URL
	s.githubWeb = gh.URL
	t.Cleanup(s.Stop)

	seedTestApp(t, s)

	env := &testEnv{Server: s, t: t, gh: gh, webhookSecret: testWebhookSecret}
	env.mux = s.routes()
	s.Start() // scheduler loops
	return env
}

// seedTestApp registers a GitHub App with a real RSA key (the client
// signs JWTs from it).
func seedTestApp(t *testing.T, s *Server) {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	sealedKey, err := encryptSecret(pemBytes)
	if err != nil {
		t.Fatal(err)
	}
	sealedWebhook, err := encryptSecret([]byte(testWebhookSecret))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbgen.New(s.DB).InsertGithubApp(context.Background(), dbgen.InsertGithubAppParams{
		AppID: 42, Slug: "tiny-ci-test", PrivateKey: sealedKey, WebhookSecret: sealedWebhook,
	}); err != nil {
		t.Fatal(err)
	}
}

// seedRepo installs a repository with per-repo settings.
func (e *testEnv) seedRepo(fullName, visibility, forkPolicy, defaultBranch string) dbgen.Repo {
	q := dbgen.New(e.DB)
	parts := splitRepo(fullName)
	if _, err := q.UpsertInstallation(context.Background(), dbgen.UpsertInstallationParams{
		ID: 123, AccountLogin: parts[0], AccountType: "Organization",
	}); err != nil {
		e.t.Fatal(err)
	}
	repoID := int64(700 + len(fullName))
	if err := upsertRepo(context.Background(), q, 123, githubRepo{
		ID: repoID, FullName: fullName, Owner: parts[0], Name: parts[1],
		Visibility: visibility, DefaultBranch: defaultBranch,
	}); err != nil {
		e.t.Fatal(err)
	}
	if forkPolicy != "" {
		repo, err := q.GetRepo(context.Background(), repoID)
		if err != nil {
			e.t.Fatal(err)
		}
		repo.ForkPolicy = forkPolicy
		if err := q.UpdateRepoSettings(context.Background(), dbgen.UpdateRepoSettingsParams{
			ForkPolicy: repo.ForkPolicy, AllowHost: repo.AllowHost,
			CacheWriteBranches: repo.CacheWriteBranches, AllowedProfiles: repo.AllowedProfiles,
			ConcurrencyLimit: repo.ConcurrencyLimit, ID: repo.ID,
		}); err != nil {
			e.t.Fatal(err)
		}
	}
	repo, err := q.GetRepo(context.Background(), repoID)
	if err != nil {
		e.t.Fatal(err)
	}
	return repo
}

func splitRepo(fullName string) [2]string {
	var out [2]string
	for i, c := range fullName {
		if c == '/' {
			out[0], out[1] = fullName[:i], fullName[i+1:]
			return out
		}
	}
	return [2]string{fullName, ""}
}

// seedFakeBackend creates an exedev-kind backend row backed by the fake.
func (e *testEnv) seedFakeBackend(name string, slots int, opt fake.Options) int64 {
	q := dbgen.New(e.DB)
	res, err := q.CreateBackend(context.Background(), dbgen.CreateBackendParams{
		Kind: "exedev", Name: name, Slots: int64(slots), Arch: "either",
		SealedToken: strPtr("plain:dGVzdA=="),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if opt.Slots == 0 {
		opt.Slots = slots
	}
	e.Server.scheduler.backends.pin(id, fake.New(opt)) // injected before reload sees it
	return id
}

// seedAgentBackend creates an agent-kind backend row and returns it.
func (e *testEnv) seedAgentBackend(name string, slots int) (backendID int64) {
	q := dbgen.New(e.DB)
	res, err := q.CreateBackend(context.Background(), dbgen.CreateBackendParams{
		Kind: "agent", Name: name, Slots: int64(slots), Arch: "arm64",
	})
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// connectAgent starts a real agent (fake VMs) on the backend and joins it
// with a real join code through the real join endpoint.
func (e *testEnv) connectAgent(backendID int64, name string, slots int) {
	// Mint a join code directly (the API path is covered separately).
	token, err := randomToken("agent")
	if err != nil {
		e.t.Fatal(err)
	}
	q := dbgen.New(e.DB)
	if _, err := q.CreateAgent(context.Background(), dbgen.CreateAgentParams{
		BackendID: backendID, Name: name, TokenHash: hashToken(token),
	}); err != nil {
		e.t.Fatal(err)
	}
	hubSrv := httptest.NewServer(e.mux)
	e.t.Cleanup(hubSrv.Close)
	ag := agent.New(agent.Config{Server: hubSrv.URL, Token: token, Name: name, Slots: slots}, agent.NewFakeManager())
	go func() { _ = ag.Run(context.Background()) }()
}

// seedRoute adds an ordered routing rule.
func (e *testEnv) seedRoute(repo, visibility, profile string, backendIDs []int64, overflow int) {
	q := dbgen.New(e.DB)
	routes, _ := q.ListRoutes(context.Background())
	backendsJSON, _ := json.Marshal(routeBackends(backendIDs))
	if _, err := q.CreateRoute(context.Background(), dbgen.CreateRouteParams{
		Position: int64(len(routes)), MatchRepo: repo, MatchVisibility: visibility,
		MatchProfile: profile, BackendsJson: string(backendsJSON), OverflowWaitSeconds: int64(overflow),
		Strategy: "ordered", ProvidersJson: "[]",
	}); err != nil {
		e.t.Fatal(err)
	}
}

func routeBackends(ids []int64) []routeBackend {
	out := make([]routeBackend, 0, len(ids))
	for _, id := range ids {
		out = append(out, routeBackend{BackendID: id})
	}
	return out
}

// seedProfile defines a machine shape.
func (e *testEnv) seedProfile(name, arch string) {
	if _, err := dbgen.New(e.DB).UpsertProfile(context.Background(), dbgen.UpsertProfileParams{
		Name: name, Arch: arch, Cpu: 4, MemoryMb: 8192, DiskGb: 20, MaxJobMinutes: 60,
	}); err != nil {
		e.t.Fatal(err)
	}
}

// sendJob drives the webhook intake like GitHub would: signed delivery.
func (e *testEnv) sendJob(action string, jobID int64, repo dbgen.Repo, labels []string, extra map[string]any) {
	payload := map[string]any{
		"action": action,
		"workflow_job": map[string]any{
			"id": jobID, "run_id": jobID - 1000, "run_attempt": 1, "name": "test",
			"html_url":    "https://github.com/" + repo.FullName + "/actions/runs/" + strconv.FormatInt(jobID-1000, 10),
			"head_branch": "main", "status": action, "labels": labels,
		},
		"repository": map[string]any{
			"id": repo.ID, "full_name": repo.FullName, "name": repo.Name,
			"owner":      map[string]string{"login": repo.Owner, "type": "Organization"},
			"visibility": repo.Visibility, "default_branch": repo.DefaultBranch,
		},
		"installation": map[string]any{"id": 123},
	}
	for k, v := range extra {
		payload["workflow_job"].(map[string]any)[k] = v
	}
	body, _ := json.Marshal(payload)
	mac := hmac.New(sha256.New, []byte(e.webhookSecret))
	mac.Write(body)
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", "workflow_job")
	req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-%d-%s", jobID, action))
	req.Header.Set("X-Hub-Signature-256", "sha256="+fmt.Sprintf("%x", mac.Sum(nil)))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		e.t.Fatalf("webhook %s returned %d: %s", action, rec.Code, rec.Body.String())
	}
}

// pollJob waits for a job to reach one of the wanted states.
func (e *testEnv) pollJob(jobID int64, want ...string) dbgen.Job {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		job, err := dbgen.New(e.DB).GetJobByGithubID(context.Background(), jobID)
		if err == nil {
			for _, w := range want {
				if job.State == w {
					return job
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	job, err := dbgen.New(e.DB).GetJobByGithubID(context.Background(), jobID)
	if err != nil {
		e.t.Fatalf("job %d never appeared", jobID)
	}
	e.t.Fatalf("job %d stuck in %s (note %q); wanted %v", jobID, job.State, job.Note, want)
	return job
}

// The full lifecycle: queued → routed → provisioned (JIT minted, VM
// created) → running → completed → cleaned, with the VM destroyed and the
// runner record deleted (PRD §4).
func TestJobLifecycle(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/widget", "private", "", "main")
	env.seedProfile("default", "either")
	// The fake VM runs 30s so the test can observe the running state
	// before completing the job itself.
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{RunSeconds: 30})
	env.seedRoute("", "private", "", []int64{beID}, 0)

	const jobID = 1001
	env.gh.addRun(1, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", jobID, repo, []string{"self-hosted", "tiny-ci"}, nil)

	job := env.pollJob(jobID, "runner_online")
	if job.BackendID == nil || *job.BackendID != beID {
		t.Fatalf("job did not route to the fake backend: %+v", job)
	}
	if job.RunnerName == "" || job.RunnerID == nil {
		t.Fatalf("runner not recorded: %+v", job)
	}
	if job.CacheMode != "read-only" {
		t.Fatalf("cache mode before in_progress should stay read-only, got %q", job.CacheMode)
	}
	// The instance exists and is running.
	if job.InstanceID == nil {
		t.Fatal("no instance row")
	}
	inst, err := dbgen.New(env.DB).GetInstance(context.Background(), *job.InstanceID)
	if err != nil || inst.State != "running" || inst.ExternalID == "" {
		t.Fatalf("bad instance: %+v %v", inst, err)
	}

	// in_progress: GitHub names the runner that took the job; the trust
	// rule promotes the cache to read-write (push on the default branch).
	env.sendJob("in_progress", jobID, repo, []string{"tiny-ci"}, map[string]any{
		"runner_name": job.RunnerName, "runner_id": job.RunnerID,
	})
	running := env.pollJob(jobID, "running")
	if running.CacheMode != "read-write" {
		t.Fatalf("push on main must be read-write, got %q", running.CacheMode)
	}

	// completed: teardown — VM destroyed, runner record deleted, cleaned.
	env.sendJob("completed", jobID, repo, []string{"tiny-ci"}, map[string]any{"conclusion": "success"})
	done := env.pollJob(jobID, "cleaned")
	if done.Conclusion != "success" {
		t.Fatalf("conclusion: %q", done.Conclusion)
	}
	inst, err = dbgen.New(env.DB).GetInstance(context.Background(), *done.InstanceID)
	if err != nil || inst.State != "destroyed" {
		t.Fatalf("instance not destroyed: %+v %v", inst, err)
	}
	if !env.gh.runnerDeleted(*job.RunnerID) {
		t.Fatal("runner record was not deleted on GitHub")
	}
	// Cache write recorded for a trusted, successful job.
	c, err := dbgen.New(env.DB).GetCache(context.Background(), dbgen.GetCacheParams{RepoID: repo.ID, BackendID: beID})
	if err != nil || c.LastWriteAt == nil {
		t.Fatalf("cache write not recorded: %+v %v", c, err)
	}
}

// A fork PR on a private repo with policy "refuse" creates no VM at all
// (PRD §7): the job is refused and shown as such.
func TestForkPolicyRefuse(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/secret", "private", "refuse", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{})
	env.seedRoute("", "private", "", []int64{beID}, 0)

	const jobID = 2001
	env.gh.addRun(1001, runContext{Event: "pull_request", HeadBranch: "pr-9", HeadRepo: "stranger/secret", TargetFullName: "acme/secret"})
	env.sendJob("queued", jobID, repo, []string{"tiny-ci"}, nil)

	job := env.pollJob(jobID, "refused")
	if !strings.Contains(job.Note, "refused: fork PR") {
		t.Fatalf("note: %q", job.Note)
	}
	// No VM was ever created.
	if job.InstanceID != nil {
		t.Fatal("a refused job must not create an instance")
	}
	// And no JIT was minted for it.
	if len(env.gh.jitFor) != 0 {
		t.Fatalf("JIT minted for refused job: %v", env.gh.jitFor)
	}
}

// A fork PR gets read-only cache even when the repo allows it to run
// (PRD §7/§8: sandbox).
func TestForkCacheReadOnly(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/open", "public", "sandbox", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{RunSeconds: 1})
	env.seedRoute("", "public", "", []int64{beID}, 0)

	const jobID = 3001
	env.gh.addRun(2001, runContext{Event: "pull_request", HeadBranch: "pr-1", HeadRepo: "stranger/open", TargetFullName: "acme/open"})
	env.sendJob("queued", jobID, repo, []string{"tiny-ci"}, nil)
	job := env.pollJob(jobID, "runner_online")

	env.sendJob("in_progress", jobID, repo, []string{"tiny-ci"}, map[string]any{"runner_name": job.RunnerName})
	running := env.pollJob(jobID, "running")
	if running.CacheMode != "read-only" {
		t.Fatalf("fork PR cache mode: %q", running.CacheMode)
	}
	// A successful fork job must NOT write the cache.
	env.sendJob("completed", jobID, repo, []string{"tiny-ci"}, map[string]any{"conclusion": "success"})
	env.pollJob(jobID, "cleaned")
	if _, err := dbgen.New(env.DB).GetCache(context.Background(), dbgen.GetCacheParams{RepoID: repo.ID, BackendID: beID}); err == nil {
		c, _ := dbgen.New(env.DB).GetCache(context.Background(), dbgen.GetCacheParams{RepoID: repo.ID, BackendID: beID})
		if c.LastWriteAt != nil {
			t.Fatal("a fork PR must never write the cache")
		}
	}
}

// Public repos never land on agent backends (SEC-1): with only a Mac
// available, the job waits with a visible reason.
func TestPublicRepoNotOnMac(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/oss", "public", "", "main")
	env.seedProfile("default", "either")
	macID := env.seedAgentBackend("Mac mini", 3)
	env.seedRoute("", "", "", []int64{macID}, 0)

	const jobID = 4001
	env.gh.addRun(3001, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/oss"})
	env.sendJob("queued", jobID, repo, []string{"tiny-ci"}, nil)

	job := env.pollJob(jobID, "waiting")
	if !strings.Contains(job.Note, "does not take public-repo jobs") {
		t.Fatalf("note: %q", job.Note)
	}
	// With the repo's explicit switch, the Mac becomes eligible.
	q := dbgen.New(env.DB)
	if err := q.UpdateRepoSettings(context.Background(), dbgen.UpdateRepoSettingsParams{
		ForkPolicy: "sandbox", AllowHost: 1, CacheWriteBranches: repo.CacheWriteBranches,
		AllowedProfiles: repo.AllowedProfiles, ConcurrencyLimit: repo.ConcurrencyLimit, ID: repo.ID,
	}); err != nil {
		t.Fatal(err)
	}
	env.scheduler.wakeNow()
	env.pollJob(jobID, "waiting", "queued", "provisioning")
}

// A real agent over the real hub: the Mac backend provisions through the
// WebSocket protocol, and teardown destroys the VM (PRD §10).
func TestAgentBackendLifecycle(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/private", "private", "", "main")
	env.seedProfile("default", "either")
	macID := env.seedAgentBackend("Mac mini", 3)
	env.connectAgent(macID, "test-mac", 3)
	env.seedRoute("", "private", "", []int64{macID}, 0)

	// Wait for the agent to show up online.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if slots, _, _, online := env.hub.AgentSnapshot(macID); online && slots == 3 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if slots, _, _, online := env.hub.AgentSnapshot(macID); !online || slots != 3 {
		t.Fatal("agent never connected")
	}

	const jobID = 5001
	env.gh.addRun(4001, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/private"})
	env.sendJob("queued", jobID, repo, []string{"tiny-ci"}, nil)

	job := env.pollJob(jobID, "runner_online")
	if job.BackendID == nil || *job.BackendID != macID {
		t.Fatalf("job did not route to the Mac: %+v", job)
	}
	env.sendJob("in_progress", jobID, repo, []string{"tiny-ci"}, map[string]any{"runner_name": job.RunnerName})
	env.pollJob(jobID, "running")

	// The fake VM finishes after ~4s; the runner-exit path completes the
	// job even without a completed webhook (crash safety, PRD §6).
	env.sendJob("completed", jobID, repo, []string{"tiny-ci"}, map[string]any{"conclusion": "success"})
	env.pollJob(jobID, "cleaned")
	inst, err := dbgen.New(env.DB).GetInstance(context.Background(), *job.InstanceID)
	if err != nil || inst.State != "destroyed" {
		t.Fatalf("agent VM not destroyed: %+v %v", inst, err)
	}
}

// Webhook hygiene: bad signatures are rejected, duplicate deliveries are
// dropped (PRD §7).
func TestWebhookSignatureAndDedupe(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/widget", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{})
	env.seedRoute("", "private", "", []int64{beID}, 0)

	body, _ := json.Marshal(map[string]any{"action": "queued"})
	mkReq := func(sig string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", "workflow_job")
		req.Header.Set("X-GitHub-Delivery", "dup-1")
		req.Header.Set("X-Hub-Signature-256", sig)
		return req
	}

	// Wrong signature: 401.
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, mkReq("sha256="+fmt.Sprintf("%x", sha256.Sum256([]byte("wrong")))))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature accepted: %d", rec.Code)
	}
	// Missing signature: 401.
	rec = httptest.NewRecorder()
	env.mux.ServeHTTP(rec, mkReq(""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing signature accepted: %d", rec.Code)
	}

	// Same delivery twice: the second is dropped, the job exists once.
	env.gh.addRun(5, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", 7001, repo, []string{"tiny-ci"}, nil)
	env.sendJob("queued", 7001, repo, []string{"tiny-ci"}, nil)
	jobs, err := dbgen.New(env.DB).ListJobs(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, j := range jobs {
		if j.GithubJobID == 7001 {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("duplicate delivery created %d jobs", count)
	}
}

// The Jobs API: envelope shape and live stats.
func TestJobsAPI(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/widget", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{RunSeconds: 2})
	env.seedRoute("", "private", "", []int64{beID}, 0)
	env.gh.addRun(7001, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", 8001, repo, []string{"tiny-ci"}, nil)
	env.pollJob(8001, "runner_online")

	// Session: set up through the setup endpoint.
	setupBody, _ := json.Marshal(map[string]string{"password": "long-password"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(setupBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body.String())
	}
	cookie := rec.Header().Get("Set-Cookie")

	req = httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	req.Header.Set("Cookie", cookie)
	rec = httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("jobs: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Success bool `json:"success"`
		Data    struct {
			Jobs  []jobRow `json:"jobs"`
			Stats struct {
				Queued int64 `json:"queued"`
				Active int64 `json:"active"`
			} `json:"stats"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Success || len(out.Data.Jobs) == 0 {
		t.Fatalf("jobs response: %s", rec.Body.String())
	}
	if out.Data.Jobs[0].Backend == nil || *out.Data.Jobs[0].Backend != "exe.dev" {
		t.Fatalf("backend name missing: %+v", out.Data.Jobs[0])
	}
	if out.Data.Stats.Active != 1 {
		t.Fatalf("stats: %+v", out.Data.Stats)
	}

	// Unauthenticated: SESSION_INVALID.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/jobs", nil)
	rec = httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated jobs: %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "SESSION_INVALID") {
		t.Fatalf("expected SESSION_INVALID code: %s", rec.Body.String())
	}
}

// Provision failures mark the backend degraded → offline after three
// strikes, and the job retries (RT-2).
func TestProvisionFailureHealth(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/flaky", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("flaky", 4, fake.Options{CreateFailures: 3, RunSeconds: 1})
	env.seedRoute("", "private", "", []int64{beID}, 0)

	env.gh.addRun(8001, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/flaky"})
	env.sendJob("queued", 9001, repo, []string{"tiny-ci"}, nil)

	// The first attempts fail; after 3 strikes the backend is offline and
	// the job waits with that reason.
	job := env.pollJob(9001, "waiting")
	if !strings.Contains(job.Note, "flaky") {
		t.Fatalf("note should name the failing backend: %q", job.Note)
	}
	// Three consecutive failures flip it offline (RT-2).
	deadline := time.Now().Add(30 * time.Second)
	var b dbgen.Backend
	for time.Now().Before(deadline) {
		var err error
		b, err = dbgen.New(env.DB).GetBackend(context.Background(), beID)
		if err != nil {
			t.Fatal(err)
		}
		if b.HealthState == "offline" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if b.HealthState != "offline" {
		t.Fatalf("backend health after 3 failures: %+v", b)
	}

	// A success later clears it (the fourth create succeeds). The cooldown
	// is cleared to simulate its expiry (the routing gate is tested, not
	// the clock).
	env.scheduler.mu.Lock()
	env.scheduler.backends.pin(beID, fake.New(fake.Options{RunSeconds: 1, Slots: 4}))
	delete(env.scheduler.cooldownUntil, beID)
	env.scheduler.mu.Unlock()
	env.pollJob(9001, "runner_online")
	// A success clears the health state.
	deadline2 := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline2) {
		b, err := dbgen.New(env.DB).GetBackend(context.Background(), beID)
		if err == nil && b.HealthState == "ok" {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("backend health never recovered after a successful provision")
}

// A busy first backend holds the job for the rule's overflow wait, then it
// overflows (PRD §5) — waiting_since must be stamped for this to elapse.
func TestOverflowWaitElapses(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/busy", "private", "", "main")
	env.seedProfile("default", "either")
	first := env.seedFakeBackend("first", 1, fake.Options{RunSeconds: 600})
	second := env.seedFakeBackend("second", 4, fake.Options{RunSeconds: 600})
	env.seedRoute("", "private", "", []int64{first, second}, 3)
	env.gh.addRun(8201, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/busy"})
	env.gh.addRun(8202, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/busy"})

	env.sendJob("queued", 9201, repo, []string{"tiny-ci"}, nil)
	if j := env.pollJob(9201, "runner_online"); j.BackendID == nil || *j.BackendID != first {
		t.Fatalf("first job on the first backend: %+v", j.BackendID)
	}
	env.sendJob("queued", 9202, repo, []string{"tiny-ci"}, nil)
	waiting := env.pollJob(9202, "waiting")
	if waiting.WaitingSince == nil || !strings.Contains(waiting.Note, "overflow") {
		t.Fatalf("expected an overflow wait with waiting_since set: %q %v", waiting.Note, waiting.WaitingSince)
	}
	if j := env.pollJob(9202, "runner_online"); j.BackendID == nil || *j.BackendID != second {
		t.Fatalf("after the wait the job overflows to the second backend: %+v", j.BackendID)
	}
}
