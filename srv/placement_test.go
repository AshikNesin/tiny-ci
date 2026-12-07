package srv

import (
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

func testPass(free int) *placementPass {
	return &placementPass{
		routes: []routeRule{{ID: 1, Backends: []routeBackend{{BackendID: 10}}}},
		backends: map[int64]backendSnapshot{
			10: snap(10, "exe.dev", "exedev", "either", free, true, true, true, true),
		},
		ruleUsage: map[int64]map[int64]int{},
		repoSlots: map[int64]int{},
		profiles:  map[string]dbgen.Profile{"default": {Name: "default", Arch: "either"}},
		repos:     map[int64]dbgen.Repo{1: {ID: 1, FullName: "acme/x", Visibility: "private", ForkPolicy: "refuse"}},
		now:       baseNow,
	}
}

func readyJob(id int64) dbgen.Job {
	return dbgen.Job{ID: id, RepoID: 1, FullName: "acme/x", Profile: "default", Event: "push", State: "queued"}
}

// Two jobs in one pass must not both take the last free slot.
func TestPlacementReservesCapacity(t *testing.T) {
	p := testPass(1)
	a := p.decide(readyJob(1), jobRetry{})
	if a.Kind != actRoute {
		t.Fatalf("first job: %+v", a)
	}
	p.reserve(readyJob(1), a.BackendID, a.RuleID)
	if b := p.decide(readyJob(2), jobRetry{}); b.Kind == actRoute {
		t.Fatal("the second job oversubscribed the backend")
	}
}

// A waiting job does not count against its own repo's limit.
func TestPlacementRepoConcurrency(t *testing.T) {
	p := testPass(4)
	r := p.repos[1]
	r.ConcurrencyLimit = 1
	p.repos[1] = r
	if a := p.decide(readyJob(1), jobRetry{}); a.Kind != actRoute {
		t.Fatalf("limit 1 with nothing running must place: %+v", a)
	}
	p.repoSlots[1] = 1
	if a := p.decide(readyJob(2), jobRetry{}); a.Kind == actRoute || !strings.Contains(a.Note, "concurrency limit") {
		t.Fatalf("limit reached: %+v", a)
	}
}

func TestPlacementRunContext(t *testing.T) {
	p := testPass(4)
	job := readyJob(1)
	job.Event = ""
	if a := p.decide(job, jobRetry{}); a.Kind != actFetchRunCtx {
		t.Fatalf("first look must fetch: %+v", a)
	}
	if a := p.decide(job, jobRetry{RunCtxFetching: true}); a.Kind != actNote {
		t.Fatalf("no second fetch while one is in flight: %+v", a)
	}
	if a := p.decide(job, jobRetry{RunCtxTries: 2, RunCtxLastTry: baseNow.Add(-time.Second)}); a.Kind != actNote {
		t.Fatalf("retry before the backoff: %+v", a)
	}
	if a := p.decide(job, jobRetry{RunCtxTries: 2, RunCtxLastTry: baseNow.Add(-5 * time.Second)}); a.Kind != actFetchRunCtx {
		t.Fatalf("retry after the backoff: %+v", a)
	}
}

func TestPlacementPolicy(t *testing.T) {
	fork := readyJob(1)
	fork.ForkFullName = "stranger/x"
	if a := testPass(4).decide(fork, jobRetry{}); a.State != "refused" {
		t.Fatalf("private repo refuses forks: %+v", a)
	}
	p := testPass(4)
	r := p.repos[1]
	r.AllowedProfiles = `["small"]`
	p.repos[1] = r
	if a := p.decide(readyJob(1), jobRetry{}); a.State != "refused" {
		t.Fatalf("profile not allowed: %+v", a)
	}
	gone := readyJob(1)
	gone.RepoID = 99
	if a := testPass(4).decide(gone, jobRetry{}); a.State != "failed" {
		t.Fatalf("repo gone: %+v", a)
	}
}

// The retry countdown replaces itself instead of piling up.
func TestPlacementBackoffNote(t *testing.T) {
	p := testPass(4)
	job := readyJob(1)
	job.Attempts = 2
	job.Note = "provision failed on exe.dev: boom; retrying in 5s"
	a := p.decide(job, jobRetry{LastAttempt: baseNow.Add(-2 * time.Second)})
	if a.Kind != actNote || a.Note != "provision failed on exe.dev: boom; retrying in 4s" {
		t.Fatalf("note: %q", a.Note)
	}
	if a := p.decide(job, jobRetry{LastAttempt: baseNow.Add(-time.Minute)}); a.Kind != actRoute {
		t.Fatalf("after the backoff the job routes: %+v", a)
	}
}
