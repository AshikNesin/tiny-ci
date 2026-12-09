package srv

import (
	"context"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// The lifecycle's edges, and the ones that must never happen.
func TestJobTransitions(t *testing.T) {
	allowed := [][2]string{
		{"queued", "waiting"}, {"waiting", "waiting"}, {"waiting", "provisioning"},
		{"provisioning", "runner_online"}, {"provisioning", "queued"},
		{"runner_online", "running"}, {"running", "completed"}, {"completed", "cleaned"},
		{"runner_online", "cleaned"}, {"queued", "completed"}, {"queued", "refused"},
		{"runner_online", "queued"}, // its runner took another job (adoptRunner)
	}
	for _, e := range allowed {
		if !canMove(e[0], e[1]) {
			t.Errorf("%s → %s should be allowed", e[0], e[1])
		}
	}
	forbidden := [][2]string{
		{"completed", "provisioning"}, {"completed", "queued"}, {"cleaned", "queued"},
		{"completed", "waiting"}, {"running", "queued"}, {"refused", "provisioning"},
		{"cleaned", "completed"}, {"runner_online", "provisioning"}, {"running", "runner_online"},
	}
	for _, e := range forbidden {
		if canMove(e[0], e[1]) {
			t.Errorf("%s → %s must be refused", e[0], e[1])
		}
	}
}

// A stale view loses: a placement pass that saw "queued" cannot route a job
// a webhook completed in the meantime, and nothing it would write lands.
func TestLedgerCompareAndSet(t *testing.T) {
	env := newTestEnv(t)
	env.scheduler.stop()
	ctx := context.Background()
	repo := env.seedRepo("acme/ledger", "private", "refuse", "main")
	q := dbgen.New(env.DB)
	now := time.Now()
	res, err := q.InsertJob(ctx, dbgen.InsertJobParams{GithubJobID: 4242, RepoID: repo.ID, FullName: repo.FullName, Labels: "[]", Profile: "default", QueuedAt: &now})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	l := jobLedger{db: env.DB}

	if ok, err := l.move(ctx, id, jobMove{From: "queued", To: "completed", Note: "cancelled"}); !ok || err != nil {
		t.Fatalf("complete: %v %v", ok, err)
	}
	bid := int64(1)
	routed := false
	ok, err := l.move(ctx, id, jobMove{From: "queued", To: "provisioning", Set: func(q *dbgen.Queries) error {
		routed = true
		return q.SetJobRoute(ctx, dbgen.SetJobRouteParams{BackendID: &bid, ID: id})
	}})
	if ok || err != nil || routed {
		t.Fatalf("a stale move must not apply: ok=%v err=%v set-ran=%v", ok, err, routed)
	}
	job, _ := q.GetJob(ctx, id)
	if job.State != "completed" || job.BackendID != nil {
		t.Fatalf("job was pulled back: %+v", job)
	}
	evs, _ := q.ListJobEvents(ctx, id)
	if len(evs) != 1 || evs[0].State != "completed" {
		t.Fatalf("one event expected, got %+v", evs)
	}
}
