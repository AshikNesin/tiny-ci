package srv

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/backend/fake"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

func (e *testEnv) enableProvider(slug string) dbgen.Provider {
	e.t.Helper()
	p, err := dbgen.New(e.DB).GetProviderBySlug(context.Background(), slug)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := dbgen.New(e.DB).SetProviderEnabled(context.Background(), dbgen.SetProviderEnabledParams{Enabled: 1, ID: p.ID}); err != nil {
		e.t.Fatal(err)
	}
	p.Enabled = 1
	return p
}

func (e *testEnv) setProviderCap(slug string, minutes int64) {
	e.t.Helper()
	p, err := dbgen.New(e.DB).GetProviderBySlug(context.Background(), slug)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := dbgen.New(e.DB).UpdateProvider(context.Background(), dbgen.UpdateProviderParams{
		Name: p.Name, Enabled: p.Enabled, LabelsJson: p.LabelsJson,
		MonthlyMinuteCap: minutes, MonthlyStartCap: p.MonthlyStartCap,
		DailyStartCap: p.DailyStartCap, ConcurrencyLimit: p.ConcurrencyLimit,
		Priority: p.Priority, Weight: p.Weight, ID: p.ID,
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) setRouteStrategy(strategy string) {
	e.t.Helper()
	routes, err := dbgen.New(e.DB).ListRoutes(context.Background())
	if err != nil || len(routes) == 0 {
		e.t.Fatal("no route")
	}
	rt := routes[0]
	if err := dbgen.New(e.DB).UpdateRoute(context.Background(), dbgen.UpdateRouteParams{
		MatchRepo: rt.MatchRepo, MatchVisibility: rt.MatchVisibility, MatchProfile: rt.MatchProfile,
		BackendsJson: rt.BackendsJson, OverflowWaitSeconds: rt.OverflowWaitSeconds,
		Strategy: strategy, ProvidersJson: rt.ProvidersJson, ID: rt.ID,
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) pollRelay(jobID int64) dbgen.Job {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		job, err := dbgen.New(e.DB).GetJobByGithubID(context.Background(), jobID)
		if err == nil && (job.State == "cleaned" || job.State == "completed") && job.RunnerLabel != "" {
			return job
		}
		if err == nil && job.State == "cleaned" && job.Conclusion == "failure" {
			return job
		}
		time.Sleep(100 * time.Millisecond)
	}
	job, err := dbgen.New(e.DB).GetJobByGithubID(context.Background(), jobID)
	if err != nil {
		e.t.Fatalf("relay job %d never appeared", jobID)
	}
	e.t.Fatalf("relay job %d stuck in %s note=%q label=%q", jobID, job.State, job.Note, job.RunnerLabel)
	return job
}

func TestRelayAnswersWithoutVM(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/widget", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{RunSeconds: 30})
	env.seedRoute("", "private", "", []int64{beID}, 0)

	const jobID = 4101
	env.gh.addRun(jobID-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", jobID, repo, []string{"tiny-ci-relay", "linux", "x64"}, nil)

	job := env.pollRelay(jobID)
	if job.Conclusion != "success" {
		t.Fatalf("relay failed: %s %s", job.Conclusion, job.Note)
	}
	if job.InstanceID != nil {
		t.Fatal("relay job booted a VM")
	}
	if job.RunnerLabel == "" {
		t.Fatal("relay returned no runner label")
	}
	outs := env.gh.runners.lastOutputs()
	if outs["runner"] != job.RunnerLabel {
		t.Fatalf("protocol output %q != stored label %q", outs["runner"], job.RunnerLabel)
	}
	rel, err := dbgen.New(env.DB).GetRelay(context.Background(), jobID)
	if err != nil {
		t.Fatal(err)
	}
	if rel.RunnerLabel != job.RunnerLabel {
		t.Fatalf("relay row label %q", rel.RunnerLabel)
	}
}

func TestRelayRoundRobinProviders(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/widget", "private", "", "main")
	env.seedProfile("default", "either")
	// No local host with free slots: disable the only backend by giving it 0
	// ... backends need slots >= 1. Use a full backend instead.
	beID := env.seedFakeBackend("exe.dev", 1, fake.Options{RunSeconds: 60})
	env.seedRoute("", "private", "", []int64{beID}, 0)
	env.setRouteStrategy("round_robin")
	a := env.enableProvider("groundbox")
	b := env.enableProvider("runloft")
	_ = a
	_ = b

	// Fill the local host so the relay prefers providers... actually
	// round-robin includes the host if it has a free slot. Occupy it.
	env.gh.addRun(4001, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", 5001, repo, []string{"tiny-ci"}, nil)
	env.pollJob(5001, "runner_online")

	seen := map[string]int{}
	for i := 0; i < 4; i++ {
		id := int64(5100 + i)
		env.gh.addRun(id-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
		env.sendJob("queued", id, repo, []string{"tiny-ci-relay", "linux", "x64"}, nil)
		job := env.pollRelay(id)
		if job.Conclusion != "success" {
			t.Fatalf("relay %d failed: %s", id, job.Note)
		}
		seen[job.RunnerLabel]++
	}
	if seen["groundbox-2vcpu"] == 0 || seen["runloft-ubuntu-24.04"] == 0 {
		t.Fatalf("round-robin did not use both providers: %v", seen)
	}
}

func TestRelayQuotaSpillover(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/widget", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 1, fake.Options{RunSeconds: 60})
	env.seedRoute("", "private", "", []int64{beID}, 0)
	env.setRouteStrategy("ordered")
	env.enableProvider("groundbox")
	env.enableProvider("runloft")
	env.setProviderCap("groundbox", 10)

	env.gh.addRun(5001, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", 6001, repo, []string{"tiny-ci"}, nil)
	env.pollJob(6001, "runner_online")

	p, _ := dbgen.New(env.DB).GetProviderBySlug(context.Background(), "groundbox")
	_ = dbgen.New(env.DB).AddProviderUsage(context.Background(), dbgen.AddProviderUsageParams{
		UsageMonth: utcMonth(time.Now()), UsageMinutes: 10, UsageStarts: 1,
		UsageDay: utcDay(time.Now()), UsageDayStarts: 1, ID: p.ID,
	})

	const jobID = 6101
	env.gh.addRun(jobID-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", jobID, repo, []string{"tiny-ci-relay", "linux", "x64"}, nil)
	job := env.pollRelay(jobID)
	if job.RunnerLabel != "runloft-ubuntu-24.04" {
		t.Fatalf("expected spillover to runloft, got %q (%s)", job.RunnerLabel, job.Note)
	}
}

func TestRelayFallsBackWhenProviderDisabledOrWrongArch(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/widget", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{RunSeconds: 30})
	env.seedRoute("", "private", "", []int64{beID}, 0)
	env.setRouteStrategy("ordered")
	env.enableProvider("runloft") // Linux x64 only
	// groundbox stays disabled

	const armJob = 7101
	env.gh.addRun(armJob-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", armJob, repo, []string{"tiny-ci-relay", "linux", "arm64"}, nil)
	job := env.pollRelay(armJob)
	if job.Conclusion != "success" {
		t.Fatalf("arm64 relay failed: %s", job.Note)
	}
	if job.RunnerLabel != routedLabel(armJob) {
		t.Fatalf("arm64 should fall back to the local host, got %q", job.RunnerLabel)
	}

	// Disabled groundbox is skipped; runloft can take x64, but ordered
	// tries the local host first.
	const x64Job = 7102
	env.gh.addRun(x64Job-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", x64Job, repo, []string{"tiny-ci-relay", "linux", "x64"}, nil)
	x64 := env.pollRelay(x64Job)
	if x64.RunnerLabel != routedLabel(x64Job) {
		t.Fatalf("ordered relay should pick the free local host first, got %q", x64.RunnerLabel)
	}
}

func TestDirectTinyCIStillProvisions(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/widget", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{RunSeconds: 30})
	env.seedRoute("", "private", "", []int64{beID}, 0)
	env.enableProvider("groundbox")

	const jobID = 8101
	env.gh.addRun(jobID-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: "acme/widget"})
	env.sendJob("queued", jobID, repo, []string{"tiny-ci"}, nil)
	job := env.pollJob(jobID, "runner_online")
	if job.BackendID == nil || *job.BackendID != beID {
		t.Fatalf("direct tiny-ci job left the local host: %+v", job)
	}
}

func TestProviderLabelFit(t *testing.T) {
	p := dbgen.Provider{LabelsJson: `{"linux/x64/2":"runloft-ubuntu-24.04"}`}
	if got := providerLabel(p, "linux", "x64", 2); got != "runloft-ubuntu-24.04" {
		t.Fatalf("got %q", got)
	}
	if got := providerLabel(p, "linux", "arm64", 2); got != "" {
		t.Fatalf("arm64 should not fit, got %q", got)
	}
	if got := providerLabel(p, "macos", "arm64", 2); got != "" {
		t.Fatalf("macos should not fit, got %q", got)
	}
}

func TestDecodeJITRoundTrip(t *testing.T) {
	env := newTestEnv(t)
	id, encoded, err := env.gh.runners.mint("tci-relay-1", []string{"tiny-ci-relay"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := decodeJITConfig(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AgentName != "tci-relay-1" || cfg.AgentID == "" {
		t.Fatalf("decoded %+v from runner %d", cfg, id)
	}
	raw, _ := json.Marshal(cfg.AgentName)
	if len(raw) == 0 {
		t.Fatal("empty")
	}
}
