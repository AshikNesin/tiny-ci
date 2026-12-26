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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

const (
	placeTick   = 2 * time.Second
	slowTick    = 30 * time.Second
	syncTick    = 5 * time.Minute
	runnerIdle  = 10 * time.Minute // runner_online without in_progress (PRD §6)
	provisionTO = 3 * time.Minute  // stuck mid-provision after a restart (never while provisioning)
	healthFlunk = 3                // failures before a backend is skipped
)

type scheduler struct {
	s      *Server
	hub    *agentHub
	wake   chan struct{}
	events chan hubEvent

	mu            sync.Mutex
	backends      *backendRegistry
	provisioning  map[int64]bool
	tearing       map[int64]bool
	retry         map[int64]*jobRetry // placement retry state (placement.go)
	syncing       atomic.Bool         // a requestSync is running
	cooldownUntil map[int64]time.Time
	startedAt     time.Time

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
		backends: newBackendRegistry(s.productionBackends),

		provisioning:  map[int64]bool{},
		tearing:       map[int64]bool{},
		retry:         map[int64]*jobRetry{},
		cooldownUntil: map[int64]time.Time{},
	}
}

func (sc *scheduler) start() {
	sc.ctx, sc.cancel = context.WithCancel(context.Background())
	sc.startedAt = time.Now()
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
			sc.hub.markStaleAgentsOffline(sc.ctx)
			sc.retireGoneSessions()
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

// reloadBackends syncs the live backends with the table (backends.go).
// Called on start, whenever the dashboard changes a backend, and on each
// placement pass.
func (sc *scheduler) reloadBackends() error {
	rows, err := dbgen.New(sc.s.DB).ListBackends(context.Background())
	if err != nil {
		return err
	}
	for _, err := range sc.backends.sync(rows) {
		slog.Error("scheduler: backend unavailable", "error", err)
	}
	return nil
}

func (sc *scheduler) backendFor(id int64) backend.Backend { return sc.backends.get(id) }

// ---- webhook-driven transitions ----

// jobQueued is workflow_job: queued (GH-2): record the job and let the
// placement pass route it.
func (sc *scheduler) jobQueued(ctx context.Context, ev workflowJobEvent) error {
	q := dbgen.New(sc.s.DB)
	repo := ev.Repository

	// The repo must belong to a known installation (PRD §7).
	if ev.Installation == nil || ev.Installation.ID == 0 {
		slog.Warn("scheduler: job for unknown installation; ignoring", "repo", repo.FullName)
		return nil
	}
	if _, err := q.UpsertInstallation(ctx, dbgen.UpsertInstallationParams{
		ID: ev.Installation.ID, AccountLogin: repo.Owner.Login, AccountType: repo.Owner.Type,
	}); err != nil {
		return fmt.Errorf("upsert installation: %w", err)
	}
	if err := upsertRepo(ctx, q, ev.Installation.ID, repo.githubRepo()); err != nil {
		return fmt.Errorf("upsert repo: %w", err)
	}

	profile, ok := profileFromLabels(ev.WorkflowJob.Labels)
	if !ok {
		profile = "hosted"
	}
	labels, _ := json.Marshal(ev.WorkflowJob.Labels)
	now := time.Now()
	res, err := q.InsertJob(ctx, dbgen.InsertJobParams{
		GithubJobID: ev.WorkflowJob.ID, RepoID: repo.ID, FullName: repo.FullName,
		RunID: ev.WorkflowJob.RunID, RunAttempt: ev.WorkflowJob.RunAttempt,
		JobName: ev.WorkflowJob.Name, HtmlUrl: ev.WorkflowJob.HTMLURL,
		Labels: string(labels), Profile: profile, QueuedAt: &now, HeadSha: ev.WorkflowJob.HeadSHA,
	})
	if err != nil {
		return fmt.Errorf("insert job: %w", err)
	}
	// An upsert: a repeated queued event must not log a second "queued"
	// (and LastInsertId is stale after the UPDATE branch).
	if n, _ := res.RowsAffected(); n > 0 {
		if job, err := q.GetJobByGithubID(ctx, ev.WorkflowJob.ID); err == nil && job.State == "queued" && job.Event == "" {
			_ = q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: job.ID, State: "queued", Note: "workflow_job queued"})
		}
	}
	// The placement pass fetches the run context (event / fork / branch):
	// the trust decisions need it, and nothing a job reports does (PRD §7).
	if job, err := q.GetJobByGithubID(ctx, ev.WorkflowJob.ID); err == nil {
		if isRoutedJob(job) {
			if id, _ := routedRelayID(ev.WorkflowJob.Labels); id != 0 {
				_ = q.SetJobRunnerLabel(ctx, dbgen.SetJobRunnerLabelParams{RunnerLabel: routedLabel(id), ID: job.ID})
			}
		} else if profile == "hosted" {
			sc.noteProviderJob(ctx, job, ev.WorkflowJob.Labels)
		}
	}
	sc.wakeNow()
	return nil
}

// fetchRunContext fills the job's event/fork/branch fields from the
// workflow run. place() starts it (and retries it with backoff); after
// runCtxMaxTries failures the job proceeds as untrusted: event "unknown",
// no branch, so it never writes the cache (fails safe).
func (sc *scheduler) fetchRunContext(job dbgen.Job) {
	q := dbgen.New(sc.s.DB)
	ctx, cancel := context.WithTimeout(sc.ctx, 30*time.Second)
	defer cancel()
	defer sc.wakeNow()

	var rc runContext
	repo, err := q.GetRepo(ctx, job.RepoID)
	if err == nil {
		rc, err = sc.s.getRunContext(ctx, repo.InstallationID, repo.Owner, repo.Name, job.RunID)
	}
	sc.mu.Lock()
	r := sc.retry[job.ID]
	if r == nil {
		r = &jobRetry{}
		sc.retry[job.ID] = r
	}
	r.RunCtxFetching = false
	if err != nil {
		r.RunCtxTries++
	}
	tries := r.RunCtxTries
	sc.mu.Unlock()
	if err != nil {
		if tries < runCtxMaxTries {
			slog.Warn("scheduler: could not fetch run context; will retry", "job", job.ID, "error", err)
			return
		}
		slog.Error("scheduler: giving up on run context; job stays untrusted", "job", job.ID, "error", err)
		rc = runContext{Event: "unknown", TargetFullName: job.FullName}
	}
	fork := forkOf(rc)
	if err := q.SetJobRunContext(ctx, dbgen.SetJobRunContextParams{
		HeadBranch: rc.HeadBranch, Event: rc.Event, ForkFullName: fork, ID: job.ID,
	}); err != nil {
		slog.Error("scheduler: save run context", "error", err)
	}
	if fork != "" {
		sc.forkSeen(job.RepoID)
	}
}

// forkOf: the fork a run came from ("" when it is not a fork PR).
func forkOf(rc runContext) string {
	if rc.Event == "pull_request" && rc.HeadRepo != "" && rc.HeadRepo != rc.TargetFullName {
		return rc.HeadRepo
	}
	return ""
}

// forkSeen records the repo's first fork PR job. If the repo does not
// trust forks (forkLocked), routing keeps its jobs off hosts from now on.
func (sc *scheduler) forkSeen(repoID int64) {
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	n, err := q.MarkRepoForkSeen(ctx, dbgen.MarkRepoForkSeenParams{ForkSeenAt: timePtrNow(), ID: repoID})
	if err != nil || n == 0 {
		return
	}
	if repo, err := q.GetRepo(ctx, repoID); err == nil && forkLocked(repo) {
		slog.Warn("scheduler: repo runs fork PRs; keeping its jobs off hosts", "repo", repo.FullName, "fork_policy", repo.ForkPolicy)
		sc.withdrawLockedHostRunners(ctx)
	}
}

// withdrawLockedHostRunners destroys host VMs whose runner still waits for
// a job of a fork-locked repo: it would take a fork job as readily as the
// one it was started for. The job goes back to the queue (and so to
// exe.dev). Run on every placement pass, it also catches a VM that was
// already provisioning when the repo was locked.
func (sc *scheduler) withdrawLockedHostRunners(ctx context.Context) {
	q := dbgen.New(sc.s.DB)
	jobs, err := q.ListJobsByState(ctx, []string{"runner_online"})
	if err != nil || len(jobs) == 0 {
		return
	}
	var kinds map[int64]string
	repos := map[int64]dbgen.Repo{}
	for _, job := range jobs {
		if job.InstanceID == nil {
			continue
		}
		repo, ok := repos[job.RepoID]
		if !ok {
			if repo, err = q.GetRepo(ctx, job.RepoID); err != nil {
				continue
			}
			repos[job.RepoID] = repo
		}
		if !forkLocked(repo) {
			continue
		}
		inst, err := q.GetInstance(ctx, *job.InstanceID)
		if err != nil || inst.State == "destroyed" {
			continue
		}
		if kinds == nil {
			kinds = map[int64]string{}
			if rows, err := q.ListBackends(ctx); err == nil {
				for _, b := range rows {
					kinds[b.ID] = b.Kind
				}
			}
		}
		if kinds[inst.BackendID] != "agent" {
			continue
		}
		const why = "repo runs fork PRs: idle host runner withdrawn"
		if !sc.move(ctx, job.ID, jobMove{
			From: "runner_online", To: "queued", Note: why + "; requeued",
			Set: func(q *dbgen.Queries) error { return q.ClearJobInstance(ctx, job.ID) },
		}) {
			continue // its runner took a job meanwhile: guardHostRunner checks that one
		}
		sc.reapInstance(inst, why)
		if job.RunnerID != nil {
			sc.dropRunnerRecord(repo, *job.RunnerID)
		}
		sc.wakeNow()
	}
}

// guardHostRunner is the safety net behind forkLocked: a fork PR job the
// repo does not trust must never run on a host, but routing cannot stop a
// host runner that was already up when the first fork job appeared. If
// one took such a job, its VM is destroyed at once (the GitHub job then
// fails). A job whose run context cannot be read is treated as a fork.
//
// A cloud session's runner is held to more: only its own pull request's
// jobs (sessionOwns). The session's runner also refuses others itself
// before their first step (agent/session_hook.go); this is the second lock.
func (sc *scheduler) guardHostRunner(jobID int64, runnerName string) {
	ctx := sc.ctx
	q := dbgen.New(sc.s.DB)
	inst, ok := sc.runnerInstance(ctx, runnerName)
	if !ok {
		return
	}
	b, err := q.GetBackend(ctx, inst.BackendID)
	if err != nil || (b.Kind != "agent" && b.Kind != kindSession) {
		return
	}
	job, err := q.GetJob(ctx, jobID)
	if err != nil {
		return
	}
	repo, err := q.GetRepo(ctx, job.RepoID)
	if err != nil {
		return
	}
	// A job taken straight from the queue may not have its run context yet.
	for try := 0; job.Event == "" && try < 3; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		rc, err := sc.s.getRunContext(ctx, repo.InstallationID, repo.Owner, repo.Name, job.RunID)
		if err != nil {
			continue
		}
		fork := forkOf(rc)
		if err := q.SetJobRunContext(ctx, dbgen.SetJobRunContextParams{
			HeadBranch: rc.HeadBranch, Event: rc.Event, ForkFullName: fork, ID: job.ID,
		}); err == nil {
			job.Event, job.ForkFullName, job.HeadBranch = rc.Event, fork, rc.HeadBranch
		}
	}
	var reason string
	switch {
	case job.Event == "":
		reason = "could not confirm the job is not a fork PR; host VM destroyed"
	case untrustedFork(job, repo):
		sc.forkSeen(repo.ID)
		reason = fmt.Sprintf("fork PR (%s) took a host runner; VM destroyed (fork policy: %s)", job.ForkFullName, repo.ForkPolicy)
	case b.Kind == kindSession && !sc.ownSessionJob(ctx, job, repo, b.ID):
		reason = "the job is not from the cloud session's own pull request; its runner was destroyed"
	default:
		return
	}
	slog.Warn("scheduler: stopped a job on a host runner", "job", job.GithubJobID, "runner", runnerName, "reason", reason)
	// Re-read: adoption may have moved the VM to this job since the lookup.
	if cur, err := q.GetInstance(ctx, inst.ID); err == nil {
		inst = cur
	}
	if inst.JobID != nil && *inst.JobID != job.ID {
		// Not adopted (e.g. a refused fork job took it): the job the VM
		// was started for still waits on it. Send that job back to the
		// queue before the VM goes, or it would wait on a dead runner.
		if owner, err := q.GetJob(ctx, *inst.JobID); err == nil && owner.State == "runner_online" &&
			owner.InstanceID != nil && *owner.InstanceID == inst.ID {
			sc.move(ctx, owner.ID, jobMove{
				From: "runner_online", To: "queued", Note: "its host runner was taken by a fork PR job and destroyed; requeued",
				Set: func(q *dbgen.Queries) error { return q.ClearJobInstance(ctx, owner.ID) },
			})
			sc.wakeNow()
		}
	}
	sc.reapInstance(inst, reason)
	if inst.JobID != nil && *inst.JobID == job.ID {
		now := time.Now()
		if sc.move(ctx, job.ID, jobMove{
			From: job.State, To: "completed", Note: reason, Event: reason,
			Set: func(q *dbgen.Queries) error {
				return q.SetJobConclusion(ctx, dbgen.SetJobConclusionParams{Conclusion: "", FinishedAt: &now, ID: job.ID})
			},
		}) {
			go sc.teardown(job.ID, reason)
		}
	}
}

func (sc *scheduler) ownSessionJob(ctx context.Context, job dbgen.Job, repo dbgen.Repo, backendID int64) bool {
	sess, err := dbgen.New(sc.s.DB).GetCISession(ctx, backendID)
	return err == nil && sessionOwns(job, repo, sessionRef{BackendID: backendID, RepoID: sess.RepoID, Branch: sess.Branch})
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
	setRunner := func(q *dbgen.Queries) error {
		return q.SetJobRunner(ctx, dbgen.SetJobRunnerParams{RunnerName: runnerName, StartedAt: &now, ID: job.ID})
	}
	// Whatever the bookkeeping below does, check that no untrusted fork PR
	// job is running on a host (forkLocked's safety net).
	jobID := job.ID
	defer func() { go sc.guardHostRunner(jobID, runnerName) }()
	// A fork job whose run context is known locks its repo before any
	// bookkeeping below can requeue a job onto a host.
	if job.ForkFullName != "" {
		if repo, err := q.GetRepo(ctx, job.RepoID); err == nil && untrustedFork(job, repo) {
			sc.forkSeen(repo.ID)
		}
	}
	// GitHub gives a JIT runner any queued job with its labels, not the
	// one tiny-ci minted it for: with two jobs queued together (a matrix),
	// job B's VM often runs job A. Follow the runner, not the plan.
	if inst, ok := sc.runnerInstance(ctx, runnerName); ok && (inst.JobID == nil || *inst.JobID != job.ID) {
		if !sc.adoptRunner(ctx, job, inst, runnerName, now) {
			return
		}
		if job, err = q.GetJob(ctx, job.ID); err == nil {
			sc.markRunning(job, runnerName)
		}
		sc.wakeNow()
		return
	}
	switch job.State {
	case "queued", "waiting":
		note := "picked up by a runner tiny-ci did not create"
		event := "unknown runner " + runnerName
		if job.ProviderID != nil {
			if p, err := q.GetProvider(ctx, *job.ProviderID); err == nil {
				note = "picked up by " + p.Name
				event = p.Name + " · " + runnerName
			}
		}
		sc.move(ctx, job.ID, jobMove{
			From: job.State, To: "running", Note: note,
			Event: event, Set: setRunner,
		})
	case "provisioning", "runner_online", "running":
		if job.State != "running" &&
			!sc.move(ctx, job.ID, jobMove{From: job.State, To: "running", Event: runnerName, Set: setRunner}) {
			return // the job moved on (completed) while this webhook was in flight
		}
		sc.markRunning(job, runnerName)
	default:
		return
	}
	if job.ProviderID != nil {
		sc.trackProviderStart(job)
	}
	sc.wakeNow()
}

// markRunning records what follows a job's in_progress: its cache trust
// mode, the runner on its instance, and cache use.
func (sc *scheduler) markRunning(job dbgen.Job, runnerName string) {
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	_ = q.SetJobCacheMode(ctx, dbgen.SetJobCacheModeParams{CacheMode: sc.cacheModeFor(job), ID: job.ID})
	if job.InstanceID != nil {
		_ = q.SetInstanceRunner(ctx, dbgen.SetInstanceRunnerParams{RunnerName: runnerName, ID: *job.InstanceID})
		sc.touchCacheUse(job)
	}
}

// runnerInstance finds the live instance behind a runner name tiny-ci
// minted ("tci-<instance id>", see provision).
func (sc *scheduler) runnerInstance(ctx context.Context, runnerName string) (dbgen.Instance, bool) {
	rest, ok := strings.CutPrefix(runnerName, "tci-")
	if !ok {
		return dbgen.Instance{}, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return dbgen.Instance{}, false
	}
	inst, err := dbgen.New(sc.s.DB).GetInstance(ctx, id)
	if err != nil || inst.State == "destroyed" || fmt.Sprintf("tci-%d", inst.ID) != runnerName {
		return dbgen.Instance{}, false
	}
	return inst, true
}

// adoptRunner moves instance inst (whose runner just took job x) onto x,
// in one transaction. The job the VM was minted for (prev) is not left
// pointing at a runner that is busy with someone else's job:
//   - if x had a VM of its own that is up, prev gets it (a swap);
//   - otherwise prev goes back to the queue for a fresh VM (if prev is
//     still provisioning, provision notices the adoption and requeues it).
//
// Without this, x's completion destroyed prev's planned VM, the runner
// exiting "completed" prev, and prev's GitHub job stayed queued forever.
func (sc *scheduler) adoptRunner(ctx context.Context, x dbgen.Job, inst dbgen.Instance, runnerName string, now time.Time) bool {
	switch x.State {
	case "queued", "waiting", "provisioning", "runner_online":
	default:
		return false // already running elsewhere or finished: a stale event
	}
	q := dbgen.New(sc.s.DB)
	var prev *dbgen.Job
	if inst.JobID != nil {
		if p, err := q.GetJob(ctx, *inst.JobID); err == nil {
			prev = &p
		}
	}
	// x's own VM, if one is up and idle (its runner has not taken a job).
	var spare *dbgen.Instance
	if x.InstanceID != nil && *x.InstanceID != inst.ID {
		if i2, err := q.GetInstance(ctx, *x.InstanceID); err == nil && i2.State == "running" {
			spare = &i2
		}
	}

	// The runner record and boot time travel with the VM.
	var runnerID *int64
	provisionedAt := &now
	if prev != nil && prev.InstanceID != nil && *prev.InstanceID == inst.ID {
		runnerID, provisionedAt = prev.RunnerID, prev.ProvisionedAt
	}
	prevNote := ""
	if prev != nil {
		prevNote = fmt.Sprintf(" (minted for job %d)", prev.GithubJobID)
	}
	backendID := inst.BackendID
	steps := []jobStep{{JobID: x.ID, Move: jobMove{
		From: x.State, To: "running", Event: runnerName + prevNote,
		Set: func(q *dbgen.Queries) error {
			if err := q.SetInstanceJob(ctx, dbgen.SetInstanceJobParams{JobID: &x.ID, ID: inst.ID}); err != nil {
				return err
			}
			if err := q.SetJobInstance(ctx, dbgen.SetJobInstanceParams{
				InstanceID: &inst.ID, BackendID: &backendID, RunnerName: runnerName,
				RunnerID: runnerID, ProvisionedAt: provisionedAt, ID: x.ID,
			}); err != nil {
				return err
			}
			if spare != nil && (prev == nil || !canTakeSpare(*prev)) {
				// Nobody to hand x's idle VM to: unowned, it is adopted
				// by the next job its runner takes, or reaped when idle.
				if err := q.SetInstanceJob(ctx, dbgen.SetInstanceJobParams{JobID: nil, ID: spare.ID}); err != nil {
					return err
				}
			}
			return q.SetJobRunner(ctx, dbgen.SetJobRunnerParams{RunnerName: runnerName, StartedAt: &now, ID: x.ID})
		},
	}}}
	if prev != nil && canTakeSpare(*prev) {
		took := fmt.Sprintf("its runner %s took job %d", runnerName, x.GithubJobID)
		switch {
		case spare != nil:
			sp, spBackend := *spare, spare.BackendID
			steps = append(steps, jobStep{JobID: prev.ID, Move: jobMove{
				From: prev.State, To: "runner_online",
				Note: took + "; runs on " + x.RunnerName + " instead",
				Set: func(q *dbgen.Queries) error {
					if err := q.SetInstanceJob(ctx, dbgen.SetInstanceJobParams{JobID: &prev.ID, ID: sp.ID}); err != nil {
						return err
					}
					return q.SetJobInstance(ctx, dbgen.SetJobInstanceParams{
						InstanceID: &sp.ID, BackendID: &spBackend, RunnerName: x.RunnerName,
						RunnerID: x.RunnerID, ProvisionedAt: x.ProvisionedAt, ID: prev.ID,
					})
				},
			}})
		case prev.State == "runner_online":
			steps = append(steps, jobStep{JobID: prev.ID, Move: jobMove{
				From: prev.State, To: "queued", Note: took + "; requeued for a new VM",
				Set: func(q *dbgen.Queries) error { return q.ClearJobInstance(ctx, prev.ID) },
			}})
		}
	}
	moved, err := jobLedger{db: sc.s.DB}.moveAll(ctx, steps...)
	if err != nil {
		slog.Error("scheduler: adopt runner", "job", x.ID, "runner", runnerName, "error", err)
	}
	if moved {
		slog.Info("scheduler: runner took a different job than it was minted for",
			"runner", runnerName, "job", x.GithubJobID, "minted_for", prevNote)
	}
	return moved
}

// canTakeSpare: may this job (whose VM was adopted) be given another VM?
// Only while it still waits for its runner.
func canTakeSpare(j dbgen.Job) bool {
	return j.State == "provisioning" || j.State == "runner_online"
}

// cacheModeFor applies the cache trust rule (cacheMode, PRD §8) to a job,
// with the repo's cache-write branches.
func (sc *scheduler) cacheModeFor(job dbgen.Job) string {
	repo, err := dbgen.New(sc.s.DB).GetRepo(context.Background(), job.RepoID)
	if err != nil {
		return "read-only"
	}
	return cacheMode(job.ForkFullName != "", job.HeadBranch, cacheWriteBranches(repo))
}

// touchCacheUse records a cache hit/miss on the backend the job ran on.
func (sc *scheduler) touchCacheUse(job dbgen.Job) {
	if job.BackendID == nil {
		return
	}
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	if b, err := q.GetBackend(ctx, *job.BackendID); err == nil && b.Kind == kindSession {
		return // its disk goes with the session: there is no cache to track
	}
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
	if !sc.move(ctx, job.ID, jobMove{From: job.State, To: "completed", Event: conclusion, Set: func(q *dbgen.Queries) error {
		return q.SetJobConclusion(ctx, dbgen.SetJobConclusionParams{Conclusion: conclusion, FinishedAt: &now, ID: job.ID})
	}}) {
		return // another path moved it first; that path tears down
	}
	if job.ProviderID != nil {
		if cur, err := q.GetJob(ctx, job.ID); err == nil {
			sc.trackProviderFinish(cur)
		}
	}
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
	sc.move(ctx, job.ID, jobMove{From: job.State, To: "cleaned", Note: reason, Set: func(q *dbgen.Queries) error {
		return q.SetJobCleaned(ctx, dbgen.SetJobCleanedParams{CleanedAt: &now, ID: job.ID})
	}})
	sc.wakeNow()
}

// ---- placement ----

// place runs one placement pass (placement.go): each queued or waiting
// job gets a decision, routed jobs reserve their slot before the next job
// is decided, and provisioning starts in the background.
func (sc *scheduler) place() {
	ctx := sc.ctx
	q := dbgen.New(sc.s.DB)
	// Pick up backends rows that changed since the last tick (the API
	// reloads on change; this covers everything else, including tests).
	_ = sc.reloadBackends()
	sc.withdrawLockedHostRunners(ctx)
	jobs, err := q.ListJobsByState(ctx, []string{"queued", "waiting"})
	if err != nil {
		return
	}
	sc.pruneRetry(jobs)
	if len(jobs) == 0 {
		return
	}
	pass, err := sc.loadPlacementPass(ctx, q)
	if err != nil {
		return
	}
	for _, job := range jobs {
		sc.mu.Lock()
		busy := sc.provisioning[job.ID]
		rt := sc.retryFor(job.ID)
		sc.mu.Unlock()
		if busy {
			continue
		}
		if isRelayJob(job) {
			if job.Event == "" {
				sc.mu.Lock()
				r := sc.retry[job.ID]
				if r == nil {
					r = &jobRetry{}
					sc.retry[job.ID] = r
				}
				fetch := !r.RunCtxFetching && pass.now.Sub(r.RunCtxLastTry) >= runCtxBackoff(r.RunCtxTries)
				if fetch {
					r.RunCtxFetching, r.RunCtxLastTry = true, pass.now
				}
				sc.mu.Unlock()
				if fetch {
					go sc.fetchRunContext(job)
				}
				sc.setJobNote(ctx, q, job, "queued", "waiting for workflow run details")
				continue
			}
			sc.mu.Lock()
			sc.provisioning[job.ID] = true
			sc.mu.Unlock()
			go sc.answerRelay(job)
			continue
		}
		a := pass.decide(job, rt)
		switch a.Kind {
		case actFetchRunCtx:
			sc.mu.Lock()
			r := sc.retry[job.ID]
			if r == nil {
				r = &jobRetry{}
				sc.retry[job.ID] = r
			}
			r.RunCtxFetching, r.RunCtxLastTry = true, pass.now
			sc.mu.Unlock()
			go sc.fetchRunContext(job)
			sc.setJobNote(ctx, q, job, a.State, a.Note)
		case actRoute:
			backendID := a.BackendID
			var routeID *int64 // nil: a session, not a rule
			if a.RuleID != 0 {
				routeID = &a.RuleID
			}
			if !sc.move(ctx, job.ID, jobMove{
				From: job.State, To: "provisioning", Event: "routed to " + pass.backendName(a.BackendID),
				Set: func(q *dbgen.Queries) error {
					return q.SetJobRoute(ctx, dbgen.SetJobRouteParams{BackendID: &backendID, RouteID: routeID, ID: job.ID})
				},
			}) {
				continue // completed or cancelled since the pass read it: no VM
			}
			pass.reserve(job, a.BackendID, a.RuleID)
			if a.RuleID != 0 {
				if rule := ruleByID(pass.routes, a.RuleID); rule != nil && rule.Strategy == "round_robin" {
					sc.setRRCursor(ctx, "direct", pass.cursor+1)
					pass.cursor++
				}
			}
			profile, repo := pass.profiles[job.Profile], pass.repos[job.RepoID]
			sc.mu.Lock()
			sc.provisioning[job.ID] = true // claimed before the goroutine runs
			sc.mu.Unlock()
			go sc.provision(job, a.BackendID, profile, repo)
		default:
			sc.setJobNote(ctx, q, job, a.State, a.Note)
		}
	}
}

// retryFor returns a copy of a job's retry state; callers hold mu.
func (sc *scheduler) retryFor(jobID int64) jobRetry {
	if r := sc.retry[jobID]; r != nil {
		return *r
	}
	return jobRetry{}
}

// pruneRetry forgets retry state for jobs that left placement.
func (sc *scheduler) pruneRetry(placeable []dbgen.Job) {
	keep := make(map[int64]bool, len(placeable))
	for _, j := range placeable {
		keep[j.ID] = true
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	for id := range sc.retry {
		if !keep[id] && !sc.provisioning[id] {
			delete(sc.retry, id)
		}
	}
}

// move applies a transition through the job ledger; false means the job
// was no longer where the caller saw it (or the write failed, logged).
func (sc *scheduler) move(ctx context.Context, jobID int64, m jobMove) bool {
	ok, err := jobLedger{db: sc.s.DB}.move(ctx, jobID, m)
	if err != nil {
		slog.Error("scheduler: job transition", "job", jobID, "error", err)
	}
	return ok
}

// setJobNote updates state+note when they actually changed (avoids
// updated_at churn on every tick). Entering "waiting" stamps
// waiting_since once, which the router's overflow wait counts from.
func (sc *scheduler) setJobNote(ctx context.Context, q *dbgen.Queries, job dbgen.Job, state, note string) {
	if job.State == state && job.Note == note {
		return
	}
	m := jobMove{From: job.State, To: state, Note: note}
	if state == "waiting" {
		m.Set = func(q *dbgen.Queries) error {
			return q.SetJobWaitingSince(ctx, dbgen.SetJobWaitingSinceParams{WaitingSince: timePtrNow(), ID: job.ID})
		}
	}
	sc.move(ctx, job.ID, m)
}

func ruleByID(rules []routeRule, id int64) *routeRule {
	for i := range rules {
		if rules[i].ID == id {
			return &rules[i]
		}
	}
	return nil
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
			ID: r.ID, Position: int(r.Position), MatchRepo: r.MatchRepo, MatchVisibility: r.MatchVisibility,
			MatchProfile: r.MatchProfile, Backends: parseRouteBackends(r.BackendsJson),
			OverflowWaitSeconds: int(r.OverflowWaitSeconds),
			Strategy:            r.Strategy, Providers: parseProviderIDs(r.ProvidersJson),
		})
	}
	return out
}

// loadBackendSnapshots merges the backends table, the hub's agent state,
// the cooldown bookkeeping and each backend's occupied slots into the
// router's view.
func (sc *scheduler) loadBackendSnapshots(ctx context.Context, occupied map[int64]int) map[int64]backendSnapshot {
	rows, err := dbgen.New(sc.s.DB).ListBackends(ctx)
	if err != nil {
		return map[int64]backendSnapshot{}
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
		// The host's slots (set on the Hosts page) are the limit; an
		// agent's own count (agent.json) can only lower it, so a Mac is
		// never sent more VMs than its owner configured on the machine.
		slots := int(row.Slots)
		dialsIn := row.Kind == "agent" || row.Kind == kindSession
		if dialsIn && agentOnline(row.ID) {
			if hubSlots, _, _, _ := sc.hub.AgentSnapshot(row.ID); hubSlots > 0 && hubSlots < slots {
				slots = hubSlots
			}
		}
		// Routing health: a backend that failed three times in a row is
		// skipped until its cooldown expires (then retried — PRD §5);
		// an agent backend with no agent online is unhealthy too. The
		// stored health_state is dashboard display, not a routing gate.
		unhealthy := (row.ConsecutiveFailures >= healthFlunk && now.Before(cooldowns[row.ID])) ||
			(dialsIn && !agentOnline(row.ID))
		spendOK := true
		if row.SpendCapCents > 0 && row.SpendCents >= row.SpendCapCents {
			spendOK = false
		}
		out[row.ID] = backendSnapshot{
			ID: row.ID, Name: row.Name, Kind: row.Kind, Arch: row.Arch,
			Enabled:   row.Enabled != 0,
			Unhealthy: unhealthy,
			FreeSlots: slots - occupied[row.ID],
			PublicOK:  row.Kind == "exedev",
			SpendOK:   spendOK,
		}
	}
	return out
}

// ---- provisioning (PRD §4 steps 3–4) ----

// provision runs a routed job's VM up. The caller (place) has already
// claimed sc.provisioning[job.ID]; it is released here.
func (sc *scheduler) provision(job dbgen.Job, backendID int64, profile dbgen.Profile, repo dbgen.Repo) {
	defer func() {
		sc.mu.Lock()
		delete(sc.provisioning, job.ID)
		sc.mu.Unlock()
	}()

	ctx := sc.ctx
	q := dbgen.New(sc.s.DB)
	backendRow, err := q.GetBackend(ctx, backendID)
	if err != nil {
		sc.provisionFailed(job.ID, backendID, "host disappeared")
		return
	}

	be := sc.backendFor(backendID)
	if be == nil {
		sc.provisionFailed(job.ID, backendID, "host is not configured")
		return
	}

	// Defense-in-depth before minting any GitHub runner credential: if a repo
	// became private, revoked ssh.gift opt-in, carries a privileged event, or
	// the profile ceiling grew past 10m since routing, refuse immediately
	// without minting a JIT runner token.
	maxMinutes := int(jobCeiling(profile.MaxJobMinutes, sandboxedFork(job, repo)) / time.Minute)
	if backendRow.Kind == "sshgift" {
		if reason := sshgiftBlockReason(jobForRoute{
			RepoFullName:         job.FullName,
			Visibility:           repo.Visibility,
			Profile:              profile.Name,
			ProfileArch:          profile.Arch,
			ProfileMaxMinutes:    maxMinutes,
			Event:                job.Event,
			RepoAllowedOnSSHGift: repo.AllowSshgift != 0,
		}, backendRow.Name); reason != "" {
			sc.provisionFailed(job.ID, backendID, "blocked: "+reason)
			return
		}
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
	// Known before the VM exists, so the orphan sweep never mistakes a
	// VM that is still booting for one the database does not know.
	_ = q.SetInstanceExternalID(ctx, dbgen.SetInstanceExternalIDParams{ExternalID: name, ID: instanceID})

	// 2. Mint the one-job runner credential (repo-scoped, PRD §4 step 3).
	label, _ := runnerLabel(job)
	runnerID, jit, err := sc.s.mintJITRunner(ctx, repo.InstallationID, repo.Owner, repo.Name, name, label)
	if err != nil {
		_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
		sc.provisionFailed(job.ID, backendID, "mint JIT runner: "+err.Error())
		return
	}

	// 3. Create the VM and start the runner in it (PRD §4 step 4).
	cacheMode := job.CacheMode
	if backendRow.Kind == "sshgift" {
		cacheMode = "none"
	}
	spec := backend.Spec{
		InstanceID: instanceID, Name: name, Profile: profile.Name, Arch: profile.Arch,
		CPU: int(profile.Cpu), MemoryMB: int(profile.MemoryMb), DiskGB: int(profile.DiskGb),
		Image: profile.Image, JITConfig: jit, CacheMode: cacheMode,
		RepoFullName: job.FullName,
		MaxMinutes:   maxMinutes,
	}
	inst, err := be.Create(ctx, spec)
	if err != nil {
		_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
		sc.dropRunnerRecord(repo, runnerID)
		sc.provisionFailed(job.ID, backendID, "create VM: "+err.Error())
		return
	}

	// 4. Record: runner_online, waiting for GitHub's in_progress — unless
	// the job or instance moved on while the VM booted (job completed or
	// cancelled, instance reaped): then this VM has no job, destroy it.
	now := time.Now()
	instOK, _ := q.SetInstanceRunning(ctx, dbgen.SetInstanceRunningParams{ExternalID: inst.ExternalID, ID: instanceID})
	jobOK := false
	if instOK > 0 {
		var err error
		jobOK, err = jobLedger{db: sc.s.DB}.move(ctx, job.ID, jobMove{
			From: "provisioning", To: "runner_online", Event: backendRow.Name + " · " + inst.ExternalID,
			Set: func(q *dbgen.Queries) error {
				// The runner may already have taken another job
				// (adoptRunner) while the VM booted.
				if cur, err := q.GetInstance(ctx, instanceID); err != nil {
					return err
				} else if cur.JobID == nil || *cur.JobID != job.ID {
					return errRunnerAdopted
				}
				return q.SetJobProvisioned(ctx, dbgen.SetJobProvisionedParams{
					InstanceID: &instanceID, RunnerName: name, RunnerID: &runnerID,
					ProvisionedAt: &now, ID: job.ID,
				})
			},
		})
		if err != nil && !errors.Is(err, errRunnerAdopted) {
			slog.Error("scheduler: job transition", "job", job.ID, "error", err)
		}
	}
	if !jobOK && instOK > 0 && sc.adoptedWhileBooting(job, instanceID, runnerID) {
		// This VM's runner is busy with another job: keep it, watch it.
		sc.clearBackendFailure(backendID)
		sc.wakeNow()
		go sc.awaitExit(instanceID, inst.ExternalID, backendID)
		return
	}
	if !jobOK && instOK > 0 {
		// The job moved on (cancelled, completed) while the VM booted. Its
		// runner is online and may already run another queued job whose
		// in_progress has not arrived: destroying the VM now loses that
		// job's runner mid-step ("lost communication"). Leave the VM
		// unowned: adoptRunner gives it to the job its runner takes, and
		// the reaper removes it if the runner stays idle (runnerIdle).
		if n, err := q.ReleaseInstance(ctx, dbgen.ReleaseInstanceParams{ID: instanceID, JobID: &job.ID}); err == nil && n > 0 {
			_ = q.InsertJobEvent(context.Background(), dbgen.InsertJobEventParams{JobID: job.ID, State: "released", Note: "VM came up after the job moved on; kept for the next job its runner takes"})
		}
		sc.clearBackendFailure(backendID)
		sc.wakeNow()
		go sc.awaitExit(instanceID, inst.ExternalID, backendID)
		return
	}
	if !jobOK {
		dctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		_ = be.Destroy(dctx, inst.ExternalID)
		cancel()
		_ = q.MarkInstanceDestroyed(context.Background(), dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
		sc.dropRunnerRecord(repo, runnerID)
		_ = q.InsertJobEvent(context.Background(), dbgen.InsertJobEventParams{JobID: job.ID, State: "reaped", Note: "VM came up after the job moved on; destroyed"})
		return
	}
	sc.clearBackendFailure(backendID)
	sc.wakeNow()

	// 5. Watch for the runner exiting (crash safety net; teardown is
	// normally webhook-driven).
	go sc.awaitExit(instanceID, inst.ExternalID, backendID)
}

var errRunnerAdopted = errors.New("the runner took another job")

// adoptedWhileBooting: did another job adopt this VM's runner before
// provision could record it? Then the adopter gets the runner record and
// the job the VM was meant for goes back to the queue (unless adoptRunner
// already handed it a spare VM).
func (sc *scheduler) adoptedWhileBooting(job dbgen.Job, instanceID, runnerID int64) bool {
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	cur, err := q.GetInstance(ctx, instanceID)
	if err != nil || cur.State == "destroyed" || cur.JobID == nil || *cur.JobID == job.ID {
		return false
	}
	if owner, err := q.GetJob(ctx, *cur.JobID); err == nil &&
		owner.InstanceID != nil && *owner.InstanceID == instanceID && owner.RunnerID == nil {
		_ = q.SetJobInstance(ctx, dbgen.SetJobInstanceParams{
			InstanceID: owner.InstanceID, BackendID: owner.BackendID, RunnerName: owner.RunnerName,
			RunnerID: &runnerID, ProvisionedAt: owner.ProvisionedAt, ID: owner.ID,
		})
	}
	sc.move(ctx, job.ID, jobMove{
		From: "provisioning", To: "queued",
		Note: fmt.Sprintf("its runner tci-%d took another job while booting; requeued for a new VM", instanceID),
	})
	return true
}

// dropRunnerRecord deletes a JIT runner registration whose VM never ran
// (best effort; GitHub also expires unused JIT runners).
func (sc *scheduler) dropRunnerRecord(repo dbgen.Repo, runnerID int64) {
	if runnerID == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := sc.s.deleteRunnerRecord(ctx, repo.InstallationID, repo.Owner, repo.Name, runnerID); err != nil {
		slog.Warn("scheduler: could not delete unused runner record", "runner", runnerID, "error", err)
	}
}

// awaitExit waits for the runner process to end and, if GitHub has not
// reported completion by then, completes the job itself (the VM is
// destroyed either way — PRD §6: no VM outlives its job). The job is the
// one the instance belongs to when the runner exits: adoptRunner may have
// moved it since the watch began.
func (sc *scheduler) awaitExit(instanceID int64, externalID string, backendID int64) {
	be := sc.backendFor(backendID)
	if be == nil {
		return
	}
	for {
		if sc.ctx.Err() != nil {
			return
		}
		st, err := be.Wait(sc.ctx, externalID)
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
		code := int64(st.Code)
		_ = q.SetInstanceExit(ctx, dbgen.SetInstanceExitParams{ExitCode: &code, ID: instanceID})
		why := exitReason(st)
		if inst.JobID == nil {
			_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
			return
		}
		jobID := *inst.JobID
		job, jerr := q.GetJob(ctx, jobID)
		if jerr != nil || job.State == "completed" || job.State == "cleaned" || job.State == "refused" ||
			job.InstanceID == nil || *job.InstanceID != instanceID {
			_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
			return
		}
		if job.State == "runner_online" && job.Attempts < healthFlunk {
			// The runner exited without ever taking this job (GitHub never
			// said in_progress for it): the job is still queued on GitHub,
			// so completing it here would strand it. Give it a new VM.
			_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
			if sc.move(ctx, job.ID, jobMove{
				From: job.State, To: "queued", Note: "runner exited before taking the job" + why + "; requeued",
				Set: func(q *dbgen.Queries) error {
					if err := q.SetJobAttempts(ctx, dbgen.SetJobAttemptsParams{Attempts: job.Attempts + 1, ID: job.ID}); err != nil {
						return err
					}
					return q.ClearJobInstance(ctx, job.ID)
				},
			}) {
				if repo, err := q.GetRepo(ctx, job.RepoID); err == nil && job.RunnerID != nil {
					sc.dropRunnerRecord(repo, *job.RunnerID)
				}
				sc.wakeNow()
			}
			return
		}
		// The runner died before GitHub reported completion.
		now := time.Now()
		if sc.move(ctx, job.ID, jobMove{
			From: job.State, To: "completed", Event: "runner exited before completion was reported" + why,
			Set: func(q *dbgen.Queries) error {
				return q.SetJobConclusion(ctx, dbgen.SetJobConclusionParams{Conclusion: "", FinishedAt: &now, ID: job.ID})
			},
		}) {
			go sc.teardown(jobID, "runner exited"+why)
		} else {
			// The webhook completed it meanwhile and tears down; make sure
			// this instance is not left marked live.
			_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: instanceID})
		}
		return
	}
}

// exitReason renders how a runner ended for a job note: " (exit 1: <the
// runner's last output lines>)", or "" when there is nothing to say.
func exitReason(st backend.ExitStatus) string {
	switch {
	case st.Err != "":
		return fmt.Sprintf(" (exit %d: %s)", st.Code, st.Err)
	case st.Code != 0:
		return fmt.Sprintf(" (exit %d)", st.Code)
	}
	return ""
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
	sc.mu.Lock()
	if sc.retry[jobID] == nil {
		sc.retry[jobID] = &jobRetry{}
	}
	sc.retry[jobID].LastAttempt = time.Now()
	sc.mu.Unlock()
	note := fmt.Sprintf("provision failed on host %d: %s", backendID, msg)
	if row.Name != "" {
		note = "provision failed on " + row.Name + ": " + msg
	}
	sc.move(ctx, job.ID, jobMove{From: job.State, To: "queued", Note: note})
	slog.Warn("scheduler: provision failed", "job", jobID, "backend", backendID, "error", msg)
	sc.wakeNow()
}

func (sc *scheduler) clearBackendFailure(backendID int64) {
	_ = dbgen.New(sc.s.DB).SetBackendHealth(context.Background(), dbgen.SetBackendHealthParams{
		HealthState: "ok", HealthNote: "", ConsecutiveFailures: 0, ID: backendID,
	})
}

// provisioningNow: is a provision goroutine in this process working on
// the job? (exe.dev may take minutes; only an interrupted provision —
// after a restart — is stuck.)
func (sc *scheduler) provisioningNow(jobID *int64) bool {
	if jobID == nil {
		return false
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.provisioning[*jobID]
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
		case inst.State == "provisioning" && now.Sub(inst.CreatedAt) > provisionTO && !sc.provisioningNow(inst.JobID) &&
			!(hasJob && job.State == "running"): // adopted mid-boot: its runner is working
			// crashed mid-provision (server restart): destroy and requeue
			sc.reapInstance(inst, "provisioning did not finish; requeued")
			if hasJob {
				sc.move(ctx, job.ID, jobMove{From: job.State, To: "queued", Note: "requeued after interrupted provisioning", Event: "interrupted provisioning"})
			}
		case hasJob && job.State == "runner_online" && job.ProvisionedAt != nil &&
			now.Sub(*job.ProvisionedAt) > runnerIdle:
			// the VM's runner never took a job (PRD §6: 10 minutes)
			sc.reapInstance(inst, "runner never took a job within 10 minutes")
			cnow := time.Now()
			sc.move(ctx, job.ID, jobMove{
				From: job.State, To: "cleaned", Note: "runner idle: VM destroyed", Event: "runner idle 10 min",
				Set: func(q *dbgen.Queries) error {
					return q.SetJobCleaned(ctx, dbgen.SetJobCleanedParams{CleanedAt: &cnow, ID: job.ID})
				},
			})
		case inst.State == "running" && inst.JobID == nil && now.Sub(inst.CreatedAt) > runnerIdle:
			// a spare VM nobody adopted (adoptRunner): its runner never
			// took a job within the idle limit
			sc.reapInstance(inst, "unowned runner idle")
		default:
			if inst.State != "running" {
				break
			}
			max, sandboxed := defaultJobCeiling, false
			if hasJob {
				if repo, err := q.GetRepo(ctx, job.RepoID); err == nil {
					sandboxed = sandboxedFork(job, repo)
				}
				max = jobCeiling(profiles[job.Profile].MaxJobMinutes, sandboxed)
			}
			if now.Sub(inst.CreatedAt) > max {
				what := "the profile's"
				if sandboxed {
					what = "the fork sandbox's"
				}
				sc.reapInstance(inst, fmt.Sprintf("exceeded %s %s job ceiling", what, max))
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
		requeue := jobMove{From: job.State, To: "queued", Note: "requeued after restart"}
		if job.InstanceID == nil {
			sc.move(ctx, job.ID, requeue)
			continue
		}
		inst, err := q.GetInstance(ctx, *job.InstanceID)
		if err != nil || inst.State == "destroyed" {
			sc.move(ctx, job.ID, requeue)
		} else {
			go sc.awaitExit(inst.ID, inst.ExternalID, inst.BackendID)
		}
	}
}

// requestSync runs syncGithub in the background, at most one at a time:
// webhook handlers must answer GitHub within its 10-second timeout.
func (sc *scheduler) requestSync() {
	if !sc.syncing.CompareAndSwap(false, true) {
		return // one is running; it reads the latest state
	}
	go func() {
		defer sc.syncing.Store(false)
		sc.syncGithub()
	}()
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
			if err := upsertRepo(ctx, q, inst.ID, r); err != nil {
				slog.Error("scheduler: upsert repo", "repo", r.FullName, "error", err)
			}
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
	case "bye":
		sc.retireSession(ev.BackendID, "stopped")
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
		go sc.awaitExit(inst.ID, inst.ExternalID, inst.BackendID)
	}
}
