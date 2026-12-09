package srv

// A fork PR's author writes its runs-on, and GitHub gives a job to any
// runner with the labels it asks for: no label keeps a fork job off a Mac
// runner started for a trusted job in the same repo. tiny-ci therefore
// keeps a repo off hosts once it has seen a fork PR job there (unless the
// fork policy is "allow"), and destroys a host VM whose runner takes one.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/backend/fake"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// forkLockEnv: a private repo with the given fork policy, routed to a
// connected Mac first and exe.dev second.
func forkLockEnv(t *testing.T, policy string) (env *testEnv, repo dbgen.Repo, macID, exeID int64) {
	t.Helper()
	env = newTestEnv(t)
	repo = env.seedRepo("acme/forked", "private", policy, "main")
	env.seedProfile("default", "either")
	macID = env.seedAgentBackend("Mac mini", 3)
	env.connectAgent(macID, "test-mac", 3)
	exeID = env.seedFakeBackend("exe.dev", 4, fake.Options{RunSeconds: 120})
	env.seedRoute("", "private", "", []int64{macID, exeID}, 0)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, _, online := env.hub.AgentSnapshot(macID); online {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("agent never connected")
	return
}

func (e *testEnv) pushRun(jobID int64, repo dbgen.Repo) {
	e.gh.addRun(jobID-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: repo.FullName})
}

func (e *testEnv) forkRun(jobID int64, repo dbgen.Repo) {
	e.gh.addRun(jobID-1000, runContext{Event: "pull_request", HeadBranch: "patch-1", HeadRepo: "stranger/forked", TargetFullName: repo.FullName})
}

func (e *testEnv) repoNow(id int64) dbgen.Repo {
	e.t.Helper()
	r, err := dbgen.New(e.DB).GetRepo(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

// pollEvent waits for a timeline note on any of the jobs.
func (e *testEnv) pollEvent(substr string, githubJobIDs ...int64) {
	e.t.Helper()
	q := dbgen.New(e.DB)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, gid := range githubJobIDs {
			job, err := q.GetJobByGithubID(context.Background(), gid)
			if err != nil {
				continue
			}
			evs, _ := q.ListJobEvents(context.Background(), job.ID)
			for _, ev := range evs {
				if strings.Contains(ev.Note, substr) {
					return
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("no job event containing %q on jobs %v", substr, githubJobIDs)
}

// After the first fork PR job, the repo's other jobs skip the Mac too.
func TestForkLocksRepoOffHost(t *testing.T) {
	env, repo, _, exeID := forkLockEnv(t, "sandbox")

	const fork, push = 6001, 6002
	env.forkRun(fork, repo)
	env.sendJob("queued", fork, repo, []string{"tiny-ci"}, nil)
	f := env.pollJob(fork, "runner_online")
	if f.BackendID == nil || *f.BackendID != exeID {
		t.Fatalf("sandboxed fork must run on exe.dev: %+v", f)
	}
	if env.repoNow(repo.ID).ForkSeenAt == nil {
		t.Fatal("the repo's first fork PR job was not recorded")
	}

	env.pushRun(push, repo)
	env.sendJob("queued", push, repo, []string{"tiny-ci"}, nil)
	p := env.pollJob(push, "runner_online")
	if p.BackendID == nil || *p.BackendID != exeID {
		t.Fatalf("a push in a repo that runs fork PRs must not use the Mac: %+v", p)
	}
}

// "allow" means forks are trusted like any other job: no lock.
func TestForkPolicyAllowKeepsHost(t *testing.T) {
	env, repo, macID, _ := forkLockEnv(t, "allow")
	const fork, push = 6101, 6102
	env.forkRun(fork, repo)
	env.sendJob("queued", fork, repo, []string{"tiny-ci"}, nil)
	env.pollJob(fork, "runner_online")
	env.pushRun(push, repo)
	env.sendJob("queued", push, repo, []string{"tiny-ci"}, nil)
	p := env.pollJob(push, "runner_online")
	if p.BackendID == nil || *p.BackendID != macID {
		t.Fatalf("with fork policy allow the push should still use the Mac: %+v", p)
	}
}

// A Mac runner already waiting when the first fork job appears is either
// withdrawn before it takes a job, or destroyed when it takes the fork
// job; the push it was started for is not stranded either way.
func TestForkJobNeverKeepsHostRunner(t *testing.T) {
	env, repo, macID, exeID := forkLockEnv(t, "refuse")

	const push, fork = 6201, 6202
	env.pushRun(push, repo)
	env.sendJob("queued", push, repo, []string{"tiny-ci"}, nil)
	p := env.pollJob(push, "runner_online")
	if p.BackendID == nil || *p.BackendID != macID {
		t.Fatalf("before any fork the push uses the Mac: %+v", p)
	}
	macInst := *p.InstanceID

	// The fork job is queued and GitHub hands it the Mac runner at once.
	env.forkRun(fork, repo)
	env.sendJob("queued", fork, repo, []string{"tiny-ci"}, nil)
	env.sendJob("in_progress", fork, repo, []string{"tiny-ci"}, map[string]any{"runner_name": p.RunnerName})

	env.pollEvent("fork PR", push, fork) // "…took a host runner" or "repo runs fork PRs: … withdrawn"
	if inst := env.instance(&macInst); inst.State != "destroyed" {
		t.Fatalf("the Mac VM must be destroyed: %+v", inst)
	}
	if env.repoNow(repo.ID).ForkSeenAt == nil {
		t.Fatal("the fork was not recorded")
	}
	again := env.pollJob(push, "runner_online", "running")
	if again.BackendID == nil || *again.BackendID != exeID {
		t.Fatalf("the push must be re-placed on exe.dev: %+v", again)
	}
}

// The safety net: a fork job taken straight from the queue, before tiny-ci
// knows it is a fork, is stopped once its run context shows the fork.
func TestGuardStopsForkOnHostRunner(t *testing.T) {
	env, repo, macID, exeID := forkLockEnv(t, "sandbox")
	q := dbgen.New(env.DB)
	ctx := context.Background()

	const push, fork = 6301, 6302
	env.pushRun(push, repo)
	env.sendJob("queued", push, repo, []string{"tiny-ci"}, nil)
	p := env.pollJob(push, "runner_online")
	if p.BackendID == nil || *p.BackendID != macID {
		t.Fatalf("before any fork the push uses the Mac: %+v", p)
	}

	// The fork job exists but nothing has fetched its run context (no
	// placement pass is woken), and GitHub hands it the Mac runner.
	env.forkRun(fork, repo)
	if _, err := q.InsertJob(ctx, dbgen.InsertJobParams{
		GithubJobID: fork, RepoID: repo.ID, FullName: repo.FullName, RunID: fork - 1000, RunAttempt: 1,
		JobName: "test", Labels: `["tiny-ci"]`, Profile: "default", QueuedAt: timePtrNow(),
	}); err != nil {
		t.Fatal(err)
	}
	env.scheduler.jobInProgress(fork, p.RunnerName, 0)

	env.pollEvent("took a host runner", fork)
	if inst := env.instance(p.InstanceID); inst.State != "destroyed" {
		t.Fatalf("the Mac VM must be destroyed: %+v", inst)
	}
	if env.repoNow(repo.ID).ForkSeenAt == nil {
		t.Fatal("the fork was not recorded")
	}
	// The push lost its runner to the fork job; it ends up on exe.dev, never
	// on a fresh Mac VM (one started before the lock is withdrawn).
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		j, _ := q.GetJobByGithubID(ctx, push)
		if j.State == "runner_online" && j.BackendID != nil && *j.BackendID == exeID {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	j, _ := q.GetJobByGithubID(ctx, push)
	t.Fatalf("the push must be re-placed on exe.dev: state %s note %q", j.State, j.Note)
}
