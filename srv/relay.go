package srv

// Relay jobs (docs/relay.md): a workflow asks tiny-ci where the next job
// should run. tiny-ci answers as a one-job runner, with no VM, and returns
// outputs.runner — a one-time tiny-ci label for a local host, or an
// external provider's runs-on label.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

const relayWait = 45 * time.Second

type relayNeed struct {
	OS, Arch string
	CPUs     int
}

type relayPick struct {
	Kind  string // backend | provider
	ID    int64
	Name  string
	Label string // runs-on value returned to the workflow
	Note  string
}

func relayNeedFromLabels(labels []string) relayNeed {
	n := relayNeed{OS: "linux", Arch: "either", CPUs: 2}
	for _, l := range labels {
		switch strings.ToLower(l) {
		case "linux", "macos", "windows":
			n.OS = strings.ToLower(l)
		case "x64", "amd64", "x86_64":
			n.Arch = "x64"
		case "arm64", "aarch64":
			n.Arch = "arm64"
		}
	}
	return n
}

func isRelayJob(job dbgen.Job) bool {
	return job.Profile == relayProfile || isRelayLabel(parseStringList(job.Labels))
}

func isRoutedJob(job dbgen.Job) bool {
	_, ok := routedRelayID(parseStringList(job.Labels))
	return ok || job.Profile == "routed"
}

func isProviderJob(job dbgen.Job) bool {
	return job.ProviderID != nil
}

// answerRelay mints a JIT runner, claims the relay job over the runner
// protocol, picks a target, and completes the job with outputs.runner.
func (sc *scheduler) answerRelay(job dbgen.Job) {
	ctx, cancel := context.WithTimeout(sc.ctx, 2*time.Minute)
	defer cancel()
	defer func() {
		sc.mu.Lock()
		delete(sc.provisioning, job.ID)
		sc.mu.Unlock()
		sc.wakeNow()
	}()

	q := dbgen.New(sc.s.DB)
	repo, err := q.GetRepo(ctx, job.RepoID)
	if err != nil {
		sc.finishRelay(job, "failed", "repository is no longer installed")
		return
	}

	name := fmt.Sprintf("tci-relay-%d", job.GithubJobID)
	runnerID, jit, err := sc.s.mintJITRunner(ctx, repo.InstallationID, repo.Owner, repo.Name, name, relayLabel)
	if err != nil {
		sc.finishRelay(job, "failed", "could not mint the relay runner: "+err.Error())
		return
	}
	_ = q.SetJobProvisioned(ctx, dbgen.SetJobProvisionedParams{
		RunnerName: name, RunnerID: &runnerID, ProvisionedAt: timePtrNow(), ID: job.ID,
	})

	cfg, err := decodeJITConfig(jit)
	if err != nil {
		sc.dropRunnerRecord(repo, runnerID)
		sc.finishRelay(job, "failed", "relay runner config: "+err.Error())
		return
	}
	client := newRunnerClient(cfg)
	defer client.closeSession(context.Background())
	if err := client.openSession(ctx); err != nil {
		sc.dropRunnerRecord(repo, runnerID)
		sc.finishRelay(job, "failed", "relay runner session: "+err.Error())
		return
	}
	req, err := waitForJob(ctx, client, relayWait)
	if err != nil || req == nil {
		sc.dropRunnerRecord(repo, runnerID)
		why := "GitHub did not offer the relay job"
		if err != nil {
			why = err.Error()
		}
		sc.finishRelay(job, "failed", why)
		return
	}
	claimed, err := client.claim(ctx, *req)
	if err != nil {
		sc.dropRunnerRecord(repo, runnerID)
		sc.finishRelay(job, "failed", "could not claim the relay job: "+err.Error())
		return
	}

	need := relayNeedFromLabels(parseStringList(job.Labels))
	pick, reason := sc.pickRelay(ctx, job, repo, need)
	if pick.Label == "" {
		_ = client.complete(ctx, claimed, "failed", nil, reason)
		sc.dropRunnerRecord(repo, runnerID)
		sc.finishRelay(job, "failed", reason)
		return
	}
	if err := client.complete(ctx, claimed, "succeeded", map[string]string{"runner": pick.Label}, ""); err != nil {
		sc.dropRunnerRecord(repo, runnerID)
		sc.finishRelay(job, "failed", "could not complete the relay job: "+err.Error())
		return
	}
	_ = q.UpsertRelay(ctx, dbgen.UpsertRelayParams{
		GithubJobID: job.GithubJobID, RunID: job.RunID, RepoID: job.RepoID,
		Os: need.OS, Arch: need.Arch, Cpus: int64(need.CPUs),
		TargetKind: pick.Kind, TargetID: pick.ID, RunnerLabel: pick.Label,
	})
	_ = q.SetJobRunnerLabel(ctx, dbgen.SetJobRunnerLabelParams{RunnerLabel: pick.Label, ID: job.ID})
	if pick.Kind == "provider" {
		pid := pick.ID
		_ = q.SetJobProvider(ctx, dbgen.SetJobProviderParams{ProviderID: &pid, RunnerLabel: pick.Label, ID: job.ID})
	} else {
		bid := pick.ID
		_ = q.SetJobRoute(ctx, dbgen.SetJobRouteParams{BackendID: &bid, ID: job.ID})
	}
	sc.dropRunnerRecord(repo, runnerID)
	sc.finishRelay(job, "success", pick.Note)
}

func (sc *scheduler) finishRelay(job dbgen.Job, conclusion, note string) {
	ctx := context.Background()
	now := time.Now()
	from := job.State
	if cur, err := dbgen.New(sc.s.DB).GetJob(ctx, job.ID); err == nil {
		from = cur.State
	}
	if from == "queued" || from == "waiting" || from == "provisioning" || from == "runner_online" {
		sc.move(ctx, job.ID, jobMove{
			From: from, To: "running", Note: note, Event: "relay answering",
			Set: func(q *dbgen.Queries) error {
				return q.SetJobRunner(ctx, dbgen.SetJobRunnerParams{RunnerName: job.RunnerName, StartedAt: &now, ID: job.ID})
			},
		})
		from = "running"
	}
	if from == "running" {
		sc.move(ctx, job.ID, jobMove{
			From: "running", To: "completed", Note: note, Event: conclusion,
			Set: func(q *dbgen.Queries) error {
				return q.SetJobConclusion(ctx, dbgen.SetJobConclusionParams{Conclusion: conclusion, FinishedAt: &now, ID: job.ID})
			},
		})
		from = "completed"
	}
	if from == "completed" {
		sc.move(ctx, job.ID, jobMove{
			From: "completed", To: "cleaned", Note: note,
			Set: func(q *dbgen.Queries) error {
				return q.SetJobCleaned(ctx, dbgen.SetJobCleanedParams{CleanedAt: &now, ID: job.ID})
			},
		})
	}
}

// pickRelay chooses a local host or an external provider for a relay job.
func (sc *scheduler) pickRelay(ctx context.Context, job dbgen.Job, repo dbgen.Repo, need relayNeed) (relayPick, string) {
	q := dbgen.New(sc.s.DB)
	pass, err := sc.loadPlacementPass(ctx, q)
	if err != nil {
		return relayPick{}, "could not read routing state"
	}
	sandboxed := sandboxedFork(job, repo)
	defaultMaxMin := int64(0)
	if pr, ok := pass.profiles["default"]; ok {
		defaultMaxMin = pr.MaxJobMinutes
	}
	jobRoute := jobForRoute{
		RepoFullName: job.FullName, Visibility: repo.Visibility,
		Profile: "default", ProfileArch: archForNeed(need),
		ProfileMaxMinutes:    int(jobCeiling(defaultMaxMin, sandboxed) / time.Minute),
		Event:                job.Event,
		RepoAllowedOnHost:    repo.AllowHost != 0,
		RepoAllowedOnSSHGift: repo.AllowSshgift != 0,
		SandboxedFork:        sandboxed,
		ForkLocked:           forkLocked(repo),
	}
	rule := matchRule(jobRoute, pass.routes)
	strategy := "round_robin"
	var ruleBackends []routeBackend
	var ruleProviders []int64
	if rule != nil {
		if rule.Strategy != "" {
			strategy = rule.Strategy
		}
		ruleBackends = rule.Backends
		ruleProviders = rule.Providers
	}

	type cand struct {
		pick relayPick
		ok   bool
		why  string
	}
	var cands []cand

	addBackend := func(id int64) {
		b, ok := pass.backends[id]
		if !ok {
			return
		}
		why := ""
		switch {
		case !eligible(jobRoute, b):
			why = b.Name + " cannot take this job"
		case b.FreeSlots <= 0:
			why = b.Name + " is full"
		case need.OS != "linux" && b.Kind != "session":
			// Local hosts run Linux VMs only.
			why = b.Name + " runs Linux only"
		case !archOK(archForNeed(need), b.Arch):
			why = fmt.Sprintf("%s cannot run %s jobs", b.Name, need.Arch)
		}
		cands = append(cands, cand{
			pick: relayPick{Kind: "backend", ID: b.ID, Name: b.Name, Label: routedLabel(job.GithubJobID), Note: "relay → " + b.Name},
			ok:   why == "",
			why:  why,
		})
	}

	if len(ruleBackends) > 0 {
		for _, rb := range ruleBackends {
			addBackend(rb.BackendID)
		}
	} else {
		for id := range pass.backends {
			addBackend(id)
		}
	}

	providers, _ := q.ListProviders(ctx)
	allowed := map[int64]bool{}
	for _, id := range ruleProviders {
		allowed[id] = true
	}
	now := time.Now()
	for _, p := range providers {
		if len(allowed) > 0 && !allowed[p.ID] {
			continue
		}
		label := providerLabel(p, need.OS, need.Arch, need.CPUs)
		why := ""
		minutes, starts, dayStarts := sc.s.providerUsage(ctx, p, now)
		live, _ := q.CountLiveProviderJobs(ctx, &p.ID)
		open, _ := q.CountOpenRelaysForProvider(ctx, p.ID)
		switch {
		case p.Enabled == 0:
			why = p.Name + " is disabled"
		case label == "":
			why = p.Name + " has no runner for " + need.OS + "/" + need.Arch
		case providerCapped(p, minutes, starts, dayStarts) != "":
			why = providerCapped(p, minutes, starts, dayStarts)
		case p.ConcurrencyLimit > 0 && live+open >= p.ConcurrencyLimit:
			why = p.Name + " is at its concurrency limit"
		}
		cands = append(cands, cand{
			pick: relayPick{Kind: "provider", ID: p.ID, Name: p.Name, Label: label, Note: "relay → " + p.Name},
			ok:   why == "",
			why:  why,
		})
	}

	var eligible []relayPick
	var reasons []string
	for _, c := range cands {
		if c.ok {
			eligible = append(eligible, c.pick)
		} else if c.why != "" && (c.pick.Kind == "backend" || !strings.Contains(c.why, "disabled")) {
			reasons = append(reasons, c.why)
		}
	}
	if len(eligible) == 0 {
		if len(reasons) == 0 {
			return relayPick{}, "no runner can take this job"
		}
		return relayPick{}, strings.Join(reasons, "; ")
	}

	if strategy == "round_robin" {
		cur := sc.rrCursor(ctx, "relay")
		pick := eligible[cur%len(eligible)]
		sc.setRRCursor(ctx, "relay", (cur+1)%len(eligible))
		return pick, ""
	}
	return eligible[0], ""
}

func archForNeed(n relayNeed) string {
	switch n.Arch {
	case "arm64":
		return "arm64"
	case "x64":
		return "amd64"
	default:
		return "either"
	}
}

func (sc *scheduler) rrCursor(ctx context.Context, key string) int {
	v, err := dbgen.New(sc.s.DB).GetRouterState(ctx, "rr:"+key)
	if err != nil {
		return 0
	}
	n := 0
	fmt.Sscanf(v, "%d", &n)
	return n
}

func (sc *scheduler) setRRCursor(ctx context.Context, key string, n int) {
	_ = dbgen.New(sc.s.DB).SetRouterState(ctx, dbgen.SetRouterStateParams{Key: "rr:" + key, Value: fmt.Sprintf("%d", n)})
}

func parseProviderIDs(raw string) []int64 {
	var out []int64
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

// routeDirectJob places a one-time-label job on the host the relay chose.
func (sc *scheduler) routeDirectJob(ctx context.Context, job dbgen.Job) (int64, string, bool) {
	id, ok := routedRelayID(parseStringList(job.Labels))
	if !ok {
		return 0, "", false
	}
	rel, err := dbgen.New(sc.s.DB).GetRelay(ctx, id)
	if err != nil {
		return 0, "relay decision not found", true
	}
	if rel.TargetKind != "backend" {
		return 0, "relay did not pick a local host", true
	}
	_ = dbgen.New(sc.s.DB).SetRelayDownstream(ctx, dbgen.SetRelayDownstreamParams{
		DownstreamJobID: &job.GithubJobID, GithubJobID: id,
	})
	return rel.TargetID, "", true
}

func (sc *scheduler) noteProviderJob(ctx context.Context, job dbgen.Job, labels []string) bool {
	providers, err := dbgen.New(sc.s.DB).ListProviders(ctx)
	if err != nil {
		return false
	}
	p := providerByLabel(providers, labels)
	if p == nil {
		return false
	}
	_ = dbgen.New(sc.s.DB).SetJobProvider(ctx, dbgen.SetJobProviderParams{
		ProviderID: &p.ID, RunnerLabel: labels[0], ID: job.ID,
	})
	if rel, err := dbgen.New(sc.s.DB).GetRelayByRun(ctx, job.RunID); err == nil && rel.TargetKind == "provider" && rel.TargetID == p.ID {
		_ = dbgen.New(sc.s.DB).SetRelayDownstream(ctx, dbgen.SetRelayDownstreamParams{
			DownstreamJobID: &job.GithubJobID, GithubJobID: rel.GithubJobID,
		})
	}
	return true
}

func (sc *scheduler) trackProviderStart(job dbgen.Job) {
	if job.ProviderID == nil {
		return
	}
	sc.s.addProviderUsage(context.Background(), *job.ProviderID, 0, 1)
}

func (sc *scheduler) trackProviderFinish(job dbgen.Job) {
	if job.ProviderID == nil {
		return
	}
	start := time.Now()
	if job.StartedAt != nil {
		start = *job.StartedAt
	} else if job.QueuedAt != nil {
		start = *job.QueuedAt
	}
	end := time.Now()
	if job.FinishedAt != nil {
		end = *job.FinishedAt
	}
	sc.s.addProviderUsage(context.Background(), *job.ProviderID, billedMinutes(start, end), 0)
}
