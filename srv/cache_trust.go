package srv

// The cache trust rule (PRD §8), pure so it is table-tested: a job may
// write the repo cache only when it runs on an allowed branch and is not
// from a fork. Its inputs come from webhook/GitHub data only — never from
// anything the job reports.

import (
	"encoding/json"
	"path"
	"strings"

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
