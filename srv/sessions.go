package srv

// Cloud sessions: a coding agent's own machine (a Claude cloud session)
// attaches as a one-slot host and runs the jobs of its own pull request
// (docs/cloud-sessions.md).
//
// A session is a backend of kind "session", reached through the agent hub
// like a Mac, but it is never listed in a routing rule: matchSession
// decides, before the router, whether a job belongs to one. It comes and
// goes with its connection; when it is gone for sessionLinger it is
// retired and whatever waited on it goes back to the normal routes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/ashiknesin/tiny-ci/backend"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

const (
	kindSession = "session"
	// sessionSlots: a session's machine is small and the agent is using it
	// too, so it runs one job at a time.
	sessionSlots = 1
	// sessionBusyWait is how long a job waits for its busy session before
	// the normal routes take it.
	sessionBusyWait = 10 * time.Minute
	// sessionLinger: how long a session may be disconnected before it is
	// retired.
	sessionLinger = agentStaleAfter
)

// ---- matching (pure) ----

// sessionRef is a live session as placement sees it; its slots and health
// are in the backend snapshot with the same id.
type sessionRef struct {
	BackendID int64
	RepoID    int64
	Branch    string
}

// sessionOwns: may this job run in this session? Only a pull request job
// from the session's own repo and branch. A fork's never may, whatever the
// repo's fork policy: a session holds its user's GitHub access.
func sessionOwns(job dbgen.Job, repo dbgen.Repo, s sessionRef) bool {
	return repo.AllowSessions != 0 &&
		job.Event == "pull_request" && job.ForkFullName == "" &&
		job.RepoID == s.RepoID && repo.ID == s.RepoID &&
		job.HeadBranch != "" && job.HeadBranch != repo.DefaultBranch &&
		job.HeadBranch == s.Branch
}

// sessionAction places a job in its session, or holds it while the session
// is busy. ok is false when the normal routes should decide: no session,
// no PR label, or an earlier attempt already failed (a job is tried in a
// session once).
func (p *placementPass) sessionAction(job dbgen.Job, repo dbgen.Repo, profileArch string, waitingSince time.Time) (placementAction, bool) {
	if _, forPR := runnerLabel(job); !forPR || job.Attempts > 0 {
		return placementAction{}, false
	}
	busy := false
	for _, s := range p.sessions {
		b, ok := p.backends[s.BackendID]
		if !ok || !b.Enabled || b.Unhealthy || !archOK(profileArch, b.Arch) || !sessionOwns(job, repo, s) {
			continue
		}
		if b.FreeSlots > 0 {
			return placementAction{Kind: actRoute, State: "provisioning", BackendID: s.BackendID}, true
		}
		busy = true
	}
	if left := waitingSince.Add(sessionBusyWait).Sub(p.now); busy && left > 0 {
		mins := int((left + time.Minute - 1) / time.Minute)
		return note("waiting", fmt.Sprintf("the pull request's cloud session is busy; other hosts take over in %d min", mins)), true
	}
	return placementAction{}, false
}

// jobResult is what a session is told about a job: "passed", "failed" or
// "pending". A finished job GitHub has not named a conclusion for yet is
// pending for a short while (its completed webhook is on the way).
func jobResult(job dbgen.Job, now time.Time) string {
	switch job.State {
	case "refused", "failed":
		return "failed"
	case "completed", "cleaned":
		switch job.Conclusion {
		case "success", "skipped", "neutral":
			return "passed"
		case "":
			done := job.FinishedAt
			if done == nil {
				done = job.CleanedAt
			}
			if done != nil && now.Sub(*done) < 2*time.Minute {
				return "pending"
			}
		}
		return "failed"
	}
	return "pending"
}

// ---- keys ----

// sessionKey authenticates a request by its session key.
func (s *Server) sessionKey(r *http.Request) (dbgen.SessionKey, bool) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || raw == "" {
		return dbgen.SessionKey{}, false
	}
	q := dbgen.New(s.DB)
	key, err := q.GetSessionKeyByHash(r.Context(), hashToken(raw))
	if err != nil {
		return dbgen.SessionKey{}, false
	}
	_ = q.TouchSessionKey(r.Context(), dbgen.TouchSessionKeyParams{LastUsedAt: timePtrNow(), ID: key.ID})
	return key, true
}

// withSessionKey guards the endpoints a session calls. Errors are plain
// text: a command line prints them.
func (s *Server) withSessionKey(next func(http.ResponseWriter, *http.Request, dbgen.SessionKey)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := s.sessionKey(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="tiny-ci"`)
			http.Error(w, "invalid or revoked session key", http.StatusUnauthorized)
			return
		}
		next(w, r, key)
	}
}

func keyRepoIDs(key dbgen.SessionKey) []int64 {
	var ids []int64
	_ = json.Unmarshal([]byte(key.RepoIds), &ids)
	return ids
}

// keyRepo finds the repo a key names. GitHub names are case-insensitive
// and a git remote may spell them differently. "Not installed" and "not in
// this key" answer alike, so a key learns nothing about other repos.
func (s *Server) keyRepo(ctx context.Context, key dbgen.SessionKey, fullName string) (dbgen.Repo, error) {
	q := dbgen.New(s.DB)
	for _, id := range keyRepoIDs(key) {
		if repo, err := q.GetRepo(ctx, id); err == nil && strings.EqualFold(repo.FullName, fullName) {
			return repo, nil
		}
	}
	return dbgen.Repo{}, fmt.Errorf("this session key may not be used for %s", fullName)
}

// checkAttach: may this key attach a session for repo + branch?
func (s *Server) checkAttach(ctx context.Context, key dbgen.SessionKey, fullName, branch string) (dbgen.Repo, error) {
	repo, err := s.keyRepo(ctx, key, fullName)
	if err != nil {
		return repo, err
	}
	if repo.AllowSessions == 0 {
		return repo, fmt.Errorf("cloud sessions are off for %s; turn them on on tiny-ci's Repositories page", repo.FullName)
	}
	if branch == "" || branch == repo.DefaultBranch {
		return repo, fmt.Errorf("a session runs a pull request's jobs: check out its branch first, not the default branch")
	}
	return repo, nil
}

// ---- endpoints a session calls ----

// handleSessionCheck is GET /api/session/check: what `session start` asks
// before it prepares the machine.
func (s *Server) handleSessionCheck(w http.ResponseWriter, r *http.Request, key dbgen.SessionKey) {
	repo, err := s.checkAttach(r.Context(), key, r.URL.Query().Get("repo"), r.URL.Query().Get("branch"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	image := ""
	if p, err := dbgen.New(s.DB).GetProfile(r.Context(), "default"); err == nil {
		image = p.Image
	}
	writePlainJSON(w, backend.SessionCheck{Repo: repo.FullName, Image: image})
}

// handleSessionStatus is GET /api/session/status: how the jobs of one
// commit are doing, wherever they run.
func (s *Server) handleSessionStatus(w http.ResponseWriter, r *http.Request, key dbgen.SessionKey) {
	repo, err := s.keyRepo(r.Context(), key, r.URL.Query().Get("repo"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	sha := r.URL.Query().Get("sha")
	if sha == "" {
		http.Error(w, "missing sha", http.StatusBadRequest)
		return
	}
	jobs, err := dbgen.New(s.DB).ListJobsBySHA(r.Context(), dbgen.ListJobsBySHAParams{RepoID: repo.ID, HeadSha: sha})
	if err != nil {
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	names := s.backendNames(r.Context())
	out := backend.SessionStatus{Jobs: []backend.SessionJob{}}
	now := time.Now()
	for _, j := range latestAttempts(jobs) {
		row := backend.SessionJob{
			GithubJobID: j.GithubJobID, Name: j.JobName, State: j.State, Note: j.Note,
			Conclusion: j.Conclusion, Result: jobResult(j, now), URL: j.HtmlUrl,
		}
		if j.BackendID != nil {
			row.Host = names[*j.BackendID]
		}
		out.Jobs = append(out.Jobs, row)
	}
	writePlainJSON(w, out)
}

// latestAttempts drops jobs that a re-run of the same workflow run
// replaced.
func latestAttempts(jobs []dbgen.Job) []dbgen.Job {
	key := func(j dbgen.Job) string { return fmt.Sprintf("%d/%s", j.RunID, j.JobName) }
	latest := map[string]int64{}
	for _, j := range jobs {
		latest[key(j)] = max(latest[key(j)], j.RunAttempt)
	}
	return slices.DeleteFunc(slices.Clone(jobs), func(j dbgen.Job) bool { return j.RunAttempt < latest[key(j)] })
}

// handleSessionBinary is GET /api/session/binary: this server's own
// binary, for a session's setup script. It needs a key because the
// repository it is built from is private.
func (s *Server) handleSessionBinary(w http.ResponseWriter, r *http.Request, _ dbgen.SessionKey) {
	arch := r.URL.Query().Get("arch")
	if arch == "" {
		arch = "amd64"
	}
	if runtime.GOOS != "linux" || arch != runtime.GOARCH {
		http.Error(w, fmt.Sprintf("this server is %s/%s and has no linux/%s binary; build one with `go build ./cmd/tiny-ci`", runtime.GOOS, runtime.GOARCH, arch), http.StatusNotFound)
		return
	}
	path, err := os.Executable()
	if err != nil {
		http.Error(w, "binary not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, path)
}

func writePlainJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

var sessionClientID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// handleSessionWS upgrades GET /session/ws: the session's end of the agent
// protocol. The key authenticates it; the client's own id makes a
// reconnect resume the same session.
func (h *agentHub) handleSessionWS(w http.ResponseWriter, r *http.Request, key dbgen.SessionKey) {
	in := r.URL.Query()
	repo, err := h.s.checkAttach(r.Context(), key, in.Get("repo"), in.Get("branch"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	arch := in.Get("arch")
	if !sessionClientID.MatchString(in.Get("id")) || (arch != "amd64" && arch != "arm64") {
		http.Error(w, "bad session id or arch", http.StatusBadRequest)
		return
	}
	sess, err := h.s.attachSession(r.Context(), key, repo, attachRequest{
		ClientID: in.Get("id"), Branch: in.Get("branch"), Arch: arch,
		Host: truncate(in.Get("host"), 60), Version: truncate(in.Get("version"), 40),
	})
	if errors.Is(err, errSessionMismatch) {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if err != nil {
		slog.Error("session: attach", "error", err)
		http.Error(w, "db error", http.StatusInternalServerError)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		return
	}
	h.serveConn(&agentConn{
		backendID: sess.BackendID, session: true, conn: conn,
		lastPong: time.Now(), slots: sessionSlots,
	})
	slog.Info("session: attached", "repo", repo.FullName, "branch", sess.Branch, "backend", sess.BackendID)
	h.s.scheduler.wakeNow()
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

type attachRequest struct{ ClientID, Branch, Arch, Host, Version string }

var errSessionMismatch = errors.New("that session id belongs to another key, repository or branch")

// attachSession creates the session's rows, or resumes them after a
// reconnect (also after it was retired: a paused machine woke up).
func (s *Server) attachSession(ctx context.Context, key dbgen.SessionKey, repo dbgen.Repo, in attachRequest) (dbgen.CiSession, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return dbgen.CiSession{}, err
	}
	defer func() { _ = tx.Rollback() }()
	q := dbgen.New(tx)
	now := time.Now()
	if cur, err := q.GetCISessionByClient(ctx, in.ClientID); err == nil {
		if cur.KeyID != key.ID || cur.RepoID != repo.ID || cur.Branch != in.Branch {
			return dbgen.CiSession{}, errSessionMismatch
		}
		if err := q.ResumeCISession(ctx, dbgen.ResumeCISessionParams{Version: in.Version, LastSeenAt: now, BackendID: cur.BackendID}); err != nil {
			return dbgen.CiSession{}, err
		}
		if err := q.SetBackendEnabled(ctx, dbgen.SetBackendEnabledParams{Enabled: 1, ID: cur.BackendID}); err != nil {
			return dbgen.CiSession{}, err
		}
		return cur, tx.Commit()
	}
	res, err := q.CreateBackend(ctx, dbgen.CreateBackendParams{
		Kind: kindSession, Name: fmt.Sprintf("Cloud session %s (%s)", in.Branch, in.ClientID[:6]),
		Slots: sessionSlots, Arch: in.Arch,
	})
	if err != nil {
		return dbgen.CiSession{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return dbgen.CiSession{}, err
	}
	if err := q.CreateCISession(ctx, dbgen.CreateCISessionParams{
		BackendID: id, ClientID: in.ClientID, KeyID: key.ID, RepoID: repo.ID,
		Branch: in.Branch, Host: in.Host, Version: in.Version, LastSeenAt: now,
	}); err != nil {
		return dbgen.CiSession{}, err
	}
	if err := tx.Commit(); err != nil {
		return dbgen.CiSession{}, err
	}
	return dbgen.New(s.DB).GetCISession(ctx, id)
}

// revokeSessionKey ends a key and every session attached with it.
func (s *Server) revokeSessionKey(ctx context.Context, id int64) (bool, error) {
	q := dbgen.New(s.DB)
	n, err := q.RevokeSessionKey(ctx, dbgen.RevokeSessionKeyParams{RevokedAt: timePtrNow(), ID: id})
	if err != nil || n == 0 {
		return false, err
	}
	live, err := q.ListLiveCISessions(ctx)
	if err != nil {
		return true, err
	}
	for _, sess := range live {
		if sess.KeyID == id {
			s.hub.closeBackend(sess.BackendID, "session key revoked")
			s.scheduler.retireSession(sess.BackendID, "its key was revoked")
		}
	}
	return true, nil
}

// ---- lifecycle ----

// retireGoneSessions ends sessions that stayed disconnected. After a
// restart of this server they first get time to reconnect.
func (sc *scheduler) retireGoneSessions() {
	now := time.Now()
	if now.Sub(sc.startedAt) < sessionLinger {
		return
	}
	live, err := dbgen.New(sc.s.DB).ListLiveCISessions(sc.ctx)
	if err != nil {
		return
	}
	for _, sess := range live {
		if _, _, _, online := sc.hub.AgentSnapshot(sess.BackendID); !online && now.Sub(sess.LastSeenAt) > sessionLinger {
			sc.retireSession(sess.BackendID, "it disconnected")
		}
	}
	// A job whose VM came up while its session was ending.
	if ended, err := dbgen.New(sc.s.DB).ListEndedSessionsWithInstances(sc.ctx); err == nil {
		for _, id := range ended {
			sc.releaseSessionJobs(id, "it ended")
		}
	}
}

// retireSession ends a session and frees what waited on it.
func (sc *scheduler) retireSession(backendID int64, why string) {
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	if n, err := q.EndCISession(ctx, dbgen.EndCISessionParams{EndedAt: timePtrNow(), BackendID: backendID}); err != nil || n == 0 {
		return
	}
	_ = q.SetBackendEnabled(ctx, dbgen.SetBackendEnabledParams{Enabled: 0, ID: backendID})
	slog.Info("session: ended", "backend", backendID, "why", why)
	sc.releaseSessionJobs(backendID, why)
}

// releaseSessionJobs sends a job waiting for an ended session's runner back
// to the queue, and so to the normal routes. A job already running is left
// alone, because its runner talks to GitHub directly and may still finish;
// if the machine is gone, GitHub fails the job.
func (sc *scheduler) releaseSessionJobs(backendID int64, why string) {
	ctx := context.Background()
	q := dbgen.New(sc.s.DB)
	instances, err := q.ListLiveInstancesByBackend(ctx, backendID)
	if err != nil {
		return
	}
	for _, inst := range instances {
		if inst.State == "provisioning" {
			// Fail its create now rather than at the timeout; provision
			// then requeues the job.
			sc.hub.notifyWaiters(backendID, backend.Frame{Type: "created", ID: inst.ExternalID, Error: "the cloud session ended: " + why})
			continue
		}
		var job dbgen.Job
		if inst.JobID != nil {
			if job, err = q.GetJob(ctx, *inst.JobID); err != nil {
				continue
			}
			if job.State != "runner_online" {
				continue
			}
			if !sc.move(ctx, job.ID, jobMove{
				From: "runner_online", To: "queued", Note: "its cloud session ended (" + why + "); requeued",
				Set: func(q *dbgen.Queries) error { return q.ClearJobInstance(ctx, job.ID) },
			}) {
				continue // its runner just took it
			}
		}
		_ = q.MarkInstanceDestroyed(ctx, dbgen.MarkInstanceDestroyedParams{DestroyedAt: timePtrNow(), ID: inst.ID})
		// Nobody will report this runner's exit: release its watcher.
		sc.hub.notifyWaiters(backendID, backend.Frame{Type: "exited", ID: inst.ExternalID})
		if job.RunnerID != nil {
			if repo, err := q.GetRepo(ctx, job.RepoID); err == nil {
				sc.dropRunnerRecord(repo, *job.RunnerID)
			}
		}
	}
	sc.wakeNow()
}

// loadSessions lists the live sessions for a placement pass.
func (sc *scheduler) loadSessions(ctx context.Context, q *dbgen.Queries) []sessionRef {
	rows, err := q.ListLiveCISessions(ctx)
	if err != nil {
		return nil
	}
	out := make([]sessionRef, 0, len(rows))
	for _, r := range rows {
		out = append(out, sessionRef{BackendID: r.BackendID, RepoID: r.RepoID, Branch: r.Branch})
	}
	return out
}

// ---- dashboard API ----

func (s *Server) handleV1Sessions(w http.ResponseWriter, r *http.Request) {
	q := dbgen.New(s.DB)
	keys, err := q.ListSessionKeys(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	live, err := q.ListLiveCISessions(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	repoNames := map[int64]string{}
	if repos, err := q.ListRepos(r.Context()); err == nil {
		for _, rp := range repos {
			repoNames[rp.ID] = rp.FullName
		}
	}
	keyNames := map[int64]string{}
	keyRows := make([]sessionKeyRow, 0, len(keys))
	for _, k := range keys {
		keyNames[k.ID] = k.Name
		keyRows = append(keyRows, toSessionKeyRow(k, repoNames))
	}
	sessRows := make([]sessionRow, 0, len(live))
	for _, sess := range live {
		_, _, _, online := s.hub.AgentSnapshot(sess.BackendID)
		insts, _ := q.ListLiveInstancesByBackend(r.Context(), sess.BackendID)
		sessRows = append(sessRows, sessionRow{
			ID: sess.BackendID, Repo: repoNames[sess.RepoID], Branch: sess.Branch, Host: sess.Host,
			KeyName: keyNames[sess.KeyID], Online: online, Busy: len(insts) > 0,
			AttachedAt: sess.AttachedAt, LastSeenAt: sess.LastSeenAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessRows, "keys": keyRows})
}

func (s *Server) handleV1CreateSessionKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name    string  `json:"name"`
		RepoIDs []int64 `json:"repoIds"`
	}
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 60 {
		writeErr(w, http.StatusBadRequest, "name is required (max 60 chars)")
		return
	}
	slices.Sort(in.RepoIDs)
	in.RepoIDs = slices.Compact(in.RepoIDs)
	if len(in.RepoIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "choose at least one repository")
		return
	}
	q := dbgen.New(s.DB)
	for _, id := range in.RepoIDs {
		if _, err := q.GetRepo(r.Context(), id); err != nil {
			writeErr(w, http.StatusBadRequest, "no such repository")
			return
		}
	}
	key, err := randomToken("tcs")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "token")
		return
	}
	ids, _ := json.Marshal(in.RepoIDs)
	if _, err := q.CreateSessionKey(r.Context(), dbgen.CreateSessionKeyParams{
		Name: in.Name, KeyHash: hashToken(key), RepoIds: string(ids),
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	s.audit(r.Context(), "admin", "session_key.create", in.Name)
	writeJSON(w, http.StatusOK, map[string]any{"key": key}) // shown once
}

func (s *Server) handleV1RevokeSessionKey(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad key id")
		return
	}
	ok, err := s.revokeSessionKey(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "db error")
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "no such session key")
		return
	}
	s.audit(r.Context(), "admin", "session_key.revoke", fmt.Sprintf("key %d", id))
	writeJSON(w, http.StatusOK, map[string]any{})
}
