package srv

// The trust rules, pure so they are table-tested. Their inputs come from
// webhook/GitHub data only, never from anything the job reports.
//
// Cache (PRD §8): a job may write the repo cache only when it runs on an
// allowed branch and is not from a fork. Time (PRD §7): a sandboxed fork
// PR gets a strict ceiling on top of its profile's.

import (
	"encoding/json"
	"path"
	"strings"
	"time"

	"github.com/ashiknesin/tiny-ci/db/dbgen"
)

// cacheMode returns "read-write" or "read-only". branches are exact names
// or globs ("release/*": a `*` matches within one path segment); a
// malformed pattern matches nothing.
func cacheMode(fork bool, headBranch string, branches []string) string {
	if fork || headBranch == "" {
		return "read-only"
	}
	for _, b := range branches {
		if ok, err := path.Match(b, headBranch); err == nil && ok {
			return "read-write"
		}
	}
	return "read-only"
}

// cacheWriteBranches: the repo's cache-write branches; unset or empty
// means the default branch only.
func cacheWriteBranches(repo dbgen.Repo) []string {
	var out []string
	if raw := strings.TrimSpace(repo.CacheWriteBranches); raw != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	if len(out) == 0 && repo.DefaultBranch != "" {
		return []string{repo.DefaultBranch}
	}
	return out
}

// Job time limits (PRD §6/§7). A profile sets a ceiling (default an
// hour); a fork PR under the sandbox policy gets a strict one on top,
// because its code is untrusted and exe.dev bills by the second.
const (
	defaultJobCeiling = 60 * time.Minute
	sandboxJobCeiling = 15 * time.Minute
)

// jobCeiling is how long a job's VM may live.
func jobCeiling(profileMaxMinutes int64, sandboxedFork bool) time.Duration {
	ceiling := defaultJobCeiling
	if profileMaxMinutes > 0 {
		ceiling = time.Duration(profileMaxMinutes) * time.Minute
	}
	if sandboxedFork && ceiling > sandboxJobCeiling {
		ceiling = sandboxJobCeiling
	}
	return ceiling
}

// sandboxedFork: the job is a fork PR running under the sandbox policy.
func sandboxedFork(job dbgen.Job, repo dbgen.Repo) bool {
	return job.ForkFullName != "" && repo.ForkPolicy == "sandbox"
}

// forkLocked: the repo has run fork PR jobs that it does not trust (fork
// policy "sandbox" or "refuse"), so none of its jobs may use a host:
// runner labels cannot keep a fork job off a host runner started for a
// trusted job in the same repo (PRD §7).
func forkLocked(repo dbgen.Repo) bool {
	return repo.ForkSeenAt != nil && repo.ForkPolicy != "allow"
}

// untrustedFork: a fork PR job the repo does not treat like its own.
func untrustedFork(job dbgen.Job, repo dbgen.Repo) bool {
	return job.ForkFullName != "" && repo.ForkPolicy != "allow"
}
