package srv

// runs-on labels. Pure, table-tested.
//
//	tiny-ci                    the default profile
//	tiny-ci-<profile>          a named profile
//	tiny-ci-pr-<N>             the default profile, for pull request N
//	tiny-ci-<profile>-pr-<N>   a named profile, for pull request N
//	tiny-ci-relay              the zero-minute relay job (docs/relay.md)
//	tiny-ci-r-<relayJobID>     one-time label the relay returns for a local host
//
// The PR forms exist for cloud sessions (sessions.go). GitHub gives a job
// to any runner that has the labels it asks for, so a runner in a session
// must carry a label no other pull request's jobs ask for. Without a
// session they mean exactly what the short forms do.

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

var prLabelRE = regexp.MustCompile(`^tiny-ci(?:-(.+))?-pr-[1-9][0-9]*$`)

// routedLabelRE: the one-time label a relay returns when it picks a local host.
var routedLabelRE = regexp.MustCompile(`^tiny-ci-r-([1-9][0-9]*)$`)

// prSuffixRE: profile names that would read as a PR label.
var prSuffixRE = regexp.MustCompile(`(^|-)pr-[0-9]+$`)

const (
	relayLabel   = "tiny-ci-relay"
	relayProfile = "relay"
	routedPrefix = "tiny-ci-r-"
)

// parseLabel reads one runs-on label; ok is false when it is not ours.
func parseLabel(l string) (profile string, forPR, ok bool) {
	if l == relayLabel {
		return relayProfile, false, true
	}
	if routedLabelRE.MatchString(l) {
		return "routed", false, true
	}
	if m := prLabelRE.FindStringSubmatch(l); m != nil {
		if m[1] == "" {
			return "default", true, true
		}
		return m[1], true, true
	}
	if l == "tiny-ci" {
		return "default", false, true
	}
	if p, found := strings.CutPrefix(l, "tiny-ci-"); found {
		return p, false, true
	}
	return "", false, false
}

func isRelayLabel(labels []string) bool {
	for _, l := range labels {
		if l == relayLabel {
			return true
		}
	}
	return false
}

func routedRelayID(labels []string) (int64, bool) {
	for _, l := range labels {
		if m := routedLabelRE.FindStringSubmatch(l); m != nil {
			id, err := strconv.ParseInt(m[1], 10, 64)
			return id, err == nil
		}
	}
	return 0, false
}

func routedLabel(relayJobID int64) string {
	return routedPrefix + strconv.FormatInt(relayJobID, 10)
}

// profileFromLabels maps runs-on labels to a profile, by the first tiny-ci
// label. ok is false when there is none.
func profileFromLabels(labels []string) (string, bool) {
	for _, l := range labels {
		if profile, _, ok := parseLabel(l); ok {
			return profile, true
		}
	}
	return "", false
}

// runnerLabel is the one label a job's runner is minted with: the tiny-ci
// label the job asked for, exactly. A runner for `tiny-ci-pr-7` must not
// also answer to `tiny-ci`, or it would take other pull requests' jobs.
func runnerLabel(job dbgen.Job) (label string, forPR bool) {
	var labels []string
	_ = json.Unmarshal([]byte(job.Labels), &labels)
	for _, l := range labels {
		if _, pr, ok := parseLabel(l); ok {
			return l, pr
		}
	}
	if job.RunnerLabel != "" {
		return job.RunnerLabel, false
	}
	if job.Profile == "default" {
		return "tiny-ci", false
	}
	return "tiny-ci-" + job.Profile, false
}
