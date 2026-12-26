package srv

// Router: the pure rules-to-placement function (PRD §5). The scheduler
// feeds it a queued job, the ordered rules, and a snapshot of backend
// capacity/health; it returns where the job runs or why it waits.
// No I/O happens here — every case is table-tested in router_test.go.

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/backend/sshgift"
)

// routeRule is one ordered rule: the first match wins.
type routeRule struct {
	ID int64
	// Position is the rule's place in the list, as the Router page shows it.
	Position  int
	MatchRepo string // exact "owner/name", glob "owner/*", "" = any
	// MatchVisibility: "public", "private" or "" (any).
	MatchVisibility string
	// MatchProfile: a profile name or "" (any).
	MatchProfile string
	// Backends in preference order. Slots is a per-rule concurrency limit
	// on that backend (0 = the backend's own limit, PRD §5).
	Backends []routeBackend
	// OverflowWaitSeconds is how long a job waits for a busy preferred
	// backend before trying the next (PRD §5). Zero = overflow immediately.
	OverflowWaitSeconds int
	// Strategy is "ordered" (default) or "round_robin".
	Strategy string
	// Providers this rule may send relay jobs to; empty = every enabled provider.
	Providers []int64
}

type routeBackend struct {
	BackendID int64 `json:"backendId"`
	Slots     int   `json:"slots"`
}

// backendSnapshot is the scheduler's view of a backend at decision time.
type backendSnapshot struct {
	ID      int64
	Name    string
	Kind    string // "exedev" | "sshgift" | "agent" | "session"
	Arch    string // "arm64" | "amd64" | "either"
	Enabled bool
	// Unhealthy: an agent not seen recently, or a backend that failed to
	// provision three times in a row (PRD §5 health).
	Unhealthy bool
	// FreeSlots is the backend's live-instance count subtracted from its
	// slot limit (instances table is the authority).
	FreeSlots int
	// PublicOK is false when this backend may not take public-repo jobs
	// (agent backends, unless the repo opts in — SEC-1).
	PublicOK bool
	// SpendOK is false when the exe.dev monthly spend cap is reached.
	SpendOK bool
}

// jobForRoute is what the router knows about a queued job.
type jobForRoute struct {
	RepoFullName string
	Visibility   string // "public" | "private"
	Profile      string
	ProfileArch  string // "arm64" | "amd64" | "either"
	// ProfileMaxMinutes is the effective job ceiling in minutes (from the
	// profile and sandboxed-fork cap). ssh.gift backends require <= 10m so
	// jobs always finish before ssh.gift's hard 15-minute VM lifetime.
	ProfileMaxMinutes int
	// Event is the GitHub workflow event (push, pull_request, release, …).
	Event string
	// RepoAllowedOnHost: the repo's explicit per-repo switch (SEC-1).
	RepoAllowedOnHost bool
	// RepoAllowedOnSSHGift: explicit per-repo opt-in for third-party
	// ephemeral ssh.gift runners (public, secret-free repos only).
	RepoAllowedOnSSHGift bool
	// SandboxedFork: a fork PR in a repo whose fork policy is "sandbox"
	// (PRD §7): it runs on exe.dev only, whatever the repo's host switch.
	SandboxedFork bool
	// ForkLocked: the repo has run fork PR jobs and does not trust them
	// (fork policy not "allow"). GitHub gives a job to any runner with the
	// labels it asks for, and a fork's author writes runs-on, so a fork
	// job could take a host runner started for any job of this repo: none
	// of its jobs may use a host (trust.go forkLocked).
	ForkLocked bool
}

// sshgiftBlockedEvent: workflow events that run in a privileged base-repo
// context with repository secrets or release/deploy credentials (or empty,
// meaning the event has not been verified yet — fail closed).
func sshgiftBlockedEvent(event string) bool {
	switch strings.ToLower(strings.TrimSpace(event)) {
	case "", "pull_request_target", "release", "deployment", "deployment_status":
		return true
	default:
		return false
	}
}

// sshgiftBlockReason returns "" when a job satisfies all non-negotiable
// security and timeout invariants for an ssh.gift backend, or explains why
// it is blocked.
func sshgiftBlockReason(job jobForRoute, backendName string) string {
	if job.Visibility != "public" {
		return backendName + " only accepts public repositories (private code and credentials never leave your hosts)"
	}
	if !job.RepoAllowedOnSSHGift {
		return backendName + " requires explicit per-repo opt-in (enable on Repositories only for secret-free repos)"
	}
	if sshgiftBlockedEvent(job.Event) {
		if strings.TrimSpace(job.Event) == "" {
			return backendName + " requires a verified workflow event"
		}
		return fmt.Sprintf("%s refuses %s events (may carry repository secrets)", backendName, job.Event)
	}
	if job.ProfileMaxMinutes <= 0 || job.ProfileMaxMinutes > sshgift.DefaultMaxJobMinutes {
		return fmt.Sprintf("%s only accepts jobs with a <=%dm ceiling (ssh.gift VMs expire at 15m)", backendName, sshgift.DefaultMaxJobMinutes)
	}
	return ""
}

// hostAllowed: may this job run on an agent (host) backend? Private repos
// may; public repos only with the per-repo switch (SEC-1); a sandboxed
// fork PR never may, nor any job of a repo that runs untrusted fork PRs
// (PRD §7).
func (j jobForRoute) hostAllowed() bool {
	if j.SandboxedFork || j.ForkLocked {
		return false
	}
	return j.Visibility != "public" || j.RepoAllowedOnHost
}

// routeDecision tells the scheduler what to do with a job.
type routeDecision struct {
	// BackendID is set when Chosen.
	BackendID int64
	// RuleID is the rule that matched (for per-rule slot accounting).
	RuleID int64
	// Chosen: place on BackendID now. Wait: hold and re-evaluate later.
	// NoRoute: no rule matched — waiting is config, not load.
	Chosen  bool
	Wait    bool
	NoRoute bool
	// Reason is the human explanation shown on the Jobs page
	// ("Mac mini full, overflow in 40s"; PRD §3).
	Reason string
}

// routeInput bundles what route() needs; ruleUsage maps ruleID → backendID
// → live instances that rule placed (for per-rule slot limits). The
// JSON-facing twin (decoded request bodies) lives in api_v1_handlers.go.
type routeInput struct {
	Job          jobForRoute
	Rules        []routeRule
	Backends     map[int64]backendSnapshot
	RuleUsage    map[int64]map[int64]int
	Now          time.Time
	WaitingSince time.Time // when the job first became waiting (zero = now)
	Cursor       int       // round-robin cursor (ignored for ordered rules)
}

// route picks where a job runs. Rules are in order; the first rule whose
// match fields fit the job is used. Within it, backends are tried in order:
// a healthy backend with a free slot is chosen. The first backend in the
// rule that is merely busy holds the job until the rule's overflow wait
// elapses, after which later backends are considered.
func route(in routeInput) routeDecision {
	rule := matchRule(in.Job, in.Rules)
	if rule == nil {
		return routeDecision{NoRoute: true, Wait: true, Reason: "no routing rule matches this repository — add one on the Router page"}
	}

	waitingSince := in.WaitingSince
	if waitingSince.IsZero() {
		waitingSince = in.Now
	}
	overflowAt := waitingSince.Add(time.Duration(rule.OverflowWaitSeconds) * time.Second)

	if rule.Strategy == "round_robin" {
		return routeRoundRobin(in, rule)
	}

	var firstBusy *routeBackend
	var firstBusyName string
	for i := range rule.Backends {
		rb := rule.Backends[i]
		b, ok := in.Backends[rb.BackendID]
		if !ok || !eligible(in.Job, b) {
			continue
		}
		if freeForRule(rule, rb, b, in.RuleUsage) > 0 {
			if firstBusy != nil && rule.OverflowWaitSeconds > 0 && in.Now.Before(overflowAt) {
				// A later backend is free, but the preferred one is only
				// busy: honor the rule's overflow wait (PRD §5).
				continue
			}
			return routeDecision{Chosen: true, BackendID: b.ID, RuleID: rule.ID}
		}
		if firstBusy == nil {
			rbCopy := rb
			firstBusy = &rbCopy
			firstBusyName = b.Name
		}
	}

	if firstBusy != nil && rule.OverflowWaitSeconds > 0 && in.Now.Before(overflowAt) {
		remaining := overflowAt.Sub(in.Now).Round(time.Second)
		return routeDecision{
			Wait:   true,
			Reason: fmt.Sprintf("%s full, overflow to the next host in %s", firstBusyName, remaining),
		}
	}

	// Every eligible backend is busy or capped (and the overflow wait, if
	// any, has elapsed): hold with a reason naming why.
	return routeDecision{Wait: true, Reason: blockedRuleReason(rule, in.Job, in.Backends)}
}

// routeRoundRobin picks the next eligible host with a free slot, starting
// at Cursor (the caller persists the advance). Busy hosts are skipped
// rather than waited on: the next job tries the following host.
func routeRoundRobin(in routeInput, rule *routeRule) routeDecision {
	var eligibleIDs []int64
	for _, rb := range rule.Backends {
		b, ok := in.Backends[rb.BackendID]
		if !ok || !eligible(in.Job, b) {
			continue
		}
		if freeForRule(rule, rb, b, in.RuleUsage) > 0 {
			eligibleIDs = append(eligibleIDs, b.ID)
		}
	}
	if len(eligibleIDs) == 0 {
		return routeDecision{Wait: true, Reason: blockedRuleReason(rule, in.Job, in.Backends)}
	}
	i := in.Cursor % len(eligibleIDs)
	if i < 0 {
		i = 0
	}
	return routeDecision{Chosen: true, BackendID: eligibleIDs[i], RuleID: rule.ID}
}

// freeForRule: the slots usable through this rule — the backend's free
// slots, capped by the rule's per-backend limit minus what this rule
// already placed there.
func freeForRule(rule *routeRule, rb routeBackend, b backendSnapshot, usage map[int64]map[int64]int) int {
	free := b.FreeSlots
	if rb.Slots > 0 {
		ruleFree := rb.Slots - usage[rule.ID][rb.BackendID]
		if ruleFree < free {
			free = ruleFree
		}
	}
	return free
}

func matchRule(job jobForRoute, rules []routeRule) *routeRule {
	for i := range rules {
		r := &rules[i]
		if !repoMatches(r.MatchRepo, job.RepoFullName) {
			continue
		}
		if r.MatchVisibility != "" && r.MatchVisibility != job.Visibility {
			continue
		}
		if r.MatchProfile != "" && r.MatchProfile != job.Profile {
			continue
		}
		return r
	}
	return nil
}

// repoMatches: "" matches any repository; "owner/name" matches exactly;
// "owner/*" is a glob (a `*` matches within one path segment, as in
// GitHub's own repo filters).
func repoMatches(match, fullName string) bool {
	if match == "" {
		return true
	}
	ok, err := filepath.Match(match, fullName)
	return err == nil && ok
}

// eligible: enabled, healthy, architecture-compatible, and allowed for
// this job's trust level (see jobForRoute.hostAllowed and sshgiftBlockReason).
// A cloud session is never a rule's to give away (sessions.go).
func eligible(job jobForRoute, b backendSnapshot) bool {
	if b.Kind == kindSession || !b.Enabled || b.Unhealthy || !b.SpendOK || !archOK(job.ProfileArch, b.Arch) {
		return false
	}
	if b.Kind == "sshgift" {
		return sshgiftBlockReason(job, b.Name) == ""
	}
	return b.PublicOK || job.hostAllowed()
}

// archOK: a profile of "either" runs anywhere; a backend of "either"
// provides both. Otherwise the profile's arch must be the backend's.
func archOK(profileArch, backendArch string) bool {
	return profileArch == "either" || backendArch == "either" || profileArch == backendArch
}

// blockedRuleReason explains why a matched rule can place the job nowhere.
func blockedRuleReason(rule *routeRule, job jobForRoute, backends map[int64]backendSnapshot) string {
	var reasons []string
	for _, rb := range rule.Backends {
		b, ok := backends[rb.BackendID]
		if !ok {
			reasons = append(reasons, fmt.Sprintf("host %d not found", rb.BackendID))
			continue
		}
		switch {
		case b.Kind == "sshgift" && sshgiftBlockReason(job, b.Name) != "":
			reasons = append(reasons, sshgiftBlockReason(job, b.Name))
		case !b.PublicOK && !job.hostAllowed():
			// The specific policy reason comes first: it holds whether
			// the backend is up or not (SEC-1, PRD §7).
			if job.SandboxedFork {
				reasons = append(reasons, b.Name+" does not take fork PRs (fork policy: sandbox, exe.dev only)")
			} else if job.ForkLocked {
				reasons = append(reasons, b.Name+" does not take this repo's jobs: it runs fork PRs (set its fork policy to allow to use the host)")
			} else {
				reasons = append(reasons, b.Name+" does not take public-repo jobs (per-repo switch off)")
			}
		case !b.Enabled:
			reasons = append(reasons, b.Name+" is disabled")
		case b.Unhealthy:
			reasons = append(reasons, b.Name+" is offline or failing")
		case !b.SpendOK:
			reasons = append(reasons, b.Name+" hit its spend cap")
		case !archOK(job.ProfileArch, b.Arch):
			reasons = append(reasons, fmt.Sprintf("%s cannot run %s jobs", b.Name, job.ProfileArch))
		default:
			reasons = append(reasons, b.Name+" is full")
		}
	}
	if len(reasons) == 0 {
		return "rule matched but lists no hosts"
	}
	return strings.Join(reasons, "; ")
}

// parseRouteBackends decodes a route row's backends_json.
func parseRouteBackends(raw string) []routeBackend {
	var out []routeBackend
	if raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

// hostRouteWarning: for a repo whose jobs may run on a host (agent
// backend), why no routing rule would ever send them there; "" when at
// least one of its profiles reaches a rule that lists a host. The repo's
// host switch alone does not move it: the first matching rule decides, so
// a rule such as "public → exe.dev only" above the Mac rule wins.
// profiles are the profile names its jobs may use; hosts the agent
// backends' IDs.
func hostRouteWarning(fullName, visibility string, profiles []string, rules []routeRule, hosts map[int64]bool) string {
	if len(profiles) == 0 {
		profiles = []string{""}
	}
	var blocking []int
	for _, p := range profiles {
		rule := matchRule(jobForRoute{RepoFullName: fullName, Visibility: visibility, Profile: p}, rules)
		if rule == nil {
			continue
		}
		for _, rb := range rule.Backends {
			if hosts[rb.BackendID] {
				return ""
			}
		}
		if !slices.Contains(blocking, rule.Position) {
			blocking = append(blocking, rule.Position)
		}
	}
	if len(blocking) == 0 {
		return "no Router rule matches this repo, so its jobs never run"
	}
	slices.Sort(blocking)
	names := make([]string, len(blocking))
	for i, pos := range blocking {
		names[i] = fmt.Sprintf("%d", pos)
	}
	which := "rule " + names[0] + " matches first and has"
	if len(names) > 1 {
		which = "rules " + strings.Join(names, ", ") + " match first and have"
	}
	return fmt.Sprintf("Router %s no Mac: add a rule for %s above it", which, fullName)
}
