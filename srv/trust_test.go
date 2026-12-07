package srv

import (
	"strings"
	"testing"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

func TestCacheMode(t *testing.T) {
	branches := []string{"main", "release/*"}
	for _, tc := range []struct {
		name   string
		fork   bool
		branch string
		want   string
	}{
		{"default branch writes", false, "main", "read-write"},
		{"glob branch writes", false, "release/1.2", "read-write"},
		{"glob stays within one segment", false, "release/1.2/hotfix", "read-only"},
		{"other branch reads", false, "feature-x", "read-only"},
		{"a fork never writes, even on main", true, "main", "read-only"},
		{"no branch reads", false, "", "read-only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cacheMode(tc.fork, tc.branch, branches); got != tc.want {
				t.Fatalf("cacheMode(%v, %q) = %q, want %q", tc.fork, tc.branch, got, tc.want)
			}
		})
	}
	if got := cacheMode(false, "x", []string{"["}); got != "read-only" {
		t.Fatalf("a malformed pattern must match nothing, got %q", got)
	}
}

func TestCacheWriteBranches(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"", "main"},
		{"[]", "main"},
		{`["dev","release/*"]`, "dev,release/*"},
	} {
		got := cacheWriteBranches(dbgen.Repo{CacheWriteBranches: tc.raw, DefaultBranch: "main"})
		if joined := join(got); joined != tc.want {
			t.Fatalf("%q: got %q, want %q", tc.raw, joined, tc.want)
		}
	}
}

func join(xs []string) string { return strings.Join(xs, ",") }

// A sandboxed fork PR never gets more than the strict ceiling; a profile
// may still set a lower one.
func TestJobCeiling(t *testing.T) {
	cases := []struct {
		profile   int64
		sandboxed bool
		want      time.Duration
	}{
		{0, false, defaultJobCeiling},
		{120, false, 120 * time.Minute},
		{0, true, sandboxJobCeiling},
		{120, true, sandboxJobCeiling},
		{5, true, 5 * time.Minute},
	}
	for _, c := range cases {
		if got := jobCeiling(c.profile, c.sandboxed); got != c.want {
			t.Errorf("jobCeiling(%d, %v) = %s, want %s", c.profile, c.sandboxed, got, c.want)
		}
	}
	fork := dbgen.Job{ForkFullName: "someone/fork"}
	for policy, want := range map[string]bool{"sandbox": true, "allow": false, "refuse": false} {
		if got := sandboxedFork(fork, dbgen.Repo{ForkPolicy: policy}); got != want {
			t.Errorf("sandboxedFork under %s = %v", policy, got)
		}
	}
	if sandboxedFork(dbgen.Job{}, dbgen.Repo{ForkPolicy: "sandbox"}) {
		t.Error("a same-repo job is not a fork")
	}
}
