package srv

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

func TestNormalizeRepo(t *testing.T) {
	no, yes := false, true
	for _, tc := range []struct {
		name    string
		in      githubRepo
		wantVis string
	}{
		{"visibility wins", githubRepo{FullName: "a/b", Visibility: "PUBLIC", Private: &yes}, "public"},
		{"private flag when visibility is absent", githubRepo{FullName: "a/b", Private: &no}, "public"},
		{"private flag true", githubRepo{FullName: "a/b", Private: &yes}, "private"},
		{"nothing known: private", githubRepo{FullName: "a/b"}, "private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeRepo(tc.in)
			if got.Visibility != tc.wantVis || got.Owner != "a" || got.Name != "b" {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// PRD §7: a new private repo refuses fork PRs, a new public one sandboxes
// them, and a later resync never overwrites the admin's choice.
func TestUpsertRepoForkPolicy(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	q := dbgen.New(env.DB)
	if _, err := q.UpsertInstallation(ctx, dbgen.UpsertInstallationParams{ID: 1, AccountLogin: "acme", AccountType: "Organization"}); err != nil {
		t.Fatal(err)
	}
	upsert := func(id int64, vis string) {
		if err := upsertRepo(ctx, q, 1, githubRepo{ID: id, FullName: fmt.Sprintf("acme/r%d", id), Visibility: vis}); err != nil {
			t.Fatal(err)
		}
	}
	policy := func(id int64) string {
		r, err := q.GetRepo(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return r.ForkPolicy
	}
	upsert(1, "private")
	upsert(2, "public")
	if p := policy(1); p != "refuse" {
		t.Fatalf("private default: %q", p)
	}
	if p := policy(2); p != "sandbox" {
		t.Fatalf("public default: %q", p)
	}
	r, _ := q.GetRepo(ctx, 1)
	if err := q.UpdateRepoSettings(ctx, dbgen.UpdateRepoSettingsParams{
		ForkPolicy: "allow", AllowHost: r.AllowHost, CacheWriteBranches: r.CacheWriteBranches,
		AllowedProfiles: r.AllowedProfiles, ConcurrencyLimit: r.ConcurrencyLimit, ID: r.ID,
	}); err != nil {
		t.Fatal(err)
	}
	upsert(1, "private")
	if p := policy(1); p != "allow" {
		t.Fatalf("a resync overwrote the admin's fork policy: %q", p)
	}
}

// The PATCH response is the saved row: turning the host switch on must
// come back on, not as the value from before the save.
func TestUpdateRepoReturnsSavedHostSwitch(t *testing.T) {
	env, c := newAuthEnv(t)
	ctx := context.Background()
	q := dbgen.New(env.DB)
	if _, err := q.UpsertInstallation(ctx, dbgen.UpsertInstallationParams{ID: 7, AccountLogin: "acme", AccountType: "Organization"}); err != nil {
		t.Fatal(err)
	}
	if err := upsertRepo(ctx, q, 7, githubRepo{ID: 77, FullName: "acme/public-repo", Visibility: "public"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		rec := c.do("PATCH", "/api/v1/repos/77", map[string]any{"allowHost": want}, nil)
		if rec.Code != 200 {
			t.Fatalf("patch: %d %s", rec.Code, rec.Body)
		}
		if got := strings.Contains(rec.Body.String(), fmt.Sprintf(`"allowHost":%t`, want)); !got {
			t.Fatalf("response does not say allowHost=%t: %s", want, rec.Body)
		}
		r, err := q.GetRepo(ctx, 77)
		if err != nil {
			t.Fatal(err)
		}
		if (r.AllowHost != 0) != want {
			t.Fatalf("db allow_host = %d, want %t", r.AllowHost, want)
		}
	}
}
