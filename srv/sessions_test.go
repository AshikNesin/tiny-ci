package srv

// Cloud sessions: matching (pure), then the whole path with a real agent
// over the real /session/ws, a fake exe.dev and a fake GitHub.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/agent"
	"github.com/ashiknesin/tiny-ci/backend"
	"github.com/ashiknesin/tiny-ci/backend/fake"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

func TestSessionPlacement(t *testing.T) {
	now := baseNow
	const sess, exe = 50, 10
	base := dbgen.Job{
		ID: 1, RepoID: 7, FullName: "acme/app", Profile: "default", Labels: `["tiny-ci-pr-42"]`,
		Event: "pull_request", HeadBranch: "feature",
	}
	tests := []struct {
		name string
		job  func(*dbgen.Job)
		pass func(*placementPass)
		want int64 // backend; 0 = waits
	}{
		{name: "its own pull request", want: sess},
		{name: "repo switch off", want: exe, pass: func(p *placementPass) {
			r := p.repos[7]
			r.AllowSessions = 0
			p.repos[7] = r
		}},
		{name: "plain tiny-ci label", want: exe, job: func(j *dbgen.Job) { j.Labels = `["tiny-ci"]` }},
		{name: "another branch", want: exe, job: func(j *dbgen.Job) { j.HeadBranch = "other" }},
		{name: "a push", want: exe, job: func(j *dbgen.Job) { j.Event = "push" }},
		{name: "merge queue", want: exe, job: func(j *dbgen.Job) { j.Event = "merge_group" }},
		{name: "a fork's branch of the same name", want: exe, job: func(j *dbgen.Job) { j.ForkFullName = "eve/app" }},
		{name: "a fork, even where forks are allowed", want: exe,
			job: func(j *dbgen.Job) { j.ForkFullName = "eve/app" },
			pass: func(p *placementPass) {
				r := p.repos[7]
				r.ForkPolicy = "allow"
				p.repos[7] = r
			}},
		{name: "the default branch", want: exe,
			job:  func(j *dbgen.Job) { j.HeadBranch = "main" },
			pass: func(p *placementPass) { p.sessions[0].Branch = "main" }},
		{name: "another repo's session", want: exe, pass: func(p *placementPass) { p.sessions[0].RepoID = 8 }},
		{name: "a session tried it already", want: exe, job: func(j *dbgen.Job) { j.Attempts = 1 }},
		{name: "disconnected", want: exe, pass: func(p *placementPass) {
			b := p.backends[sess]
			b.Unhealthy = true
			p.backends[sess] = b
		}},
		{name: "wrong architecture", want: exe, pass: func(p *placementPass) {
			p.profiles["default"] = dbgen.Profile{Name: "default", Arch: "arm64"}
		}},
		{name: "busy: waits", want: 0, pass: fullSession},
		{name: "busy for ten minutes: normal routes", want: exe, pass: fullSession,
			job: func(j *dbgen.Job) { since := now.Add(-sessionBusyWait); j.WaitingSince = &since }},
		{name: "not reachable through a rule", want: exe,
			job: func(j *dbgen.Job) { j.Labels = `["tiny-ci"]` },
			pass: func(p *placementPass) {
				p.routes[0].Backends = []routeBackend{{BackendID: sess}, {BackendID: exe}}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := base
			p := &placementPass{
				routes: []routeRule{{ID: 1, Backends: []routeBackend{{BackendID: exe}}}},
				backends: map[int64]backendSnapshot{
					exe:  snap(exe, "exe.dev", "exedev", "either", 4, true, true, true, true),
					sess: snap(sess, "Cloud session", kindSession, "amd64", 1, true, false, true, true),
				},
				ruleUsage: map[int64]map[int64]int{}, repoSlots: map[int64]int{},
				profiles: map[string]dbgen.Profile{"default": {Name: "default", Arch: "either"}},
				repos: map[int64]dbgen.Repo{7: {
					ID: 7, FullName: "acme/app", Visibility: "public", DefaultBranch: "main",
					ForkPolicy: "sandbox", AllowSessions: 1,
				}},
				sessions: []sessionRef{{BackendID: sess, RepoID: 7, Branch: "feature"}},
				now:      now,
			}
			if tt.job != nil {
				tt.job(&job)
			}
			if tt.pass != nil {
				tt.pass(p)
			}
			a := p.decide(job, jobRetry{})
			if tt.want == 0 {
				if a.Kind != actNote || a.State != "waiting" || !strings.Contains(a.Note, "cloud session is busy") {
					t.Fatalf("want a wait, got %+v", a)
				}
				return
			}
			if a.Kind != actRoute || a.BackendID != tt.want {
				t.Fatalf("got %+v, want backend %d", a, tt.want)
			}
			if (a.RuleID == 0) != (tt.want == sess) {
				t.Fatalf("rule id %d", a.RuleID)
			}
			p.reserve(job, a.BackendID, a.RuleID)
			if tt.want == sess {
				if b := p.decide(job, jobRetry{}); b.State != "waiting" {
					t.Fatalf("a second job must see the slot taken: %+v", b)
				}
			}
		})
	}
}

func fullSession(p *placementPass) {
	b := p.backends[50]
	b.FreeSlots = 0
	p.backends[50] = b
}

func TestJobResult(t *testing.T) {
	now := baseNow
	recent, old := now.Add(-time.Minute), now.Add(-time.Hour)
	for _, tt := range []struct {
		job  dbgen.Job
		want string
	}{
		{dbgen.Job{State: "queued"}, "pending"},
		{dbgen.Job{State: "running"}, "pending"},
		{dbgen.Job{State: "cleaned", Conclusion: "success"}, "passed"},
		{dbgen.Job{State: "completed", Conclusion: "skipped"}, "passed"},
		{dbgen.Job{State: "completed", Conclusion: "failure"}, "failed"},
		{dbgen.Job{State: "completed", Conclusion: "cancelled"}, "failed"},
		{dbgen.Job{State: "refused"}, "failed"},
		{dbgen.Job{State: "cleaned", FinishedAt: &recent}, "pending"},
		{dbgen.Job{State: "cleaned", FinishedAt: &old}, "failed"},
		{dbgen.Job{State: "cleaned"}, "failed"},
	} {
		if got := jobResult(tt.job, now); got != tt.want {
			t.Errorf("%s/%s = %s, want %s", tt.job.State, tt.job.Conclusion, got, tt.want)
		}
	}
	jobs := latestAttempts([]dbgen.Job{
		{ID: 1, RunID: 5, JobName: "a", RunAttempt: 1}, {ID: 2, RunID: 5, JobName: "b", RunAttempt: 1},
		{ID: 3, RunID: 5, JobName: "a", RunAttempt: 2}, {ID: 4, RunID: 6, JobName: "a", RunAttempt: 1},
	})
	var ids []int64
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}
	if !slices.Equal(ids, []int64{2, 3, 4}) {
		t.Errorf("latest attempts = %v", ids)
	}
}

// ---- end to end ----

type sessionEnv struct {
	*testEnv
	repo  dbgen.Repo
	exeID int64
	url   string
	key   string
}

func newSessionEnv(t *testing.T) *sessionEnv {
	env := newTestEnv(t)
	repo := env.seedRepo("acme/app", "public", "sandbox", "main")
	env.seedProfile("default", "either")
	exeID := env.seedFakeBackend("exe.dev", 4, fake.Options{RunSeconds: 120})
	env.seedRoute("", "", "", []int64{exeID}, 0)
	srv := httptest.NewServer(env.mux)
	t.Cleanup(srv.Close)
	e := &sessionEnv{testEnv: env, repo: repo, exeID: exeID, url: srv.URL}
	e.key = e.newKey(repo.ID)
	e.allow(true)
	return e
}

func (e *sessionEnv) newKey(repoIDs ...int64) string {
	e.t.Helper()
	key, err := randomToken("tcs")
	if err != nil {
		e.t.Fatal(err)
	}
	ids, _ := json.Marshal(repoIDs)
	if _, err := dbgen.New(e.DB).CreateSessionKey(context.Background(), dbgen.CreateSessionKeyParams{
		Name: "test", KeyHash: hashToken(key), RepoIds: string(ids),
	}); err != nil {
		e.t.Fatal(err)
	}
	return key
}

func (e *sessionEnv) allow(on bool) {
	e.t.Helper()
	if _, err := e.DB.Exec("UPDATE repos SET allow_sessions = ? WHERE id = ?", on, e.repo.ID); err != nil {
		e.t.Fatal(err)
	}
}

// attach connects a session for branch and waits until it is usable.
func (e *sessionEnv) attach(branch, id string) (ag *agent.Agent, backendID int64, ended chan error, stop func()) {
	e.t.Helper()
	ag = agent.New(agent.Config{
		Server: e.url, Token: e.key, Name: "vm", Slots: 1,
		Session: &agent.SessionInfo{ID: id, Repo: "Acme/App", Branch: branch}, // a remote may spell it differently
	}, agent.NewFakeManager())
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	ended = make(chan error, 1)
	go func() { ended <- ag.Run(ctx) }()
	e.eventually("session online", func() bool {
		sess, err := dbgen.New(e.DB).GetCISessionByClient(context.Background(), id)
		if err != nil {
			return false
		}
		backendID = sess.BackendID
		_, _, _, online := e.hub.AgentSnapshot(backendID)
		return online && sess.EndedAt == nil
	})
	return ag, backendID, ended, cancel
}

func (e *sessionEnv) eventually(what string, ok func() bool) {
	e.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
		if ok() {
			return
		}
	}
	e.t.Fatal("never happened: " + what)
}

func (e *sessionEnv) prJob(id int64, branch, fork string) {
	e.gh.addRun(id-1000, runContext{Event: "pull_request", HeadBranch: branch, HeadRepo: fork, TargetFullName: e.repo.FullName})
	e.sendJob("queued", id, e.repo, []string{"tiny-ci-pr-42"}, map[string]any{"head_branch": branch, "head_sha": "abc123"})
}

const sessID, sessID2 = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"

func TestSessionRunsItsOwnPullRequest(t *testing.T) {
	e := newSessionEnv(t)
	_, sid, _, _ := e.attach("feature", sessID)

	e.prJob(7001, "feature", "")
	job := e.pollJob(7001, "runner_online", "running")
	if job.BackendID == nil || *job.BackendID != sid || job.RouteID != nil {
		t.Fatalf("want the session, got %+v", job)
	}
	// The runner answers to the pull request's label only.
	e.gh.mu.Lock()
	log := strings.Join(e.gh.callLog, "\n")
	e.gh.mu.Unlock()
	if !strings.Contains(log, "labels=[tiny-ci-pr-42]") {
		t.Fatalf("runner label: %s", log)
	}
	e.sendJob("in_progress", 7001, e.repo, []string{"tiny-ci-pr-42"}, map[string]any{"runner_name": job.RunnerName, "runner_id": job.RunnerID})
	e.pollJob(7001, "running")
	e.sendJob("completed", 7001, e.repo, []string{"tiny-ci-pr-42"}, map[string]any{"conclusion": "success"})
	e.pollJob(7001, "cleaned")

	// The session hears about it, and leaves no cache row behind.
	var st backend.SessionStatus
	if code, body := e.call(e.key, "/api/session/status?repo=acme/app&sha=abc123"); code != 200 || json.Unmarshal(body, &st) != nil ||
		len(st.Jobs) != 1 || st.Jobs[0].Result != "passed" || !strings.HasPrefix(st.Jobs[0].Host, "Cloud session feature") {
		t.Fatalf("status %d: %s", code, body)
	}
	if rows, _ := dbgen.New(e.DB).ListCaches(context.Background()); len(rows) != 0 {
		t.Fatalf("caches: %+v", rows)
	}
	// Other branches use the normal routes.
	e.prJob(7002, "other", "")
	if j := e.pollJob(7002, "runner_online"); *j.BackendID != e.exeID {
		t.Fatalf("another branch's job ran in the session: %+v", j)
	}
}

// Without a session a PR label means what the short label means.
func TestPRLabelWithoutSession(t *testing.T) {
	e := newSessionEnv(t)
	e.prJob(7101, "feature", "")
	if j := e.pollJob(7101, "runner_online"); *j.BackendID != e.exeID || j.RouteID == nil {
		t.Fatalf("%+v", j)
	}
}

// A stranger's fork asks for this pull request's label and wins the race
// for the session's runner: the runner is destroyed, and the session's own
// job is not lost.
func TestSessionRunnerTakenByFork(t *testing.T) {
	e := newSessionEnv(t)
	_, sid, _, _ := e.attach("feature", sessID)
	e.prJob(7201, "feature", "")
	own := e.pollJob(7201, "runner_online")
	if *own.BackendID != sid {
		t.Fatalf("%+v", own)
	}
	inst := *own.InstanceID
	e.prJob(7202, "feature", "eve/app") // same branch name, another repo
	e.pollJob(7202, "runner_online", "waiting", "queued")
	e.sendJob("in_progress", 7202, e.repo, []string{"tiny-ci-pr-42"}, map[string]any{"runner_name": own.RunnerName, "runner_id": 1})
	e.eventually("the runner's VM destroyed", func() bool {
		i, err := dbgen.New(e.DB).GetInstance(context.Background(), inst)
		return err == nil && i.State == "destroyed"
	})
	// The repo is fork-locked now; its own session still serves it.
	e.eventually("own job placed again", func() bool {
		j, err := dbgen.New(e.DB).GetJobByGithubID(context.Background(), 7201)
		return err == nil && j.State == "runner_online" && *j.InstanceID != inst
	})
}

// A stopped session's waiting job moves to the normal routes at once; the
// same client can come back.
func TestSessionStopRequeues(t *testing.T) {
	e := newSessionEnv(t)
	ag, sid, _, stop := e.attach("feature", sessID)
	e.prJob(7301, "feature", "")
	j := e.pollJob(7301, "runner_online")
	if *j.BackendID != sid {
		t.Fatalf("%+v", j)
	}
	ag.Bye()
	stop()
	e.eventually("requeued to exe.dev", func() bool {
		j, err := dbgen.New(e.DB).GetJobByGithubID(context.Background(), 7301)
		return err == nil && j.State == "runner_online" && *j.BackendID == e.exeID
	})
	if !e.gh.runnerDeleted(*j.RunnerID) {
		t.Fatal("the session's unused runner is still registered")
	}
	if rows, _ := dbgen.New(e.DB).ListBackends(context.Background()); len(rows) != 1 {
		t.Fatalf("an ended session is still a host: %+v", rows)
	}
	if e.backendNames(context.Background())[sid] == "" {
		t.Fatal("old jobs can no longer name the session")
	}
	if _, again, _, _ := e.attach("feature", sessID); again != sid {
		t.Fatalf("resumed as %d, was %d", again, sid)
	}
}

// A session that vanishes is retired after the linger, not before.
func TestSessionRetiredWhenGone(t *testing.T) {
	e := newSessionEnv(t)
	_, sid, _, stop := e.attach("feature", sessID)
	stop()
	e.eventually("offline", func() bool { _, _, _, on := e.hub.AgentSnapshot(sid); return !on })
	sc := e.scheduler
	ended := func() bool {
		s, err := dbgen.New(e.DB).GetCISession(context.Background(), sid)
		return err == nil && s.EndedAt != nil
	}
	started := sc.startedAt
	defer func() { sc.startedAt = started }()
	sc.startedAt = time.Now().Add(-time.Hour)
	sc.retireGoneSessions()
	if ended() {
		t.Fatal("retired while it may still reconnect")
	}
	_ = dbgen.New(e.DB).TouchCISession(context.Background(), dbgen.TouchCISessionParams{LastSeenAt: time.Now().Add(-2 * sessionLinger), BackendID: sid})
	sc.retireGoneSessions()
	if !ended() {
		t.Fatal("not retired")
	}
}

func TestRevokedKeyEndsSession(t *testing.T) {
	e := newSessionEnv(t)
	_, sid, ended, _ := e.attach("feature", sessID)
	keys, _ := dbgen.New(e.DB).ListSessionKeys(context.Background())
	if ok, err := e.revokeSessionKey(context.Background(), keys[0].ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if s, err := dbgen.New(e.DB).GetCISession(context.Background(), sid); err != nil || s.EndedAt == nil {
		t.Fatalf("still attached: %+v %v", s, err)
	}
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "revoked") {
			t.Fatalf("client ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the client keeps knocking with a revoked key")
	}
}

func (e *sessionEnv) call(key, path string) (int, []byte) {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestSessionAuth(t *testing.T) {
	e := newSessionEnv(t)
	other := e.seedRepo("acme/secret", "private", "", "main")
	otherKey := e.newKey(other.ID)
	const check = "/api/session/check?repo=Acme/APP&branch="
	for _, tt := range []struct {
		name, key, path string
		want            int
	}{
		{"ok", e.key, check + "feature", 200},
		{"no key", "", check + "feature", 401},
		{"wrong key", "tcs_nope", check + "feature", 401},
		{"key for another repo", otherKey, check + "feature", 403},
		{"default branch", e.key, check + "main", 403},
		{"no branch", e.key, check, 403},
		{"another repo's results", e.key, "/api/session/status?repo=acme/secret&sha=abc", 403},
		{"no key, results", "", "/api/session/status?repo=acme/app&sha=abc", 401},
		{"no key, binary", "", "/api/session/binary", 401},
		{"attach without a key", "", "/session/ws?repo=acme/app&branch=feature&arch=amd64&id=" + sessID, 401},
		{"attach with a bad id", e.key, "/session/ws?repo=acme/app&branch=feature&arch=amd64&id=x", 400},
		{"attach to the default branch", e.key, "/session/ws?repo=acme/app&branch=main&arch=amd64&id=" + sessID2, 403},
		// A session key is no agent token and no dashboard login.
		{"agent socket", e.key, "/agent/ws", 401},
		{"dashboard", e.key, "/api/v1/sessions", 401},
	} {
		if code, body := e.call(tt.key, tt.path); code != tt.want {
			t.Errorf("%s: %d %s, want %d", tt.name, code, body, tt.want)
		}
	}
	e.allow(false)
	if code, body := e.call(e.key, check+"feature"); code != 403 || !strings.Contains(string(body), "Repositories page") {
		t.Errorf("switch off: %d %s", code, body)
	}
}

// The dashboard's side: a key is shown once, sessions are not listed as
// hosts and cannot be edited as such.
func TestSessionDashboardAPI(t *testing.T) {
	e := newSessionEnv(t)
	_, sid, _, _ := e.attach("feature", sessID)
	do := func(h http.HandlerFunc, method, body string, id string) (int, string) {
		req := httptest.NewRequest(method, "/x", bytes.NewReader([]byte(body)))
		req.SetPathValue("id", id)
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, body := do(e.handleV1CreateSessionKey, "POST", `{"name":"x","repoIds":[]}`, ""); code != 400 {
		t.Errorf("a key without repos: %d %s", code, body)
	}
	if code, body := do(e.handleV1CreateSessionKey, "POST", `{"name":"laptop","repoIds":[`+jsonInt(e.repo.ID)+`]}`, ""); code != 200 || !strings.Contains(body, `"key":"tcs_`) {
		t.Errorf("create: %d %s", code, body)
	}
	_, body := do(e.handleV1Sessions, "GET", "", "")
	if strings.Contains(body, "tcs_") || !strings.Contains(body, `"branch":"feature"`) || !strings.Contains(body, `"online":true`) || !strings.Contains(body, `"repos":["acme/app"]`) {
		t.Errorf("sessions: %s", body)
	}
	if _, body := do(e.handleV1Backends, "GET", "", ""); strings.Contains(body, "Cloud session") {
		t.Errorf("listed as a host: %s", body)
	}
	if code, _ := do(e.handleV1UpdateBackend, "PATCH", `{"slots":9}`, jsonInt(sid)); code != 404 {
		t.Errorf("edited as a host: %d", code)
	}
	if code, _ := do(e.handleV1DeleteBackend, "DELETE", "", jsonInt(sid)); code != 404 {
		t.Errorf("deleted as a host: %d", code)
	}
}

func jsonInt(n int64) string { b, _ := json.Marshal(n); return string(b) }
