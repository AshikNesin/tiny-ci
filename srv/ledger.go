package srv

// The job ledger: the one writer of jobs.state. Every transition names the
// state the caller saw; it applies only if that edge is allowed and the job
// is still in that state (a compare-and-set), and its field writes and
// timeline event commit with it. A webhook, the placement pass, the reaper
// and a provisioning goroutine can all race on one job: whichever moves it
// first wins, and the others see moved=false and back off instead of
// pulling a finished job back into provisioning.

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// jobTransitions: target state → the states a job may enter it from.
// A state listed as its own source allows a note-only update.
var jobTransitions = map[string][]string{
	// requeue after a failed or interrupted provision, or when another
	// job took the runner minted for this one (scheduler.adoptRunner)
	"queued":        {"queued", "waiting", "provisioning", "runner_online"},
	"waiting":       {"queued", "waiting"},
	"refused":       {"queued", "waiting"},
	"provisioning":  {"queued", "waiting"}, // routed to a backend
	"runner_online": {"provisioning", "runner_online"},
	"running":       {"queued", "waiting", "provisioning", "runner_online"},
	"completed":     {"queued", "waiting", "provisioning", "runner_online", "running"},
	"cleaned":       {"runner_online", "completed"},
}

// canMove reports whether a job in state from may move to state to.
func canMove(from, to string) bool {
	return slices.Contains(jobTransitions[to], from)
}

// jobMove is one transition.
type jobMove struct {
	From  string // the state the caller saw
	To    string
	Note  string                       // jobs.note
	Event string                       // timeline note; "" uses Note
	Set   func(q *dbgen.Queries) error // field writes that belong to this transition
}

type jobLedger struct{ db *sql.DB }

// move applies m to the job. moved is false (and nothing is written) when
// the edge is not allowed or the job is no longer in m.From.
func (l jobLedger) move(ctx context.Context, jobID int64, m jobMove) (moved bool, err error) {
	return l.moveAll(ctx, jobStep{JobID: jobID, Move: m})
}

// jobStep is one job's transition inside a moveAll.
type jobStep struct {
	JobID int64
	Move  jobMove
}

// moveAll applies several transitions in one transaction, all or nothing:
// if any edge is not allowed or any job moved on, nothing is written.
// Runner adoption uses it to move a VM between two jobs atomically.
func (l jobLedger) moveAll(ctx context.Context, steps ...jobStep) (moved bool, err error) {
	for _, st := range steps {
		if !canMove(st.Move.From, st.Move.To) {
			return false, nil
		}
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	q := dbgen.New(tx)
	for _, st := range steps {
		jobID, m := st.JobID, st.Move
		// The guarded write comes first, so the transaction takes SQLite's
		// write lock before it reads anything.
		n, err := q.TransitionJob(ctx, dbgen.TransitionJobParams{ToState: m.To, Note: m.Note, ID: jobID, FromState: m.From})
		if err != nil {
			return false, fmt.Errorf("job %d %s→%s: %w", jobID, m.From, m.To, err)
		}
		if n == 0 {
			return false, nil
		}
		if m.Set != nil {
			if err := m.Set(q); err != nil {
				return false, fmt.Errorf("job %d %s→%s: %w", jobID, m.From, m.To, err)
			}
		}
		if m.From != m.To {
			ev := m.Event
			if ev == "" {
				ev = m.Note
			}
			if err := q.InsertJobEvent(ctx, dbgen.InsertJobEventParams{JobID: jobID, State: m.To, Note: ev}); err != nil {
				return false, err
			}
		}
	}
	return true, tx.Commit()
}
