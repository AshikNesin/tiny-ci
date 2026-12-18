package srv

// GitHub hands a JIT runner any queued job with its labels, not the one
// tiny-ci minted it for. These tests drive that through the real webhook
// path: two jobs queued together (a matrix), the second job's in_progress
// naming the first job's runner.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/backend"
	"github.com/ashiknesin/tiny-ci/backend/fake"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

func (e *testEnv) instance(id *int64) dbgen.Instance {
	e.t.Helper()
	if id == nil {
		e.t.Fatal("job has no instance")
	}
	inst, err := dbgen.New(e.DB).GetInstance(context.Background(), *id)
	if err != nil {
		e.t.Fatal(err)
	}
	return inst
}

// Both jobs have a VM up: the runners swap, and neither job is stranded.
func TestRunnerSwapBetweenMatrixJobs(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/matrix", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{RunSeconds: 120})
	env.seedRoute("", "private", "", []int64{beID}, 0)

	const a, b = 2001, 2002
	env.gh.addRun(a-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: repo.FullName})
	env.gh.addRun(b-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: repo.FullName})
	env.sendJob("queued", a, repo, []string{"tiny-ci"}, nil)
	env.sendJob("queued", b, repo, []string{"tiny-ci"}, nil)
	jobA := env.pollJob(a, "runner_online")
	jobB := env.pollJob(b, "runner_online")
	instA, instB := *jobA.InstanceID, *jobB.InstanceID

	// A's runner takes B.
	env.sendJob("in_progress", b, repo, []string{"tiny-ci"}, map[string]any{
		"runner_name": jobA.RunnerName, "runner_id": *jobA.RunnerID,
	})
	gotB := env.pollJob(b, "running")
	if *gotB.InstanceID != instA || gotB.RunnerName != jobA.RunnerName || *gotB.RunnerID != *jobA.RunnerID {
		t.Fatalf("B should run on A's VM: %+v", gotB)
	}
	gotA := env.pollJob(a, "runner_online")
	if gotA.InstanceID == nil || *gotA.InstanceID != instB || gotA.RunnerName != jobB.RunnerName {
		t.Fatalf("A should wait on B's VM: %+v", gotA)
	}
	if inst := env.instance(&instA); inst.JobID == nil || *inst.JobID != gotB.ID {
		t.Fatalf("A's VM should belong to B now: %+v", inst)
	}

	// B completes: the VM B ran on goes, the one A waits on stays.
	env.sendJob("completed", b, repo, []string{"tiny-ci"}, map[string]any{"conclusion": "success"})
	env.pollJob(b, "cleaned")
	if inst := env.instance(&instA); inst.State != "destroyed" {
		t.Fatalf("B's runner VM not destroyed: %+v", inst)
	}
	if inst := env.instance(&instB); inst.State != "running" {
		t.Fatalf("A's runner VM was destroyed with B: %+v", inst)
	}
	if st := env.pollJob(a, "runner_online", "completed", "cleaned"); st.State != "runner_online" {
		t.Fatalf("A must still wait for its runner, got %s (%q)", st.State, st.Note)
	}

	// B's planned runner now takes A, and A finishes normally.
	env.sendJob("in_progress", a, repo, []string{"tiny-ci"}, map[string]any{
		"runner_name": jobB.RunnerName, "runner_id": *jobB.RunnerID,
	})
	env.pollJob(a, "running")
	env.sendJob("completed", a, repo, []string{"tiny-ci"}, map[string]any{"conclusion": "success"})
	doneA := env.pollJob(a, "cleaned")
	if doneA.Conclusion != "success" {
		t.Fatalf("A conclusion: %q", doneA.Conclusion)
	}
}

// Only A has a VM (one slot) when A's runner takes B: A goes back to the
// queue and gets a fresh VM once B frees the slot.
func TestRunnerTakenRequeuesPlannedJob(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/matrix1", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 1, fake.Options{RunSeconds: 120})
	env.seedRoute("", "private", "", []int64{beID}, 0)

	const a, b = 3001, 3002
	env.gh.addRun(a-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: repo.FullName})
	env.gh.addRun(b-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: repo.FullName})
	env.sendJob("queued", a, repo, []string{"tiny-ci"}, nil)
	jobA := env.pollJob(a, "runner_online")
	env.sendJob("queued", b, repo, []string{"tiny-ci"}, nil)
	env.pollJob(b, "waiting") // the one slot is A's

	env.sendJob("in_progress", b, repo, []string{"tiny-ci"}, map[string]any{
		"runner_name": jobA.RunnerName, "runner_id": *jobA.RunnerID,
	})
	gotB := env.pollJob(b, "running")
	if *gotB.InstanceID != *jobA.InstanceID {
		t.Fatalf("B should run on A's VM: %+v", gotB)
	}
	gotA := env.pollJob(a, "queued", "waiting")
	if gotA.InstanceID != nil || gotA.RunnerID != nil {
		t.Fatalf("requeued A must not keep B's runner: %+v", gotA)
	}

	env.sendJob("completed", b, repo, []string{"tiny-ci"}, map[string]any{"conclusion": "success"})
	env.pollJob(b, "cleaned")
	newA := env.pollJob(a, "runner_online")
	if *newA.InstanceID == *jobA.InstanceID || newA.RunnerName == jobA.RunnerName {
		t.Fatalf("A should have a fresh VM: %+v", newA)
	}
}

// A runner that exits without ever taking its job leaves the job queued on
// GitHub: tiny-ci requeues it instead of marking it completed.
func TestRunnerExitBeforeJobRequeues(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/flaky-runner", "private", "", "main")
	env.seedProfile("default", "either")
	const reason = "An error occurred: Runner version v2.300.0 is deprecated and cannot receive messages."
	beID := env.seedFakeBackend("exe.dev", 4, fake.Options{
		RunSeconds: 1, Exit: backend.ExitStatus{Code: 1, Err: reason},
	})
	env.seedRoute("", "private", "", []int64{beID}, 0)

	const a = 4001
	env.gh.addRun(a-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: repo.FullName})
	env.sendJob("queued", a, repo, []string{"tiny-ci"}, nil)
	env.pollJob(a, "runner_online")

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		job, _ := dbgen.New(env.DB).GetJobByGithubID(context.Background(), a)
		if job.State == "completed" || job.State == "cleaned" {
			if job.Attempts < healthFlunk {
				t.Fatalf("job completed after %d attempts; a runner exit must requeue it", job.Attempts)
			}
			return
		}
		evs, _ := dbgen.New(env.DB).ListJobEvents(context.Background(), job.ID)
		for _, ev := range evs {
			if strings.Contains(ev.Note, "runner exited before taking the job") {
				// The note carries the runner's own reason, not just "exited".
				if !strings.Contains(ev.Note, "(exit 1: "+reason+")") {
					t.Fatalf("requeue note lacks the runner's exit reason: %q", ev.Note)
				}
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("runner exit never requeued the job")
}

// A job cancelled while its VM boots leaves a runner that is online and may
// already run another queued job. The VM must stay for that job, not be
// destroyed under it.
func TestVMBootedAfterCancelServesTheJobItsRunnerTook(t *testing.T) {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/cancelled", "private", "", "main")
	env.seedProfile("default", "either")
	beID := env.seedFakeBackend("exe.dev", 1, fake.Options{RunSeconds: 120, BootDelay: time.Second})
	env.seedRoute("", "private", "", []int64{beID}, 0)

	const a, b = 5001, 5002
	env.gh.addRun(a-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: repo.FullName})
	env.gh.addRun(b-1000, runContext{Event: "push", HeadBranch: "main", TargetFullName: repo.FullName})
	env.sendJob("queued", a, repo, []string{"tiny-ci"}, nil)
	jobA := env.pollJob(a, "provisioning")
	var vm dbgen.Instance
	deadline := time.Now().Add(15 * time.Second)
	for vm.ID == 0 && time.Now().Before(deadline) {
		insts, _ := dbgen.New(env.DB).ListInstances(context.Background())
		for _, inst := range insts {
			if inst.JobID != nil && *inst.JobID == jobA.ID && inst.ExternalID != "" {
				vm = inst
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if vm.ID == 0 {
		t.Fatal("A's VM was never created")
	}
	env.sendJob("queued", b, repo, []string{"tiny-ci"}, nil)
	env.pollJob(b, "waiting") // the one slot is A's
	env.sendJob("completed", a, repo, []string{"tiny-ci"}, map[string]any{"conclusion": "cancelled"})
	env.pollJob(a, "completed", "cleaned")
	time.Sleep(1500 * time.Millisecond) // A's VM finishes booting

	env.sendJob("in_progress", b, repo, []string{"tiny-ci"}, map[string]any{
		"runner_name": vm.ExternalID, "runner_id": 77,
	})
	gotB := env.pollJob(b, "running")
	if gotB.InstanceID == nil || *gotB.InstanceID != vm.ID {
		t.Fatalf("B should run on A's VM: %+v", gotB)
	}
	time.Sleep(500 * time.Millisecond)
	live, err := env.Server.scheduler.backendFor(beID).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range live {
		if l.ExternalID == vm.ExternalID {
			return
		}
	}
	t.Fatalf("the VM B runs on (%s) was destroyed; live VMs: %+v", vm.ExternalID, live)
}
