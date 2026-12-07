package srv

// scheduler: the job state machine (PRD §10) — queued → waiting →
// provisioning → runner_online → running → completed → cleaned, with the
// reaper, the reconcile loop, GitHub resync and backend health tracking.
// All transitions are rows in SQLite (jobs + job_events), so a control
// plane restart resumes where it stopped.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
	"github.com/ashiknesin/tiny-ci/backend/exedev"
	"github.com/ashiknesin/tiny-ci/backend/fake"
	"github.com/ashiknesin/tiny-ci/backend/remote"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

const (
	placeTick   = 2 * time.Second
	slowTick    = 30 * time.Second
	syncTick    = 5 * time.Minute
	runnerIdle  = 10 * time.Minute // runner_online without in_progress (PRD §6)
	provisionTO = 3 * time.Minute  // stuck mid-provision after a crash
	healthFlunk = 3                // failures before a backend is skipped
)

type scheduler struct {
	s      *Server
	hub    *agentHub
	wake   chan struct{}
	events chan hubEvent

	mu            sync.Mutex
	backends      map[int64]backend.Backend
	provisioning  map[int64]bool
	tearing       map[int64]bool
	lastAttempt   map[int64]time.Time
	runCtxTries   map[int64]int
	cooldownUntil map[int64]time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newScheduler(s *Server, hub *agentHub) *scheduler {
	return &scheduler{
		s:        s,
		hub:      hub,
		wake:     make(chan struct{}, 64),
		events:   make(chan hubEvent, 64),
		backends: map[int64]backend.Backend{},

		provisioning:  map[int64]bool{},
		tearing:       map[int64]bool{},
		lastAttempt:   map[int64]time.Time{},
		runCtxTries:   map[int64]int{},
		cooldownUntil: map[int64]time.Time{},
	}
}

func (sc *scheduler) start() {
	sc.ctx, sc.cancel = context.WithCancel(context.Background())
	sc.hub.setScheduler(sc.events)
	_ = sc.reloadBackends()
	sc.wg.Add(1)
	go sc.loop()
}

func (sc *scheduler) stop() {
	if sc.cancel != nil {
		sc.cancel()
	}
	sc.wg.Wait()
}

func (sc *scheduler) loop() {
	defer sc.wg.Done()
	place := time.NewTicker(placeTick)
	slow := time.NewTicker(slowTick)
	sync := time.NewTicker(syncTick)
	defer place.Stop()
	defer slow.Stop()
	defer sync.Stop()
	sc.recoverJobs() // resume after a restart
	sc.syncGithub()  // GH-4: redeliver missed deliveries on start
	for {
		select {
		case <-sc.ctx.Done():
			return
		case <-sc.wake:
			sc.place()
		case ev := <-sc.events:
			sc.onHubEvent(ev)
		case <-place.C:
			sc.place()
		case <-slow.C:
			sc.reap()
		case <-sync.C:
			sc.syncGithub()
		}
	}
}

// wakeNow nudges the loop (non-blocking; it ticks anyway).
func (sc *scheduler) wakeNow() {
	select {
	case sc.wake <- struct{}{}:
	default:
	}
}

// ---- backend construction ----

// reloadBackends (re)builds the Backend instances from the rows. Called on
// start, whenever the dashboard changes a backend, and in tests.
func (sc *scheduler) reloadBackends() error {
	rows, err := dbgen.New(sc.s.DB).ListBackends(context.Background())
	if err != nil {
		return err
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	for _, row := range rows {
		switch row.Kind {
		case "exedev":
			// Always rebuild: the client carries the sealed token, so a rotated
			// token must take effect without a restart. The client is stateless
			// (VM state lives in exe.dev and the instances table).
			if sc.s.demo {
				if _, ok := sc.backends[row.ID]; ok {
					continue // keep live state (demo per-job timers)
				}
				// Demo mode: a per-job timer stands in for the real VMs.
				sc.backends[row.ID] = fake.New(fake.Options{RunSeconds: 9, Slots: int(row.Slots)})
				continue
			}
			token := ""
			if row.SealedToken != nil && *row.SealedToken != "" {
				raw, err := decryptSecret(*row.SealedToken)
				if err != nil {
					slog.Error("scheduler: exedev token unreadable", "backend", row.Name, "error", err)
					continue
				}
				token = string(raw)
			}
			sc.backends[row.ID] = exedev.New(exedev.Options{
				Token: token, BaseURL: sc.s.exedevBase, HTTP: sc.s.exedevHTTP,
			})
		case "agent":
			if _, ok := sc.backends[row.ID]; ok {
				continue // keep live state (remote waiters)
			}
			sc.backends[row.ID] = remote.New(sc.hub, row.ID)
		}
	}
	return nil
}

func (sc *scheduler) backendFor(id int64) backend.Backend {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.backends[id]
}

// ---- webhook-driven transitions ----

// jobQueued is workflow_job: queued (GH-2): record the job and let the
// placement pass route it.
func (sc *scheduler) jobQueued(ctx context.Context, ev workflowJobEvent) {
	q := dbgen.New(sc.s.DB)
	repo := ev.Repository

	// The repo must belong to a known installation (PRD §7).
	if ev.Installation == nil || ev.Installation.ID == 0 {
		slog.Warn("scheduler: job for unknown installation; ignoring", "repo", repo.FullName)
		return
	}
	if _, err := q.UpsertInstallation(ctx, dbgen.UpsertInstallationParams{
		ID: ev.Installation.ID, AccountLogin: repo.Owner.Login, AccountType: repo.Owner.Type,
	}); err != nil {
		slog.Error("scheduler: upsert installation", "error", err)
		return
	}
	visibility := strings.ToLower(repo.Visibility)
	if visibility == "" {
		visibility = "private"
	}
	owner := repo.Owner.Login
	if owner == "" && strings.Contains(repo.FullName, "/") {
		owner = strings.SplitN(repo.FullName, "/", 2)[0]
	}
	if _, err := q.UpsertRepo(ctx, dbgen.UpsertRepoParams{
		ID: repo.ID, InstallationID: ev.Installation.ID, FullName: repo.FullName,
		Owner: owner, Name: repo.Name, Visibility: visibility,
		DefaultBranch: repo.DefaultBranch,
	}); err != nil {
		slog.Error("scheduler: upsert repo", "error", err)
		return
	}

	profile, ok := profileFromLabels(ev.WorkflowJob.Labels)
	if !ok {
		return // not ours (the webhook handler filtered already)
	}
	labels, _ := json.Marshal(ev.WorkflowJob.Labels)
	now := time.Now()
	res, err := q.InsertJob(ctx, dbgen.InsertJobParams{
		GithubJobID: ev.WorkflowJob.ID, RepoID: repo.ID, FullName: repo.FullName,
		RunID: ev.WorkflowJob.RunID, RunAttempt: ev.WorkflowJob.RunAttempt,
		JobName: ev.WorkflowJob.Name, HtmlUrl: ev.WorkflowJob.HTMLURL,
		Labels: string(labels), Profile: profile, QueuedAt: &now,
	})
	if err != nil {
		slog.Error("scheduler: insert job", "error", err)
		return
	}
	jobID, _ := res.LastInsertId()
	_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: jobID, State: "queued", Note: "workflow_job queued"})
	sc.wakeNow()

	// Fetch the run context (event / fork / branch) in the background: the
	// trust decisions need it, and nothing a job reports does (PRD §7).
	go sc.fetchRunContext(jobID, ev)
}

// profileFromLabels maps runs-on labels to a profile: `tiny-ci` is the
// default profile, `tiny-ci-<name>` names one. ok is false when no
// tiny-ci label is present.
func profileFromLabels(labels []string) (string, bool) {
	for _, l := range labels {
		if l == "tiny-ci" {
			return "default", true
		}
		if strings.HasPrefix(l, "tiny-ci-") {
			return strings.TrimPrefix(l, "tiny-ci-"), true
		}
	}
	return "", false
}

// fetchRunContext fills the job's event/fork/branch fields from the
// workflow run (fails safe: unknown stays untrusted).
func (sc *scheduler) fetchRunContext(jobID int64, ev workflowJobEvent) {
	q := dbgen.New(sc.s.DB)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	job, err := q.GetJob(ctx, jobID)
	if err != nil {
		return
	}
	repo, err := q.GetRepo(ctx, job.RepoID)
	if err != nil {
		return
	}
	rc, err := sc.s.getRunContext(ctx, repo.InstallationID, repo.Owner, repo.Name, job.RunID)
	if err != nil {
		sc.mu.Lock()
		sc.runCtxTries[jobID]++
		tries := sc.runCtxTries[jobID]
		sc.mu.Unlock()
		if tries < 5 {
			slog.Warn("scheduler: could not fetch run context; will retry", "job", jobID, "error", err)
			sc.wakeNow()
			return
		}
		slog.Error("scheduler: giving up on run context; job stays untrusted", "job", jobID, "error", err)
		rc = runContext{Event: "unknown", HeadBranch: ev.WorkflowJob.HeadBranch, TargetFullName: job.FullName}
	}
	fork := ""
	if rc.Event == "pull_request" && rc.HeadRepo != "" && rc.HeadRepo != rc.TargetFullName {
		fork = rc.HeadRepo
	}
	if err := q.SetJobRunContext(ctx, dbgen.SetJobRunContextParams{
		HeadBranch: rc.HeadBranch, Event: rc.Event, ForkFullName: fork, ID: job.ID,
	}); err != nil {
		slog.Error("scheduler: save run context", "error", err)
	}
	sc.wakeNow()
}

// jobInProgress is workflow_job: in_progress — GitHub tells us which
// runner took the job (PRD §4 step 5) and the cache trust rule is decided.
func (sc *scheduler) jobInProgress(githubJobID int64, runnerName string, runnerID int64) {
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	job, err := q.GetJobByGithubID(ctx, githubJobID)
	if err != nil {
		return
	}
	now := time.Now()
	switch job.State {
	case "queued", "waiting", "routed":
		// A runner tiny-ci did not create took the job (an unrelated
		// self-hosted runner). Our VM, if any, idles out via the reaper.
		_ = q.SetJobState(ctx, dbgen.SetJobStateParams{State: "running", Note: "picked up by a runner tiny-ci did not create", ID: job.ID})
		_ = q.SetJobRunner(ctx, dbgen.SetJobRunnerParams{RunnerName: runnerName, StartedAt: &now, ID: job.ID})
		_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "running", Note: "unknown runner " + runnerName})
	case "provisioning", "runner_online", "running":
		mode := sc.cacheModeFor(job)
		if job.State != "running" {
			_ = q.SetJobRunner(ctx, dbgen.SetJobRunnerParams{RunnerName: runnerName, StartedAt: &now, ID: job.ID})
			_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "running", Note: runnerName})
		}
		_ = q.SetJobCacheMode(ctx, dbgen.SetJobCacheModeParams{CacheMode: mode, ID: job.ID})
		if job.InstanceID != nil {
			_ = q.SetInstanceRunner(ctx, dbgen.SetInstanceRunnerParams{RunnerName: runnerName, ID: *job.InstanceID})
			sc.touchCacheUse(job)
		}
	default:
		return
	}
	sc.wakeNow()
}

// cacheModeFor is the trust rule (PRD §8): a job may write the repo cache
// only when it runs on an allowed branch and is not from a fork. Decided
// from webhook/GitHub data only — never anything the job reports.
func (sc *scheduler) cacheModeFor(job dbgen.Job) string {
	if job.ForkFullName != "" {
		return "read-only" // fork PR: read a snapshot, never write
	}
	branches := sc.cacheWriteBranches(job.RepoID)
	if len(branches) == 0 {
		return "read-only"
	}
	for _, b := range branches {
		if job.HeadBranch == b {
			return "read-write"
		}
	}
	return "read-only"
}

// cacheWriteBranches: the repo's cache-write branches (default branch only
// when unset).
func (sc *scheduler) cacheWriteBranches(repoID int64) []string {
	repo, err := dbgen.New(sc.s.DB).GetRepo(context.Background(), repoID)
	if err != nil {
		return nil
	}
	raw := strings.TrimSpace(repo.CacheWriteBranches)
	if raw == "" {
		if repo.DefaultBranch == "" {
			return nil
		}
		return []string{repo.DefaultBranch}
	}
	var out []string
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

// touchCacheUse records a cache hit/miss on the backend the job ran on.
func (sc *scheduler) touchCacheUse(job dbgen.Job) {
	if job.BackendID == nil {
		return
	}
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	_ = q.CreateCacheIfMissing(ctx, dbgen.CreateCacheIfMissingParams{RepoID: job.RepoID, BackendID: *job.BackendID, Location: "cache"})
	c, err := q.GetCache(ctx, dbgen.GetCacheParams{RepoID: job.RepoID, BackendID: *job.BackendID})
	if err != nil {
		return
	}
	var hit int64
	if c.LastWriteAt != nil {
		hit = 1
	}
	now := time.Now()
	_ = q.TouchCacheUse(ctx, dbgen.TouchCacheUseParams{
		Hits: hit, Misses: 1 - hit, LastUseAt: &now,
		RepoID: job.RepoID, BackendID: *job.BackendID,
	})
	_ = q.SetJobCacheResult(ctx, dbgen.SetJobCacheResultParams{CacheHit: &hit, ID: job.ID})
}

// jobCompleted is workflow_job: completed — teardown (PRD §4 step 6).
func (sc *scheduler) jobCompleted(githubJobID int64, conclusion string) {
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	job, err := q.GetJobByGithubID(ctx, githubJobID)
	if err != nil {
		return
	}
	if job.State == "refused" {
		return
	}
	if job.State == "completed" || job.State == "cleaned" {
		if job.Conclusion == "" && conclusion != "" {
			fin := job.FinishedAt
			if fin == nil {
				now := time.Now()
				fin = &now
			}
			_ = q.SetJobConclusion(ctx, dbgen.SetJobConclusionParams{Conclusion: conclusion, FinishedAt: fin, ID: job.ID})
		}
		return
	}
	now := time.Now()
	_ = q.SetJobConclusion(ctx, dbgen.SetJobConclusionParams{Conclusion: conclusion, FinishedAt: &now, ID: job.ID})
	_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "completed", Note: conclusion})
	go sc.teardown(job.ID, "job completed")
}

// teardown destroys the VM, saves cache when allowed, deletes a leftover
// runner record, and marks the job cleaned. Idempotent per job.
func (sc *scheduler) teardown(jobID int64, reason string) {
	sc.mu.Lock()
	if sc.tearing[jobID] {
		sc.mu.Unlock()
		return
	}
	sc.tearing[jobID] = true
	sc.mu.Unlock()
	defer func() {
		sc.mu.Lock()
		delete(sc.tearing, jobID)
		sc.mu.Unlock()
	}()

	ctx := sc.ctx
	q := dbgen.New(sc.s.DB)
	job, err := q.GetJob(ctx, jobID)
	if err != nil || job.State == "refused" {
		return
	}

	// Cache write bookkeeping (PRD §8): the data plane (APFS clone /
	// archive pull) is phase 3; the trust decision and hit/miss stats are
	// enforced from here on.
	if job.CacheMode == "read-write" && job.Conclusion == "success" && job.BackendID != nil {
		now := time.Now()
		_ = q.SetCacheWrite(ctx, dbgen.SetCacheWriteParams{
			Location: "cache", SizeBytes: 0, LastWriteAt: &now,
			RepoID: job.RepoID, BackendID: *job.BackendID,
		})
	}

	// Destroy the VM (idempotent) and record spend.
	if job.InstanceID != nil {
		inst, err := q.GetInstance(ctx, *job.InstanceID)
		if err == nil && inst.State != "destroyed" {
			if be := sc.backendFor(inst.BackendID); be != nil {
				dctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
				if err := be.Destroy(dctx, inst.ExternalID); err != nil {
					slog.Warn("scheduler: destroy failed (reaper will retry)", "instance", inst.ExternalID, "error", err)
				}
				cancel()
			}
			now := time.Now()
			_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: &now, ID: inst.ID})
			if b, err := q.GetBackend(ctx, inst.BackendID); err == nil && b.Kind == "exedev" && sc.s.exedevRateCents > 0 {
				secs := now.Sub(inst.CreatedAt).Seconds()
				cents := int64(float64(sc.s.exedevRateCents) * secs / 3600)
				month := now.Format("2006-01")
				_ = q.AddBackendSpend(ctx, dbgen.AddBackendSpendParams{
					SpendMonth: month, SpendMonth_2: month, SpendCents: cents, SpendCents_2: cents, ID: b.ID,
				})
			}
		}
	}

	// Delete the runner record if GitHub has not already (GH-3).
	if job.RunnerID != nil && *job.RunnerID > 0 {
		if repo, err := q.GetRepo(ctx, job.RepoID); err == nil {
			dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if err := sc.s.deleteRunnerRecord(dctx, repo.InstallationID, repo.Owner, repo.Name, *job.RunnerID); err != nil {
				slog.Warn("scheduler: runner record delete failed", "job", job.ID, "error", err)
			}
			cancel()
		}
	}

	now := time.Now()
	_ = q.SetJobCleaned(ctx, dbgen.SetJobCleanedParams{CleanedAt: &now, Note: reason, ID: job.ID})
	_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "cleaned", Note: reason})
	sc.wakeNow()
}

// ---- placement ----

// place routes queued/waiting jobs (PRD §5): first matching rule, ordered
// backends, overflow waits, per-repo policy checks.
func (sc *scheduler) place() {
	ctx := sc.ctx
	q := dbgen.New(sc.s.DB)
	// Pick up backends rows that appeared since the last tick (the API
	// reloads on change; this covers everything else, including tests).
	_ = sc.reloadBackends()
	jobs, err := q.ListJobsByState(ctx, []string{"queued", "waiting"})
	if err != nil || len(jobs) == 0 {
		return
	}
	routes := sc.loadRoutes(ctx)
	backends := sc.loadBackendSnapshots(ctx)
	active, err := q.ListJobsByState(ctx, []string{"waiting", "routed", "provisioning", "runner_online", "running"})
	if err != nil {
		return
	}
	// usage: per backend live jobs and per rule+backend live jobs.
	backendUsage := map[int64]int{}
	ruleUsage := map[int64]map[int64]int{}
	for _, j := range active {
		if j.BackendID != nil {
			backendUsage[*j.BackendID]++
			if j.RouteID != nil {
				if ruleUsage[*j.RouteID] == nil {
					ruleUsage[*j.RouteID] = map[int64]int{}
				}
				ruleUsage[*j.RouteID][*j.BackendID]++
			}
		}
	}
	instances, _ := q.ListInstances(ctx)
	for _, inst := range instances {
		backendUsage[inst.BackendID]++
	}
	profiles := map[string]dbgen.Profile{}
	if rows, err := q.ListProfiles(ctx); err == nil {
		for _, p := range rows {
			profiles[p.Name] = p
		}
	}
	repos := map[int64]dbgen.Repo{}
	if rows, err := q.ListRepos(ctx); err == nil {
		for _, r := range rows {
			repos[r.ID] = r
		}
	}

	now := time.Now()
	for _, job := range jobs {
		sc.mu.Lock()
		busy := sc.provisioning[job.ID]
		sc.mu.Unlock()
		if busy {
			continue
		}
		sc.placeOne(ctx, q, job, routes, backends, backendUsage, ruleUsage, profiles, repos, now)
	}
}

func (sc *scheduler) placeOne(
	ctx context.Context, q *dbgen.Queries, job dbgen.Job,
	routes []routeRule, snapshots map[int64]backendSnapshot,
	backendUsage map[int64]int, ruleUsage map[int64]map[int64]int,
	profiles map[string]dbgen.Profile, repos map[int64]dbgen.Repo,
	now time.Time,
) {
	// Run context (event/fork) is a precondition: the fork policy needs it.
	if job.Event == "" {
		tries := sc.runCtxTries[job.ID]
		if tries >= 5 {
			sc.setJobNote(ctx, q, job, "failed", "could not read the workflow run from GitHub")
		} else {
			sc.setJobNote(ctx, q, job, "queued", "waiting for workflow run details")
		}
		return
	}

	repo, ok := repos[job.RepoID]
	if !ok {
		sc.setJobNote(ctx, q, job, "failed", "repository is no longer installed")
		return
	}

	// Fork PR policy (PRD §7): refuse creates no VM.
	if repo.ForkPolicy == "refuse" && job.ForkFullName != "" {
		_ = q.SetJobState(ctx, dbgen.SetJobStateParams{State: "refused", Note: "refused: fork PR (" + job.ForkFullName + ")", ID: job.ID})
		_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "refused", Note: "fork PR policy"})
		return
	}

	profile, ok := profiles[job.Profile]
	if !ok {
		sc.setJobNote(ctx, q, job, "failed", "profile "+job.Profile+" is not defined — add it on the Profiles page")
		return
	}
	// Repo-allowed profiles: a fork cannot escalate by editing the label.
	if allowed := strings.TrimSpace(repo.AllowedProfiles); allowed != "" && allowed != "[]" {
		var list []string
		_ = json.Unmarshal([]byte(allowed), &list)
		found := false
		for _, p := range list {
			if p == job.Profile {
				found = true
			}
		}
		if !found {
			sc.setJobNote(ctx, q, job, "refused", "profile "+job.Profile+" is not allowed for this repository")
			return
		}
	}

	// Per-repo concurrency cap (PRD §7: burn/spend control).
	if repo.ConcurrencyLimit > 0 {
		if n, err := q.CountActiveJobsByRepo(ctx, job.RepoID); err == nil && n >= repo.ConcurrencyLimit {
			sc.setJobNote(ctx, q, job, "waiting", fmt.Sprintf("repo concurrency limit reached (%d running)", repo.ConcurrencyLimit))
			return
		}
	}

	// Backoff after a provision failure: hold placement until it elapses.
	if job.Attempts > 0 {
		sc.mu.Lock()
		last := sc.lastAttempt[job.ID]
		sc.mu.Unlock()
		backoff := min(time.Duration(job.Attempts+1)*2*time.Second, 60*time.Second)
		if wait := backoff - time.Since(last); wait > 0 {
			// Keep the failure reason visible, append the retry timing.
			sc.setJobNote(ctx, q, job, "waiting", job.Note+fmt.Sprintf("; retrying in %s", wait.Round(time.Second)))
			return
		}
	}

	waitingSince := time.Now()
	if job.WaitingSince != nil {
		waitingSince = *job.WaitingSince
	}
	decision := route(routeInput{
		Job: jobForRoute{
			RepoFullName: job.FullName, Visibility: repo.Visibility,
			Profile: job.Profile, ProfileArch: profile.Arch,
			RepoAllowedOnHost: repo.AllowHost != 0,
		},
		Rules:        routes,
		Backends:     snapshots,
		RuleUsage:    ruleUsage,
		Now:          now,
		WaitingSince: waitingSince,
	})
	switch {
	case decision.Chosen:
		routeID := decision.RuleID
		_ = q.SetJobRoute(ctx, dbgen.SetJobRouteParams{BackendID: &decision.BackendID, RouteID: &routeID, ID: job.ID})
		_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "routed", Note: backendName(snapshots, decision.BackendID)})
		go sc.provision(job, decision.BackendID, profile, repo)
	default:
		sc.setJobNote(ctx, q, job, "waiting", decision.Reason)
	}
}

// setJobNote updates state+note when they actually changed (avoids
// updated_at churn on every tick).
func (sc *scheduler) setJobNote(ctx context.Context, q *dbgen.Queries, job dbgen.Job, state, note string) {
	if job.State == state && job.Note == note {
		return
	}
	_ = q.SetJobState(ctx, dbgen.SetJobStateParams{State: state, Note: note, ID: job.ID})
	if job.State != state {
		_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: state, Note: note})
	}
}

func backendName(snapshots map[int64]backendSnapshot, id int64) string {
	if b, ok := snapshots[id]; ok {
		return b.Name
	}
	return fmt.Sprintf("backend %d", id)
}

// loadRoutes reads the ordered rules.
func (sc *scheduler) loadRoutes(ctx context.Context) []routeRule {
	rows, err := dbgen.New(sc.s.DB).ListRoutes(ctx)
	if err != nil {
		return nil
	}
	out := make([]routeRule, 0, len(rows))
	for _, r := range rows {
		out = append(out, routeRule{
			ID: r.ID, MatchRepo: r.MatchRepo, MatchVisibility: r.MatchVisibility,
			MatchProfile: r.MatchProfile, Backends: parseRouteBackends(r.BackendsJson),
			OverflowWaitSeconds: int(r.OverflowWaitSeconds),
		})
	}
	return out
}

// loadBackendSnapshots merges the backends table, the hub's agent state
// and the cooldown bookkeeping into the router's view.
func (sc *scheduler) loadBackendSnapshots(ctx context.Context) map[int64]backendSnapshot {
	rows, err := dbgen.New(sc.s.DB).ListBackends(ctx)
	if err != nil {
		return map[int64]backendSnapshot{}
	}
	instances, _ := dbgen.New(sc.s.DB).ListInstances(ctx)
	live := map[int64]int{}
	for _, inst := range instances {
		live[inst.BackendID]++
	}
	sc.mu.Lock()
	cooldowns := make(map[int64]time.Time, len(sc.cooldownUntil))
	for k, v := range sc.cooldownUntil {
		cooldowns[k] = v
	}
	sc.mu.Unlock()

	now := time.Now()
	agentOnline := func(id int64) bool {
		_, _, _, online := sc.hub.AgentSnapshot(id)
		return online
	}
	out := make(map[int64]backendSnapshot, len(rows))
	for _, row := range rows {
		slots := int(row.Slots)
		if row.Kind == "agent" && agentOnline(row.ID) {
			if hubSlots, _, _, _ := sc.hub.AgentSnapshot(row.ID); hubSlots > 0 {
				slots = hubSlots
			}
		}
		// Routing health: a backend that failed three times in a row is
		// skipped until its cooldown expires (then retried — PRD §5);
		// an agent backend with no agent online is unhealthy too. The
		// stored health_state is dashboard display, not a routing gate.
		unhealthy := (row.ConsecutiveFailures >= healthFlunk && now.Before(cooldowns[row.ID])) ||
			(row.Kind == "agent" && !agentOnline(row.ID))
		spendOK := true
		if row.SpendCapCents > 0 && row.SpendCents >= row.SpendCapCents {
			spendOK = false
		}
		out[row.ID] = backendSnapshot{
			ID: row.ID, Name: row.Name, Kind: row.Kind, Arch: row.Arch,
			Enabled:   row.Enabled != 0,
			Unhealthy: unhealthy,
			FreeSlots: slots - live[row.ID],
			PublicOK:  row.Kind != "agent",
			SpendOK:   spendOK,
		}
	}
	return out
}

// ---- provisioning (PRD §4 steps 3–4) ----

func (sc *scheduler) provision(job dbgen.Job, backendID int64, profile dbgen.Profile, repo dbgen.Repo) {
	sc.mu.Lock()
	if sc.provisioning[job.ID] {
		sc.mu.Unlock()
		return
	}
	sc.provisioning[job.ID] = true
	sc.mu.Unlock()
	defer func() {
		sc.mu.Lock()
		delete(sc.provisioning, job.ID)
		sc.mu.Unlock()
	}()

	ctx := sc.ctx
	q := dbgen.New(sc.s.DB)
	backendRow, err := q.GetBackend(ctx, backendID)
	if err != nil {
		sc.provisionFailed(job.ID, backendID, "backend disappeared")
		return
	}

	// Backoff between attempts (2s, 4s, 8s… capped at 60s).
	sc.mu.Lock()
	last := sc.lastAttempt[job.ID]
	sc.lastAttempt[job.ID] = time.Now()
	sc.mu.Unlock()
	if !last.IsZero() && job.Attempts > 0 {
		backoff := min(time.Duration(job.Attempts+1)*2*time.Second, 60*time.Second)
		if time.Since(last) < backoff {
			sc.wakeNow()
			return
		}
	}

	be := sc.backendFor(backendID)
	if be == nil {
		sc.provisionFailed(job.ID, backendID, "backend is not configured")
		return
	}

	// 1. Instance row + name (tci-<instance id> doubles as the runner name
	// GitHub reports back in the in_progress webhook).
	res, err := q.InsertInstance(ctx, dbgen.InsertInstanceParams{
		BackendID: backendID, ExternalID: "", JobID: &job.ID,
	})
	if err != nil {
		sc.provisionFailed(job.ID, backendID, "db: "+err.Error())
		return
	}
	instanceID, _ := res.LastInsertId()
	name := fmt.Sprintf("tci-%d", instanceID)
	// Persist the deterministic external name BEFORE creating the VM: the
	// orphan sweep matches exe.dev's VM list against instance rows, and an
	// unnamed in-flight instance would be destroyed mid-provision.
	_ = q.SetInstanceRunning(ctx, dbgen.SetInstanceRunningParams{ExternalID: name, ID: instanceID})
	// 2. Mint the one-job runner credential (repo-scoped, PRD §4 step 3).
	runnerID, jit, err := sc.s.mintJITRunner(ctx, repo.InstallationID, repo.Owner, repo.Name, name, tinyCILabel(job.Profile))
	if err != nil {
		_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
		sc.provisionFailed(job.ID, backendID, "mint JIT runner: "+err.Error())
		return
	}

	// 3. Create the VM and start the runner in it (PRD §4 step 4).
	spec := backend.Spec{
		InstanceID: instanceID, Name: name, Profile: profile.Name, Arch: profile.Arch,
		CPU: int(profile.Cpu), MemoryMB: int(profile.MemoryMb), DiskGB: int(profile.DiskGb),
		Image: profile.Image, JITConfig: jit, CacheMode: job.CacheMode,
		RepoFullName: job.FullName, MaxMinutes: int(profile.MaxJobMinutes),
	}
	inst, err := be.Create(ctx, spec)
	if err != nil {
		_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
		sc.provisionFailed(job.ID, backendID, "create VM: "+err.Error())
		return
	}

	// 4. Record: runner_online, waiting for GitHub's in_progress.
	now := time.Now()
	_ = q.SetInstanceRunning(ctx, dbgen.SetInstanceRunningParams{ExternalID: inst.ExternalID, ID: instanceID})
	_ = q.SetJobProvisioned(ctx, dbgen.SetJobProvisionedParams{
		InstanceID: &instanceID, RunnerName: name, RunnerID: &runnerID,
		ProvisionedAt: &now, ID: job.ID,
	})
	_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "runner_online", Note: backendRow.Name + " · " + inst.ExternalID})
	sc.clearBackendFailure(backendID)
	sc.wakeNow()

	// 5. Watch for the runner exiting (crash safety net; teardown is
	// normally webhook-driven).
	go sc.awaitExit(job.ID, instanceID, inst.ExternalID, backendID)
}

// awaitExit waits for the runner process to end and, if GitHub has not
// reported completion by then, completes the job itself (the VM is
// destroyed either way — PRD §6: no VM outlives its job).
func (sc *scheduler) awaitExit(jobID, instanceID int64, externalID string, backendID int64) {
	be := sc.backendFor(backendID)
	if be == nil {
		return
	}
	for {
		if sc.ctx.Err() != nil {
			return
		}
		_, err := be.Wait(sc.ctx, externalID)
		ctx := context.Background()
		q := dbgen.New(sc.s.DB)
		inst, ierr := q.GetInstance(ctx, instanceID)
		if ierr != nil {
			return
		}
		if inst.State == "destroyed" {
			return // torn down through the webhook path
		}
		if err != nil && sc.ctx.Err() == nil {
			// Transient (agent reconnecting, API hiccup): keep watching.
			select {
			case <-sc.ctx.Done():
				return
			case <-time.After(15 * time.Second):
			}
			continue
		}
		job, jerr := q.GetJob(ctx, jobID)
		if jerr != nil || job.State == "completed" || job.State == "cleaned" || job.State == "refused" {
			_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
			return
		}
		// The runner died before GitHub reported completion.
		now := time.Now()
		_ = q.SetJobConclusion(ctx, dbgen.SetJobConclusionParams{Conclusion: "", FinishedAt: &now, ID: job.ID})
		_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "completed", Note: "runner exited before completion was reported"})
		go sc.teardown(jobID, "runner exited")
		return
	}
}

// provisionFailed: health tracking (RT-2) and requeue with backoff.
func (sc *scheduler) provisionFailed(jobID, backendID int64, msg string) {
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	job, err := q.GetJob(ctx, jobID)
	if err != nil {
		return
	}
	row, err := q.GetBackend(ctx, backendID)
	if err == nil {
		failures := row.ConsecutiveFailures + 1
		state, note := "degraded", msg
		if failures >= healthFlunk {
			state, note = "offline", fmt.Sprintf("%s (skipped after %d failures)", msg, failures)
		}
		_ = q.SetBackendHealth(ctx, dbgen.SetBackendHealthParams{
			HealthState: state, HealthNote: note, ConsecutiveFailures: failures, ID: backendID,
		})
		sc.mu.Lock()
		sc.cooldownUntil[backendID] = time.Now().Add(time.Duration(min(failures, 5)) * 30 * time.Second)
		sc.mu.Unlock()
	}
	_ = q.SetJobAttempts(ctx, dbgen.SetJobAttemptsParams{Attempts: job.Attempts + 1, ID: job.ID})
	note := "provision failed on " + backendName(nil, backendID) + ": " + msg
	if row.Name != "" {
		note = "provision failed on " + row.Name + ": " + msg
	}
	_ = q.SetJobState(ctx, dbgen.SetJobStateParams{State: "queued", Note: note, ID: job.ID})
	_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "queued", Note: note})
	slog.Warn("scheduler: provision failed", "job", jobID, "backend", backendID, "error", msg)
	sc.wakeNow()
}

func (sc *scheduler) clearBackendFailure(backendID int64) {
	_ = dbgen.New(sc.s.DB).SetBackendHealth(context.Background(), dbgen.SetBackendHealthParams{
		HealthState: "ok", HealthNote: "", ConsecutiveFailures: 0, ID: backendID,
	})
}

// tinyCILabel: the runs-on label that matches this profile.
func tinyCILabel(profile string) string {
	if profile == "default" {
		return "tiny-ci"
	}
	return "tiny-ci-" + profile
}

func timePtrNow() *time.Time { t := time.Now(); return &t }

// ---- reaper (RUN-4) ----

// reap destroys what must never outlive its job (PRD §6): instances past
// the profile's job ceiling, runners that never took a job, orphans the
// database does not know about, and instances stuck provisioning.
func (sc *scheduler) reap() {
	ctx := sc.ctx
	q := dbgen.New(sc.s.DB)

	instances, err := q.ListInstances(ctx)
	if err != nil {
		return
	}
	profiles := map[string]dbgen.Profile{}
	if rows, err := q.ListProfiles(ctx); err == nil {
		for _, p := range rows {
			profiles[p.Name] = p
		}
	}
	jobs := map[int64]dbgen.Job{}
	if rows, err := q.ListJobsByState(ctx, []string{"waiting", "routed", "provisioning", "runner_online", "running"}); err == nil {
		for _, j := range rows {
			jobs[j.ID] = j
		}
	}

	now := time.Now()
	for _, inst := range instances {
		var job dbgen.Job
		hasJob := false
		if inst.JobID != nil {
			job, hasJob = jobs[*inst.JobID]
		}
		switch {
		case inst.State == "provisioning" && now.Sub(inst.CreatedAt) > provisionTO:
			// crashed mid-provision (server restart): destroy and requeue
			sc.reapInstance(inst, "provisioning did not finish; requeued")
			if inst.JobID != nil {
				_ = q.SetJobState(ctx, dbgen.SetJobStateParams{State: "queued", Note: "requeued after interrupted provisioning", ID: *inst.JobID})
				_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: *inst.JobID, State: "queued", Note: "interrupted provisioning"})
			}
		case hasJob && job.State == "runner_online" && job.ProvisionedAt != nil &&
			now.Sub(*job.ProvisionedAt) > runnerIdle:
			// the VM's runner never took a job (PRD §6: 10 minutes)
			sc.reapInstance(inst, "runner never took a job within 10 minutes")
			if inst.JobID != nil {
				cnow := time.Now()
				_ = q.SetJobCleaned(ctx, dbgen.SetJobCleanedParams{CleanedAt: &cnow, Note: "runner idle: VM destroyed", ID: *inst.JobID})
				_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: *inst.JobID, State: "cleaned", Note: "runner idle 10 min"})
			}
		default:
			max := 60 * time.Minute
			if hasJob {
				if p, ok := profiles[job.Profile]; ok && p.MaxJobMinutes > 0 {
					max = time.Duration(p.MaxJobMinutes) * time.Minute
				}
			}
			if inst.State == "running" && now.Sub(inst.CreatedAt) > max {
				sc.reapInstance(inst, fmt.Sprintf("exceeded the profile's %s job ceiling", max))
			}
		}
	}

	// Orphan sweep (PRD §6): VMs tagged tiny-ci that the database does not
	// know about.
	sc.orphanSweep(ctx, instances)
}

// reapInstance destroys one instance (and logs the reason on the job).
func (sc *scheduler) reapInstance(inst dbgen.Instance, reason string) {
	ctx := sc.ctx
	q := dbgen.New(sc.s.DB)
	if be := sc.backendFor(inst.BackendID); be != nil {
		dctx, cancel := context.WithTimeout(ctx, time.Minute)
		_ = be.Destroy(dctx, inst.ExternalID)
		cancel()
	}
	now := time.Now()
	_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: &now, ID: inst.ID})
	slog.Warn("scheduler: reaped instance", "instance", inst.ExternalID, "reason", reason)
	if inst.JobID != nil {
		_ = q.InsertJobEvent(context.Background(), dbgen.InsertJobEventParams{JobID: *inst.JobID, State: "reaped", Note: reason})
	}
}

// orphanSweep compares backend List() with the instance table.
func (sc *scheduler) orphanSweep(ctx context.Context, known []dbgen.Instance) {
	knownIDs := map[string]bool{}
	for _, inst := range known {
		knownIDs[inst.ExternalID] = true
	}
	rows, err := dbgen.New(sc.s.DB).ListBackends(ctx)
	if err != nil {
		return
	}
	for _, row := range rows {
		be := sc.backendFor(row.ID)
		if be == nil {
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		list, err := be.List(lctx)
		cancel()
		if err != nil {
			continue
		}
		for _, inst := range list {
			if knownIDs[inst.ExternalID] {
				continue
			}
			dctx, cancel := context.WithTimeout(ctx, time.Minute)
			_ = be.Destroy(dctx, inst.ExternalID)
			cancel()
			slog.Warn("scheduler: destroyed orphan instance", "backend", row.Name, "instance", inst.ExternalID)
		}
	}
}

// ---- reconcile / resync ----

// recoverJobs runs once at start: finish teardowns that a restart
// interrupted, and resubmit provisioning jobs that never got an instance.
func (sc *scheduler) recoverJobs() {
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	completed, err := q.ListJobsInStates(ctx, dbgen.ListJobsInStatesParams{
		States: []string{"completed"}, Limit: 500,
	})
	if err == nil {
		for _, job := range completed {
			if job.InstanceID == nil {
				continue
			}
			inst, err := q.GetInstance(ctx, *job.InstanceID)
			if err == nil && inst.State != "destroyed" {
				go sc.teardown(job.ID, "recovered after restart")
			}
		}
	}
	// Jobs marked provisioning whose instance row is gone: requeue.
	prov, err := q.ListJobsByState(ctx, []string{"provisioning"})
	if err != nil {
		return
	}
	for _, job := range prov {
		if job.InstanceID == nil {
			_ = q.SetJobState(ctx, dbgen.SetJobStateParams{State: "queued", Note: "requeued after restart", ID: job.ID})
			continue
		}
		inst, err := q.GetInstance(ctx, *job.InstanceID)
		if err != nil || inst.State == "destroyed" {
			_ = q.SetJobState(ctx, dbgen.SetJobStateParams{State: "queued", Note: "requeued after restart", ID: job.ID})
		} else {
			go sc.awaitExit(job.ID, inst.ID, inst.ExternalID, inst.BackendID)
		}
	}
}

// syncGithub refreshes installations, repos and visibility (PRD §7: a repo
// switched private→public re-routes immediately) and redelivers failed
// webhook deliveries (GH-4).
func (sc *scheduler) syncGithub() {
	ctx, cancel := context.WithTimeout(sc.ctx, 2*time.Minute)
	defer cancel()
	q := dbgen.New(sc.s.DB)

	installations, err := sc.s.listInstallations(ctx)
	if err != nil {
		if !errors.Is(err, errNoGithubApp) {
			slog.Warn("scheduler: installation sync failed", "error", err)
		}
		return
	}
	for _, inst := range installations {
		if _, err := q.UpsertInstallation(ctx, dbgen.UpsertInstallationParams{
			ID: inst.ID, AccountLogin: inst.Accnt.Login, AccountType: inst.Accnt.Type,
		}); err != nil {
			continue
		}
		repos, err := sc.s.listInstallationRepos(ctx, inst.ID)
		if err != nil {
			continue
		}
		for _, r := range repos {
			vis := r.Visibility
			if vis == "" {
				vis = "private"
			}
			_, _ = q.UpsertRepo(ctx, dbgen.UpsertRepoParams{
				ID: r.ID, InstallationID: inst.ID, FullName: r.FullName, Owner: r.Owner,
				Name: r.Name, Visibility: vis, DefaultBranch: r.DefaultBranch,
			})
		}
	}

	if n, err := sc.s.redeliverFailedDeliveries(ctx); err != nil {
		slog.Warn("scheduler: webhook redelivery check failed", "error", err)
	} else if n > 0 {
		slog.Info("scheduler: asked GitHub to redeliver failed webhooks", "count", n)
	}
}

// ---- hub events ----

func (sc *scheduler) onHubEvent(ev hubEvent) {
	ctx := context.Background()
	switch ev.Kind {
	case "hello":
		// agent came online: clear the backend's health
		_ = dbgen.New(sc.s.DB).SetBackendHealth(ctx, dbgen.SetBackendHealthParams{
			HealthState: "ok", HealthNote: "", ConsecutiveFailures: 0, ID: ev.BackendID,
		})
		sc.wakeNow()
	case "gone":
		// The agent dropped: mark it offline at once so routing overflows.
		if ev.AgentID != 0 {
			_ = dbgen.New(sc.s.DB).SetAgentOnline(ctx, dbgen.SetAgentOnlineParams{
				Online: 0, LastSeenAt: timePtrNow(), ID: ev.AgentID,
			})
		}
		sc.wakeNow()
	case "exited":
		q := dbgen.New(sc.s.DB)
		inst, err := q.GetInstanceByExternal(ctx, dbgen.GetInstanceByExternalParams{
			BackendID: ev.BackendID, ExternalID: ev.ExternalID,
		})
		if err != nil {
			return
		}
		if inst.JobID == nil {
			sc.reapInstance(inst, "runner exited with no job attached")
			return
		}
		go sc.awaitExit(*inst.JobID, inst.ID, inst.ExternalID, inst.BackendID)
	}
}
