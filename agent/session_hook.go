package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The job-started hook: actions/runner runs it inside the container before
// a job's first step. GitHub gives a job to any runner with the labels it
// asks for, and anyone who can open a pull request can ask for this
// session's label, so the runner checks for itself that the job is a pull
// request from the session's own repo and branch.
//
// A failed hook alone is not enough: steps marked `if: always()` still run.
// So the script also kills every process in the container, which ends the
// runner and, with it, the container. Anything it cannot read counts as a
// stranger's job.
const hookScript = `#!/bin/bash
# Written by tiny-ci session: lets only this session's own pull request run.
want_repo=%s
want_branch=%s
ok() {
  [ "$GITHUB_EVENT_NAME" = pull_request ] && [ -r "$GITHUB_EVENT_PATH" ] &&
  /usr/bin/env -i /usr/bin/jq -e --arg repo "$want_repo" --arg branch "$want_branch" '
    def same($a; $b): ($a | type) == "string" and ($a | ascii_downcase) == ($b | ascii_downcase);
    .pull_request.head.ref == $branch
      and same(.pull_request.head.repo.full_name; $repo)
      and same(.pull_request.base.repo.full_name; $repo)
  ' "$GITHUB_EVENT_PATH" >/dev/null 2>&1
}
if ok; then
  echo "tiny-ci: this job runs in the pull request's own cloud session"
  exit 0
fi
echo "::error::tiny-ci: this runner belongs to the cloud session for $want_repo ($want_branch) and takes no other jobs"
echo "tiny-ci: refused a job that is not from this session's pull request" > /proc/1/fd/2 2>/dev/null
sleep 1
kill -KILL -1
exit 1
`

// writeHook writes the hook for one repo and branch into dir.
func writeHook(dir, repo, branch string) (string, error) {
	path := filepath.Join(dir, "job-started.sh")
	body := fmt.Sprintf(hookScript, shellQuote(repo), shellQuote(branch))
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		return "", err
	}
	return path, os.Chmod(path, 0o755) // whatever the umask: the runner is not root
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
