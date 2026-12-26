package srv

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ci/backend/fake"
	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// TestRouteSSHGiftSecurityAndTimeout verifies every non-negotiable security
// and timeout gate for ssh.gift backends in both ordered and round-robin rules.
func TestRouteSSHGiftSecurityAndTimeout(t *testing.T) {
	giftOnly := []routeRule{{ID: 1, Backends: []routeBackend{{BackendID: 50}}}}
	giftThenExe := []routeRule{{ID: 1, Backends: []routeBackend{{BackendID: 50}, {BackendID: 10}}}}
	roundRobin := []routeRule{{ID: 1, Strategy: "round_robin", Backends: []routeBackend{{BackendID: 50}, {BackendID: 10}}}}

	backends := map[int64]backendSnapshot{
		50: snap(50, "ssh.gift", "sshgift", "amd64", 4, true, true, true, true),
		10: snap(10, "exe.dev", "exedev", "either", 4, true, true, true, true),
	}

	okJob := jobForRoute{
		RepoFullName:         "acme/oss",
		Visibility:           "public",
		Profile:              "fast",
		ProfileArch:          "amd64",
		ProfileMaxMinutes:    10,
		Event:                "pull_request",
		RepoAllowedOnSSHGift: true,
	}

	t.Run("public opted-in <=10m amd64 job routes to ssh.gift", func(t *testing.T) {
		d := route(routeInput{Job: okJob, Rules: giftThenExe, Backends: backends, Now: baseNow})
		if !d.Chosen || d.BackendID != 50 {
			t.Fatalf("expected ssh.gift (50), got %+v", d)
		}
	})

	blockedCases := []struct {
		name       string
		mut        func(*jobForRoute)
		wantReason string
	}{
		{
			name:       "private repo blocked even if opt-in flag somehow true",
			mut:        func(j *jobForRoute) { j.Visibility = "private" },
			wantReason: "only accepts public repositories",
		},
		{
			name:       "public repo without explicit opt-in blocked",
			mut:        func(j *jobForRoute) { j.RepoAllowedOnSSHGift = false },
			wantReason: "explicit per-repo opt-in",
		},
		{
			name:       "pull_request_target blocked (privileged base context)",
			mut:        func(j *jobForRoute) { j.Event = "pull_request_target" },
			wantReason: "refuses pull_request_target",
		},
		{
			name:       "release event blocked (signing/publish secrets)",
			mut:        func(j *jobForRoute) { j.Event = "release" },
			wantReason: "refuses release",
		},
		{
			name:       "deployment event blocked",
			mut:        func(j *jobForRoute) { j.Event = "deployment" },
			wantReason: "refuses deployment",
		},
		{
			name:       "unverified empty event blocked (fail closed)",
			mut:        func(j *jobForRoute) { j.Event = "" },
			wantReason: "verified workflow event",
		},
		{
			name:       "profile >10m blocked (15m VM cliff)",
			mut:        func(j *jobForRoute) { j.ProfileMaxMinutes = 11 },
			wantReason: "<=10m ceiling",
		},
		{
			name:       "default 60m profile blocked",
			mut:        func(j *jobForRoute) { j.ProfileMaxMinutes = 60 },
			wantReason: "<=10m ceiling",
		},
		{
			name:       "unset timeout (0m) blocked",
			mut:        func(j *jobForRoute) { j.ProfileMaxMinutes = 0 },
			wantReason: "<=10m ceiling",
		},
		{
			name:       "arm64 profile blocked",
			mut:        func(j *jobForRoute) { j.ProfileArch = "arm64" },
			wantReason: "cannot run arm64",
		},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			j := okJob
			tc.mut(&j)

			// ssh.gift-only rule must wait with a clear explanation.
			d := route(routeInput{Job: j, Rules: giftOnly, Backends: backends, Now: baseNow})
			if d.Chosen {
				t.Fatalf("blocked job must NOT land on ssh.gift: %+v", d)
			}
			if !strings.Contains(d.Reason, tc.wantReason) {
				t.Fatalf("reason %q does not contain %q", d.Reason, tc.wantReason)
			}

			// Ordered fallback rule overflows immediately to exe.dev (10).
			d2 := route(routeInput{Job: j, Rules: giftThenExe, Backends: backends, Now: baseNow})
			if !d2.Chosen || d2.BackendID != 10 {
				t.Fatalf("expected fallback to exe.dev (10), got %+v", d2)
			}

			// Round-robin rule (PR #13) also skips ssh.gift and picks exe.dev (10).
			d3 := route(routeInput{Job: j, Rules: roundRobin, Backends: backends, Now: baseNow, Cursor: 0})
			if !d3.Chosen || d3.BackendID != 10 {
				t.Fatalf("round-robin must skip ssh.gift and pick exe.dev (10), got %+v", d3)
			}
		})
	}
}

// TestAPISSHGiftCreateAndRepoOptInGuard verifies that:
//   - Creating an sshgift backend requires no token, forces arch=amd64, spendCap=0.
//   - Enabling allowSshgift on a private repo is rejected with HTTP 400.
//   - Enabling allowSshgift on a public repo succeeds.
func TestAPISSHGiftCreateAndRepoOptInGuard(t *testing.T) {
	env, cli := newAuthEnv(t)
	ctx := context.Background()
	q := dbgen.New(env.DB)

	// 1. Create an sshgift backend via API (attempting to sneak arm64 + token).
	w := cli.do(http.MethodPost, "/api/v1/backends", map[string]any{
		"name":          "ssh-gift-fast",
		"kind":          "sshgift",
		"slots":         3,
		"arch":          "arm64",
		"spendCapCents": 5000,
		"token":         "should-be-ignored",
	}, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("create sshgift backend: HTTP %d: %s", w.Code, w.Body.String())
	}
	bRow, err := q.GetBackendByName(ctx, "ssh-gift-fast")
	if err != nil {
		t.Fatal(err)
	}
	if bRow.Kind != "sshgift" || bRow.Arch != "amd64" || bRow.SpendCapCents != 0 || bRow.SealedToken != nil {
		t.Fatalf("unexpected backend row: %+v", bRow)
	}

	// 2. Seed one private and one public repo.
	privRepo := env.seedRepo("acme/secret", "private", "refuse", "main")
	pubRepo := env.seedRepo("acme/oss", "public", "sandbox", "main")

	// 3. Private repo MUST be rejected when trying to enable allowSshgift.
	wPriv := cli.do(http.MethodPatch, "/api/v1/repos/"+strconv.FormatInt(privRepo.ID, 10), map[string]any{
		"allowSshgift": true,
	}, nil)
	if wPriv.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 enabling ssh.gift on private repo, got %d: %s", wPriv.Code, wPriv.Body.String())
	}
	privRow, _ := q.GetRepo(ctx, privRepo.ID)
	if privRow.AllowSshgift != 0 {
		t.Fatal("private repo must keep allow_sshgift=0")
	}

	// 4. Public repo opt-in succeeds.
	wPub := cli.do(http.MethodPatch, "/api/v1/repos/"+strconv.FormatInt(pubRepo.ID, 10), map[string]any{
		"allowSshgift": true,
	}, nil)
	if wPub.Code != http.StatusOK {
		t.Fatalf("expected 200 enabling ssh.gift on public repo, got %d: %s", wPub.Code, wPub.Body.String())
	}
	pubRow, _ := q.GetRepo(ctx, pubRepo.ID)
	if pubRow.AllowSshgift != 1 {
		t.Fatal("public repo should have allow_sshgift=1")
	}
}

// TestProvisionBlocksPrivateRepoBeforeMintingJIT verifies defense-in-depth:
// if a repo flips to private (or revokes opt-in) between routing and
// provisioning on an sshgift backend, provision() refuses BEFORE calling
// GitHub's generate-jitconfig API — zero credentials minted, zero VMs created.
func TestProvisionBlocksPrivateRepoBeforeMintingJIT(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	q := dbgen.New(env.DB)

	res, err := q.CreateBackend(ctx, dbgen.CreateBackendParams{
		Kind: "sshgift", Name: "ssh-gift", Slots: 2, Arch: "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	backendID, _ := res.LastInsertId()
	fb := fake.New(fake.Options{RunSeconds: 1, Slots: 2})
	env.scheduler.backends.pin(backendID, fb)

	repo := env.seedRepo("acme/private-app", "private", "refuse", "main")
	repo.AllowSshgift = 1 // even if DB somehow had stale opt-in

	_, _ = q.UpsertProfile(ctx, dbgen.UpsertProfileParams{
		Name: "fast", Arch: "amd64", Cpu: 8, MemoryMb: 16384, DiskGb: 10, MaxJobMinutes: 10,
	})
	profile, _ := q.GetProfile(ctx, "fast")

	jRes, err := q.InsertJob(ctx, dbgen.InsertJobParams{
		GithubJobID: 9991, RepoID: repo.ID, FullName: repo.FullName, RunID: 1,
		JobName: "build", Labels: `["tiny-ci-fast"]`, Profile: "fast",
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID, _ := jRes.LastInsertId()
	_ = q.SetJobRunContext(ctx, dbgen.SetJobRunContextParams{
		Event: "push", HeadBranch: "main", ForkFullName: "", ID: jobID,
	})
	_, _ = env.DB.Exec("UPDATE jobs SET state = 'provisioning' WHERE id = ?", jobID)
	job, _ := q.GetJob(ctx, jobID)

	env.scheduler.mu.Lock()
	env.scheduler.provisioning[job.ID] = true
	env.scheduler.mu.Unlock()
	env.scheduler.provision(job, backendID, profile, repo)

	env.gh.mu.Lock()
	minted := len(env.gh.jitFor)
	env.gh.mu.Unlock()
	if minted != 0 {
		t.Fatalf("provision minted %d JIT credentials for a private repo on sshgift; want 0", minted)
	}
	if insts, _ := fb.List(ctx); len(insts) != 0 {
		t.Fatalf("provision booted %d VMs for a blocked job; want 0", len(insts))
	}
	after, _ := q.GetJob(ctx, job.ID)
	if !strings.Contains(after.Note, "only accepts public repositories") {
		t.Fatalf("expected clear security block note on job, got %q", after.Note)
	}
}

// TestPickRelayRespectsSSHGiftGates ensures PR #13's relay routing obeys all
// ssh.gift security and <=10m timeout gates.
func TestPickRelayRespectsSSHGiftGates(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	q := dbgen.New(env.DB)

	res, err := q.CreateBackend(ctx, dbgen.CreateBackendParams{
		Kind: "sshgift", Name: "ssh-gift", Slots: 2, Arch: "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	giftID, _ := res.LastInsertId()
	env.seedRoute("", "", "", []int64{giftID}, 0)
	repo := env.seedRepo("acme/oss", "public", "sandbox", "main")

	// Default profile is 60m (>10m): relay must NOT pick ssh.gift.
	repo.AllowSshgift = 1
	job := dbgen.Job{GithubJobID: 555, RepoID: repo.ID, FullName: repo.FullName, Event: "pull_request"}
	if pick, _ := env.scheduler.pickRelay(ctx, job, repo, relayNeed{OS: "linux", Arch: "x64"}); pick.Label != "" {
		t.Fatalf("relay picked ssh.gift when default profile >10m: %+v", pick)
	}

	// Lower default profile to 10m: opted-in public pull_request picks ssh.gift.
	_, _ = q.UpsertProfile(ctx, dbgen.UpsertProfileParams{
		Name: "default", Arch: "amd64", Cpu: 8, MemoryMb: 16384, DiskGb: 10, MaxJobMinutes: 10,
	})
	if pick, why := env.scheduler.pickRelay(ctx, job, repo, relayNeed{OS: "linux", Arch: "x64"}); pick.Kind != "backend" || pick.ID != giftID {
		t.Fatalf("expected relay to pick ssh.gift, got %+v (why=%q)", pick, why)
	}

	// Privileged release event MUST NOT pick ssh.gift even with <=10m profile.
	job.Event = "release"
	if pick, _ := env.scheduler.pickRelay(ctx, job, repo, relayNeed{OS: "linux", Arch: "x64"}); pick.Label != "" {
		t.Fatalf("relay picked ssh.gift for release event: %+v", pick)
	}

	// Private repo MUST NOT pick ssh.gift.
	job.Event = "push"
	repo.Visibility = "private"
	if pick, _ := env.scheduler.pickRelay(ctx, job, repo, relayNeed{OS: "linux", Arch: "x64"}); pick.Label != "" {
		t.Fatalf("relay picked ssh.gift for private repo: %+v", pick)
	}
}
