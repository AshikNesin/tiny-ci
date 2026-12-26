package srv

import (
	"strings"
	"testing"
	"time"
)

func snap(id int64, name, kind, arch string, free int, enabled, publicOK, spendOK, healthy bool) backendSnapshot {
	return backendSnapshot{
		ID: id, Name: name, Kind: kind, Arch: arch, Enabled: enabled,
		FreeSlots: free, PublicOK: publicOK, SpendOK: spendOK, Unhealthy: !healthy,
	}
}

var baseNow = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// The router's contract (PRD §5): first matching rule wins, ordered
// backends, overflow wait, architecture compatibility, and the public-repo
// placement rule (SEC-1).
func TestRouteBasics(t *testing.T) {
	rules := []routeRule{
		{ID: 1, MatchVisibility: "public", Backends: []routeBackend{{BackendID: 10}}},
		{ID: 2, MatchRepo: "acme/widget", Backends: []routeBackend{{BackendID: 20}, {BackendID: 10}}},
		{ID: 3, MatchVisibility: "private", Backends: []routeBackend{{BackendID: 20}, {BackendID: 10}}, OverflowWaitSeconds: 60},
	}
	backends := map[int64]backendSnapshot{
		10: snap(10, "exe.dev", "exedev", "either", 4, true, true, true, true),
		20: snap(20, "Mac mini", "agent", "arm64", 3, true, false, true, true),
	}

	tests := []struct {
		name       string
		job        jobForRoute
		wantChosen int64
		wantReason string
	}{
		{
			name:       "public repo goes to exe.dev only",
			job:        jobForRoute{RepoFullName: "acme/anything", Visibility: "public", Profile: "default", ProfileArch: "either"},
			wantChosen: 10,
		},
		{
			name:       "exact repo match beats later rules",
			job:        jobForRoute{RepoFullName: "acme/widget", Visibility: "private", Profile: "default", ProfileArch: "arm64"},
			wantChosen: 20,
		},
		{
			name:       "private repo without special rule: Mac first",
			job:        jobForRoute{RepoFullName: "acme/other", Visibility: "private", Profile: "default", ProfileArch: "either"},
			wantChosen: 20,
		},
		{
			name:       "amd64 profile cannot use the arm64 Mac",
			job:        jobForRoute{RepoFullName: "acme/other", Visibility: "private", Profile: "default", ProfileArch: "amd64"},
			wantChosen: 10,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := route(routeInput{Job: tt.job, Rules: rules, Backends: backends, Now: baseNow})
			if tt.wantChosen != 0 {
				if !d.Chosen || d.BackendID != tt.wantChosen {
					t.Fatalf("want backend %d, got %+v", tt.wantChosen, d)
				}
				return
			}
			if d.Chosen {
				t.Fatalf("expected no choice, got backend %d", d.BackendID)
			}
			if tt.wantReason != "" && !strings.Contains(d.Reason, tt.wantReason) {
				t.Fatalf("reason %q does not contain %q", d.Reason, tt.wantReason)
			}
		})
	}
}

func TestRouteRoundRobin(t *testing.T) {
	rules := []routeRule{{
		ID: 1, Strategy: "round_robin",
		Backends: []routeBackend{{BackendID: 10}, {BackendID: 20}},
	}}
	backends := map[int64]backendSnapshot{
		10: snap(10, "exe.dev", "exedev", "either", 4, true, true, true, true),
		20: snap(20, "Mac mini", "agent", "arm64", 3, true, true, true, true),
	}
	job := jobForRoute{RepoFullName: "acme/widget", Visibility: "private", Profile: "default", ProfileArch: "either", RepoAllowedOnHost: true}
	d0 := route(routeInput{Job: job, Rules: rules, Backends: backends, Now: baseNow, Cursor: 0})
	d1 := route(routeInput{Job: job, Rules: rules, Backends: backends, Now: baseNow, Cursor: 1})
	if !d0.Chosen || !d1.Chosen || d0.BackendID == d1.BackendID {
		t.Fatalf("round-robin should alternate, got %d then %d", d0.BackendID, d1.BackendID)
	}
}

// A busy preferred backend holds the job until the rule's overflow wait
// elapses, then the next backend is used (PRD §5).
func TestRouteOverflowWait(t *testing.T) {
	rules := []routeRule{{
		ID: 1, MatchVisibility: "private",
		Backends:            []routeBackend{{BackendID: 20}, {BackendID: 10}},
		OverflowWaitSeconds: 60,
	}}
	busy := map[int64]backendSnapshot{
		10: snap(10, "exe.dev", "exedev", "either", 4, true, true, true, true),
		20: snap(20, "Mac mini", "agent", "arm64", 0, true, false, true, true),
	}
	job := jobForRoute{RepoFullName: "acme/other", Visibility: "private", Profile: "default", ProfileArch: "either"}
	waitingSince := baseNow

	// Just queued: hold for the Mac, with a countdown reason.
	d := route(routeInput{Job: job, Rules: rules, Backends: busy, Now: baseNow.Add(10 * time.Second), WaitingSince: waitingSince})
	if d.Chosen || d.BackendID != 0 {
		t.Fatalf("expected a wait, got chosen=%d", d.BackendID)
	}
	if !strings.Contains(d.Reason, "Mac mini full") || !strings.Contains(d.Reason, "overflow") {
		t.Fatalf("overflow reason missing: %q", d.Reason)
	}
	// The countdown is measured from the input clock, not the wall clock.
	if !strings.Contains(d.Reason, "in 50s") {
		t.Fatalf("countdown should be 50s: %q", d.Reason)
	}

	// After the wait: overflow to exe.dev.
	d = route(routeInput{Job: job, Rules: rules, Backends: busy, Now: baseNow.Add(61 * time.Second), WaitingSince: waitingSince})
	if !d.Chosen || d.BackendID != 10 {
		t.Fatalf("expected overflow to exe.dev, got %+v", d)
	}
}

// Public repos never reach agent backends without the repo's explicit
// switch (SEC-1), and disabled/unhealthy/spend-capped backends are skipped.
func TestRouteEligibility(t *testing.T) {
	rule := routeRule{ID: 1, Backends: []routeBackend{{BackendID: 20}, {BackendID: 30}}}
	job := jobForRoute{RepoFullName: "acme/pub", Visibility: "public", Profile: "default", ProfileArch: "either"}

	t.Run("public job with agent backends only waits", func(t *testing.T) {
		d := route(routeInput{
			Job: job, Rules: []routeRule{rule},
			Backends: map[int64]backendSnapshot{
				20: snap(20, "Mac mini", "agent", "arm64", 3, true, false, true, true),
				30: snap(30, "Mac 2", "agent", "arm64", 3, true, false, true, true),
			},
			Now: baseNow,
		})
		if d.Chosen {
			t.Fatal("public job must not land on an agent backend")
		}
		if !strings.Contains(d.Reason, "does not take public-repo jobs") {
			t.Fatalf("reason: %q", d.Reason)
		}
	})

	t.Run("repo switch allows the Mac", func(t *testing.T) {
		job := job
		job.RepoAllowedOnHost = true
		d := route(routeInput{
			Job: job, Rules: []routeRule{rule},
			Backends: map[int64]backendSnapshot{
				20: snap(20, "Mac mini", "agent", "arm64", 3, true, false, true, true),
			},
			Now: baseNow,
		})
		if !d.Chosen || d.BackendID != 20 {
			t.Fatalf("repo opt-in must allow the Mac: %+v", d)
		}
	})

	// PRD §7: a fork PR under the sandbox policy runs on exe.dev only —
	// in a private repo, and even when a public repo allows the Mac.
	for _, tc := range []struct {
		name        string
		visibility  string
		allowOnHost bool
	}{
		{"sandboxed fork in a private repo skips the Mac", "private", false},
		{"sandboxed fork ignores the public repo's host switch", "public", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := jobForRoute{
				RepoFullName: "acme/x", Visibility: tc.visibility, Profile: "default", ProfileArch: "either",
				RepoAllowedOnHost: tc.allowOnHost, SandboxedFork: true,
			}
			macOnly := map[int64]backendSnapshot{20: snap(20, "Mac mini", "agent", "arm64", 3, true, false, true, true)}
			d := route(routeInput{Job: job, Rules: []routeRule{rule}, Backends: macOnly, Now: baseNow})
			if d.Chosen {
				t.Fatal("a sandboxed fork PR must not land on an agent backend")
			}
			if !strings.Contains(d.Reason, "does not take fork PRs") {
				t.Fatalf("reason: %q", d.Reason)
			}
			withExe := map[int64]backendSnapshot{
				20: macOnly[20],
				30: snap(30, "exe.dev", "exedev", "either", 3, true, true, true, true),
			}
			d = route(routeInput{Job: job, Rules: []routeRule{rule}, Backends: withExe, Now: baseNow})
			if !d.Chosen || d.BackendID != 30 {
				t.Fatalf("a sandboxed fork PR goes to exe.dev: %+v", d)
			}
		})
	}

	// PRD §7: once a repo has run fork PRs it does not trust, none of its
	// jobs use a host (labels cannot keep a fork job off a host runner).
	t.Run("fork-locked repo keeps every job off the Mac", func(t *testing.T) {
		job := jobForRoute{
			RepoFullName: "acme/x", Visibility: "private", Profile: "default", ProfileArch: "either",
			ForkLocked: true,
		}
		macOnly := map[int64]backendSnapshot{20: snap(20, "Mac mini", "agent", "arm64", 3, true, false, true, true)}
		d := route(routeInput{Job: job, Rules: []routeRule{rule}, Backends: macOnly, Now: baseNow})
		if d.Chosen {
			t.Fatal("a fork-locked repo's job must not land on an agent backend")
		}
		if !strings.Contains(d.Reason, "it runs fork PRs") {
			t.Fatalf("reason: %q", d.Reason)
		}
		withExe := map[int64]backendSnapshot{
			20: macOnly[20],
			30: snap(30, "exe.dev", "exedev", "either", 3, true, true, true, true),
		}
		d = route(routeInput{Job: job, Rules: []routeRule{rule}, Backends: withExe, Now: baseNow})
		if !d.Chosen || d.BackendID != 30 {
			t.Fatalf("a fork-locked repo's job goes to exe.dev: %+v", d)
		}
		job.RepoAllowedOnHost, job.Visibility = true, "public"
		if d := route(routeInput{Job: job, Rules: []routeRule{rule}, Backends: macOnly, Now: baseNow}); d.Chosen {
			t.Fatal("the public repo's host switch must not override the fork lock")
		}
	})

	t.Run("disabled, unhealthy and spent backends are skipped", func(t *testing.T) {
		d := route(routeInput{
			Job: job, Rules: []routeRule{{ID: 1, Backends: []routeBackend{{BackendID: 20}, {BackendID: 30}, {BackendID: 40}}}},
			Backends: map[int64]backendSnapshot{
				20: snap(20, "off", "exedev", "either", 3, false, true, true, true),
				30: snap(30, "broken", "exedev", "either", 3, true, true, true, false),
				40: snap(40, "spent", "exedev", "either", 3, true, true, false, true),
			},
			Now: baseNow,
		})
		if d.Chosen {
			t.Fatal("no backend is eligible; the job must wait")
		}
	})
}

// Per-rule slot limits: a rule may reserve fewer slots than the backend
// has (PRD §5 "each with a concurrency limit").
func TestRoutePerRuleSlots(t *testing.T) {
	rules := []routeRule{{ID: 7, Backends: []routeBackend{{BackendID: 10, Slots: 1}}}}
	backends := map[int64]backendSnapshot{10: snap(10, "exe.dev", "exedev", "either", 8, true, true, true, true)}
	job := jobForRoute{RepoFullName: "acme/x", Visibility: "private", Profile: "default", ProfileArch: "either"}

	// Nothing placed through rule 7 yet: the backend's 8 slots are usable.
	if d := route(routeInput{Job: job, Rules: rules, Backends: backends, Now: baseNow}); !d.Chosen {
		t.Fatal("expected a choice with a free rule limit")
	}
	// One job already placed through this rule: the rule limit (1) is hit
	// even though the backend has 7 slots free.
	usage := map[int64]map[int64]int{7: {10: 1}}
	if d := route(routeInput{Job: job, Rules: rules, Backends: backends, RuleUsage: usage, Now: baseNow}); d.Chosen {
		t.Fatal("per-rule slot limit must cap placement")
	}
}

// A rule that lists a missing backend says so.
func TestRouteMissingBackend(t *testing.T) {
	d := route(routeInput{
		Job:   jobForRoute{RepoFullName: "acme/x", Visibility: "private", Profile: "default", ProfileArch: "either"},
		Rules: []routeRule{{ID: 9, Backends: []routeBackend{{BackendID: 77}}}},
		Now:   baseNow,
	})
	if d.Chosen {
		t.Fatal("must wait, not choose")
	}
	if !strings.Contains(d.Reason, "host 77 not found") {
		t.Fatalf("reason: %q", d.Reason)
	}
}

// Glob matching: "owner/*" covers the owner's repos; "owner/name" is
// exact; "" matches everything.
func TestRepoMatches(t *testing.T) {
	cases := []struct {
		match, full string
		want        bool
	}{
		{"", "anything/at/all", true},
		{"acme/*", "acme/widget", true},
		{"acme/*", "acme/deep/nested", false}, // * does not cross /
		{"acme/widget", "acme/widget", true},
		{"acme/widget", "acme/widgets", false},
		{"other/*", "acme/widget", false},
	}
	for _, c := range cases {
		if got := repoMatches(c.match, c.full); got != c.want {
			t.Errorf("repoMatches(%q, %q) = %v, want %v", c.match, c.full, got, c.want)
		}
	}
}

// A repo whose host switch is on still needs a rule that reaches a host:
// the first matching rule decides, whatever the switch says.
func TestHostRouteWarning(t *testing.T) {
	const mac, exe = 1, 2
	hosts := map[int64]bool{mac: true}
	publicToExe := routeRule{ID: 10, Position: 1, MatchVisibility: "public", Backends: []routeBackend{{BackendID: exe}}}
	anyToMac := routeRule{ID: 11, Position: 2, Backends: []routeBackend{{BackendID: mac}, {BackendID: exe}}}
	repoToMac := routeRule{ID: 12, Position: 0, MatchRepo: "acme/site", Backends: []routeBackend{{BackendID: mac}}}
	largeToExe := routeRule{ID: 13, Position: 0, MatchProfile: "large", Backends: []routeBackend{{BackendID: exe}}}

	cases := []struct {
		name     string
		repo     string
		vis      string
		profiles []string
		rules    []routeRule
		want     string // substring; "" = no warning
	}{
		{"public rule shadows the Mac rule", "acme/other", "public", []string{"default"}, []routeRule{publicToExe, anyToMac}, "Router rule 1 matches first"},
		{"repo rule above the public rule", "acme/site", "public", []string{"default"}, []routeRule{repoToMac, publicToExe, anyToMac}, ""},
		{"private repo reaches the Mac", "acme/other", "private", []string{"default"}, []routeRule{publicToExe, anyToMac}, ""},
		{"one profile is enough", "acme/other", "private", []string{"default", "large"}, []routeRule{largeToExe, anyToMac}, ""},
		{"every profile blocked", "acme/other", "private", []string{"large"}, []routeRule{largeToExe, anyToMac}, "Router rule 0 matches first"},
		{"no rule matches", "acme/other", "public", nil, []routeRule{repoToMac}, "no Router rule matches"},
		{"no profiles defined", "acme/other", "public", nil, []routeRule{publicToExe}, "Router rule 1 matches first"},
	}
	for _, c := range cases {
		got := hostRouteWarning(c.repo, c.vis, c.profiles, c.rules, hosts)
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
