package srv

// Placement: one pass over the queued and waiting jobs (PRD §4 step 2).
//
// loadPlacementPass reads everything a pass needs once; decide is the
// pure per-job policy in front of the router (run context, installed
// repo, fork policy, profiles, repo concurrency, retry backoff, then
// route()); reserve books the capacity a routed job takes, so the next
// job in the same pass sees it. The scheduler only applies the actions.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// slotStates are the job states that hold (or are about to hold) a VM.
var slotStates = []string{"routed", "provisioning", "runner_online", "running"}

type placementPass struct {
	routes   []routeRule
	backends map[int64]backendSnapshot
	// ruleUsage: rule → backend → VMs that rule placed there.
	ruleUsage map[int64]map[int64]int
	// repoSlots: repo → jobs holding a VM (repo concurrency cap).
	repoSlots map[int64]int
	profiles  map[string]dbgen.Profile
	repos     map[int64]dbgen.Repo
	sessions  []sessionRef // live cloud sessions (sessions.go)
	now       time.Time
	cursor    int // round-robin cursor for this pass
	routed    map[int64]dbgen.Relay
	providers map[int64]string
}

// jobRetry is the scheduler's in-memory retry state for one job.
type jobRetry struct {
	RunCtxTries    int
	RunCtxFetching bool
	RunCtxLastTry  time.Time
	LastAttempt    time.Time // last provision attempt
}

type placementKind int

const (
	actNote        placementKind = iota // set State + Note
	actFetchRunCtx                      // (re)fetch the workflow run, then note
	actRoute                            // place on BackendID via RuleID
)

type placementAction struct {
	Kind      placementKind
	State     string
	Note      string
	BackendID int64
	RuleID    int64 // 0: placed in a cloud session, not by a rule
}

func note(state, msg string) placementAction {
	return placementAction{Kind: actNote, State: state, Note: msg}
}

const runCtxMaxTries = 5

// runCtxBackoff: 0, 2s, 4s, 8s, 16s between run-context fetches.
func runCtxBackoff(tries int) time.Duration {
	if tries == 0 {
		return 0
	}
	return time.Duration(1<<tries) * time.Second
}

// provisionBackoff: 4s, 6s, 8s… capped at 60s after the nth failure.
func provisionBackoff(attempts int64) time.Duration {
	return min(time.Duration(attempts+1)*2*time.Second, 60*time.Second)
}

const retrySuffix = "; retrying in "

// decide is the placement policy for one queued/waiting job. Pure: it
// reads only the pass and its arguments.
func (p *placementPass) decide(job dbgen.Job, rt jobRetry) placementAction {
	// Relay jobs are answered by the scheduler, not placed on a host.
	if isRelayJob(job) {
		return note("waiting", "answering relay")
	}

	// Run context (event/fork) is a precondition: the fork policy and the
	// cache trust rule need it, and nothing a job reports may stand in.
	if job.Event == "" {
		const waitingNote = "waiting for workflow run details"
		if !rt.RunCtxFetching && p.now.Sub(rt.RunCtxLastTry) >= runCtxBackoff(rt.RunCtxTries) {
			return placementAction{Kind: actFetchRunCtx, State: "queued", Note: waitingNote}
		}
		return note("queued", waitingNote)
	}

	repo, ok := p.repos[job.RepoID]
	if !ok {
		return note("failed", "repository is no longer installed")
	}
	// A job the relay sent to an external provider waits for that
	// provider's runner; tiny-ci does not boot a VM for it.
	if job.Profile == "hosted" || job.ProviderID != nil {
		name := "the provider"
		if job.ProviderID != nil {
			if n := p.providers[*job.ProviderID]; n != "" {
				name = n
			}
		}
		return note("waiting", "waiting for "+name+" to pick up the job")
	}
	// Fork PR policy (PRD §7): refuse creates no VM.
	if repo.ForkPolicy == "refuse" && job.ForkFullName != "" {
		return note("refused", "refused: fork PR ("+job.ForkFullName+")")
	}
	profileName := job.Profile
	if isRoutedJob(job) {
		profileName = "default"
	}
	profile, ok := p.profiles[profileName]
	if !ok {
		return note("failed", "profile "+job.Profile+" is not defined — add it on the Profiles page")
	}
	// Repo-allowed profiles: a fork cannot escalate by editing the label.
	if allowed := parseStringList(repo.AllowedProfiles); len(allowed) > 0 && !containsString(allowed, job.Profile) {
		return note("refused", "profile "+job.Profile+" is not allowed for this repository")
	}
	// Per-repo concurrency cap (PRD §7: burn/spend control): jobs holding
	// a VM count, waiting ones (this one included) do not.
	if repo.ConcurrencyLimit > 0 && int64(p.repoSlots[job.RepoID]) >= repo.ConcurrencyLimit {
		return note("waiting", fmt.Sprintf("repo concurrency limit reached (%d running)", repo.ConcurrencyLimit))
	}
	// Backoff after a provision failure, keeping the failure visible.
	if job.Attempts > 0 && !rt.LastAttempt.IsZero() {
		if wait := provisionBackoff(job.Attempts) - p.now.Sub(rt.LastAttempt); wait > 0 {
			reason, _, _ := strings.Cut(job.Note, retrySuffix)
			return note("waiting", reason+retrySuffix+wait.Round(time.Second).String())
		}
	}

	waitingSince := p.now
	if job.WaitingSince != nil {
		waitingSince = *job.WaitingSince
	}
	sandboxed := sandboxedFork(job, repo)
	jobRoute := jobForRoute{
		RepoFullName: job.FullName, Visibility: repo.Visibility,
		Profile: job.Profile, ProfileArch: profile.Arch,
		ProfileMaxMinutes:    int(jobCeiling(profile.MaxJobMinutes, sandboxed) / time.Minute),
		Event:                job.Event,
		RepoAllowedOnHost:    repo.AllowHost != 0,
		RepoAllowedOnSSHGift: repo.AllowSshgift != 0,
		SandboxedFork:        sandboxed,
		ForkLocked:           forkLocked(repo),
	}

	// A one-time label from a relay stays on the host the relay chose,
	// re-checking eligibility (e.g. if ssh.gift opt-in or visibility changed).
	if backendID, reason, ok := p.routedBackend(job); ok {
		if reason != "" {
			return note("waiting", reason)
		}
		if b, exists := p.backends[backendID]; exists {
			if b.Kind == "sshgift" {
				if why := sshgiftBlockReason(jobRoute, b.Name); why != "" {
					return note("waiting", why)
				}
			}
			if b.FreeSlots > 0 && b.Enabled && !b.Unhealthy {
				return placementAction{Kind: actRoute, State: "provisioning", BackendID: backendID}
			}
		}
		name := p.backendName(backendID)
		return note("waiting", name+" is full")
	}
	// The pull request's own cloud session comes before the rules.
	if a, ok := p.sessionAction(job, repo, profile.Arch, waitingSince); ok {
		return a
	}
	d := route(routeInput{
		Job:   jobRoute,
		Rules: p.routes, Backends: p.backends, RuleUsage: p.ruleUsage,
		Now: p.now, WaitingSince: waitingSince, Cursor: p.cursor,
	})
	if d.Chosen {
		return placementAction{Kind: actRoute, State: "provisioning", BackendID: d.BackendID, RuleID: d.RuleID}
	}
	return note("waiting", d.Reason)
}

// reserve books one VM on backendID through ruleID for the rest of the
// pass.
func (p *placementPass) reserve(job dbgen.Job, backendID, ruleID int64) {
	if b, ok := p.backends[backendID]; ok {
		b.FreeSlots--
		p.backends[backendID] = b
	}
	if ruleID != 0 {
		if p.ruleUsage[ruleID] == nil {
			p.ruleUsage[ruleID] = map[int64]int{}
		}
		p.ruleUsage[ruleID][backendID]++
	}
	p.repoSlots[job.RepoID]++
}

func (p *placementPass) routedBackend(job dbgen.Job) (int64, string, bool) {
	id, ok := routedRelayID(parseStringList(job.Labels))
	if !ok {
		return 0, "", false
	}
	// The pass does not open the database: the scheduler fills Routed.
	if p.routed == nil {
		return 0, "relay decision not found", true
	}
	rel, found := p.routed[id]
	if !found {
		return 0, "relay decision not found", true
	}
	if rel.TargetKind != "backend" {
		return 0, "relay did not pick a local host", true
	}
	return rel.TargetID, "", true
}

func (p *placementPass) backendName(id int64) string {
	if b, ok := p.backends[id]; ok {
		return b.Name
	}
	return fmt.Sprintf("host %d", id)
}

// loadPlacementPass reads the rules, backends, profiles, repos and current
// occupancy. A backend's occupancy is its live VMs plus jobs routed to it
// whose VM row does not exist yet (provisioning is asynchronous).
func (sc *scheduler) loadPlacementPass(ctx context.Context, q *dbgen.Queries) (*placementPass, error) {
	holding, err := q.ListJobsByState(ctx, slotStates)
	if err != nil {
		return nil, err
	}
	instances, err := q.ListInstances(ctx)
	if err != nil {
		return nil, err
	}
	occupied := map[int64]int{}
	withVM := map[int64]bool{}
	for _, inst := range instances {
		occupied[inst.BackendID]++
		if inst.JobID != nil {
			withVM[*inst.JobID] = true
		}
	}
	p := &placementPass{
		routes:    sc.loadRoutes(ctx),
		ruleUsage: map[int64]map[int64]int{},
		repoSlots: map[int64]int{},
		profiles:  map[string]dbgen.Profile{},
		repos:     map[int64]dbgen.Repo{},
		now:       time.Now(),
	}
	for _, j := range holding {
		p.repoSlots[j.RepoID]++
		if j.BackendID == nil {
			continue
		}
		if !withVM[j.ID] {
			occupied[*j.BackendID]++
		}
		if j.RouteID != nil {
			if p.ruleUsage[*j.RouteID] == nil {
				p.ruleUsage[*j.RouteID] = map[int64]int{}
			}
			p.ruleUsage[*j.RouteID][*j.BackendID]++
		}
	}
	// Sessions before backends: one attached in between is then missing
	// from p.sessions, never matched without its snapshot.
	p.sessions = sc.loadSessions(ctx, q)
	p.backends = sc.loadBackendSnapshots(ctx, occupied)
	if rows, err := q.ListProfiles(ctx); err == nil {
		for _, pr := range rows {
			p.profiles[pr.Name] = pr
		}
	}
	if rows, err := q.ListRepos(ctx); err == nil {
		for _, r := range rows {
			p.repos[r.ID] = r
		}
	}
	p.providers = map[int64]string{}
	if rows, err := q.ListProviders(ctx); err == nil {
		for _, pr := range rows {
			p.providers[pr.ID] = pr.Name
		}
	}
	p.routed = map[int64]dbgen.Relay{}
	if rows, err := q.ListRelays(ctx); err == nil {
		for _, rel := range rows {
			p.routed[rel.GithubJobID] = rel
		}
	}
	if v, err := q.GetRouterState(ctx, "rr:direct"); err == nil {
		fmt.Sscanf(v, "%d", &p.cursor)
	}
	return p, nil
}

// parseStringList decodes a JSON string list column ("" and "[]" = empty).
func parseStringList(raw string) []string {
	var out []string
	if raw = strings.TrimSpace(raw); raw != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
