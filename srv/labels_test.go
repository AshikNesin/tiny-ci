package srv

import (
	"testing"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

func TestRunnerLabels(t *testing.T) {
	tests := []struct {
		labels  string
		profile string // "" = not a tiny-ci job
		runner  string
		forPR   bool
	}{
		{`["tiny-ci"]`, "default", "tiny-ci", false},
		{`["self-hosted","linux","tiny-ci-large"]`, "large", "tiny-ci-large", false},
		{`["tiny-ci-pr-42"]`, "default", "tiny-ci-pr-42", true},
		{`["tiny-ci-large-pr-42"]`, "large", "tiny-ci-large-pr-42", true},
		{`["tiny-ci-big-arm-pr-7"]`, "big-arm", "tiny-ci-big-arm-pr-7", true},
		{`["tiny-ci-pr"]`, "pr", "tiny-ci-pr", false},
		// format() with no pull request number: an ordinary (undefined) profile.
		{`["tiny-ci-pr-"]`, "pr-", "tiny-ci-pr-", false},
		{`["tiny-ci-pr-0"]`, "pr-0", "tiny-ci-pr-0", false},
		{`["ubuntu-latest","tiny-city"]`, "", "", false},
		{`["tiny-ci-relay"]`, "relay", "tiny-ci-relay", false},
		{`["tiny-ci-r-1001"]`, "routed", "tiny-ci-r-1001", false},
	}
	for _, tt := range tests {
		t.Run(tt.labels, func(t *testing.T) {
			profile, ok := profileFromLabels(parseStringList(tt.labels))
			if ok != (tt.profile != "") || profile != tt.profile {
				t.Fatalf("profile = %q, %v; want %q", profile, ok, tt.profile)
			}
			if !ok {
				return
			}
			label, forPR := runnerLabel(dbgen.Job{Labels: tt.labels, Profile: profile})
			if label != tt.runner || forPR != tt.forPR {
				t.Fatalf("runner label = %q, %v; want %q, %v", label, forPR, tt.runner, tt.forPR)
			}
		})
	}
	for name, want := range map[string]bool{"large": true, "pr": true, "pr-7": false, "large-pr-7": false, "expr-7": true, "relay": false, "r-12": false} {
		if validProfileName(name) != want {
			t.Errorf("validProfileName(%q) = %v", name, !want)
		}
	}
}
