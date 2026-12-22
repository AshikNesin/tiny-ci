# Cloud sessions

A coding agent working in a Claude cloud session has a whole Linux machine
to itself. With a cloud session attached, tiny-ci runs the jobs of **that
session's own pull request** on that machine, in Docker, instead of on
exe.dev or the Mac. Everything else still runs on your normal hosts:
other pull requests, forks, pushes, the merge queue.

A pass from a cloud session is fast feedback, not proof. The agent controls
the machine the job ran on. Keep a check that runs on your own hosts, such
as the merge queue, as the gate before anything reaches the default branch.

## Set it up

1. **Deploy this version of tiny-ci first.** An older one reads
   `tiny-ci-pr-42` as an unknown profile and the job never starts.

2. **Turn it on for the repository.** Repositories page, *Cloud sessions*
   switch. It is off by default. Leave it off for a repository with no
   merge queue or other required check on your own hosts.

3. **Create a session key.** Hosts page, *Cloud sessions*, *New key*. The
   key can attach a session for the repositories you pick and read their
   job results, nothing else. It is shown once.

4. **Prepare the cloud environment** (the environment's settings in Claude):

   - *Network secrets*: host = your tiny-ci host, type Bearer, value = the
     key. Claude's proxy adds it to requests, so the agent never sees it.
     Where network secrets are not offered, set the environment variable
     `TINY_CI_SESSION_KEY` instead; everything in the session can then
     read it.
   - *Environment variable*: `TINY_CI_SERVER=https://tiny-ci.example.com`
   - *Network access*: the runner image comes from `ghcr.io` and
     `pkg-containers.githubusercontent.com`; jobs also need whatever hosts
     they normally download from.
   - *Setup script*: installs the binary, from your own server:

     ```bash
     if command -v with-network-secrets >/dev/null; then
       with-network-secrets curl -fsSL "https://tiny-ci.example.com/api/session/binary?arch=amd64" -o /usr/local/bin/tiny-ci
       chmod +x /usr/local/bin/tiny-ci
     fi
     ```

     The server hands out its own binary, so it must run on linux/amd64.

5. **Change the workflow** for the jobs that may run in a session:

   ```yaml
   runs-on: ${{ github.event_name == 'pull_request' && format('tiny-ci-pr-{0}', github.event.pull_request.number) || 'tiny-ci' }}
   ```

   For another profile use `tiny-ci-large-pr-{0}` and `tiny-ci-large`. With
   no session attached, such a job is routed exactly as before, with no
   extra wait. Only move jobs that read: anything that deploys, publishes or
   uses secrets stays on `tiny-ci`.

6. **Tell the agent**, in the repository's `CLAUDE.md` or `AGENTS.md`:

   ```markdown
   ## CI in a cloud session
   When TINY_CI_SERVER is set, on the pull request's branch:
   1. Before pushing, run `tiny-ci session start`. Exit code 3 means it is
      still getting ready: run it again.
   2. After pushing, run `tiny-ci session wait`. 0 = all passed, 1 = a job
      failed (it prints how to read the log), 3 = not finished: run it again.
   3. When the work is done, run `tiny-ci session stop`.
   If `start` fails, carry on: the jobs run on the normal hosts.
   ```

## What happens to a job

| Situation | Where it runs |
|---|---|
| A pull request from the session's branch, session free | The session |
| The session is running another job | Waits up to 10 minutes for it, then the normal routes |
| The session stopped, or was offline for 90 seconds, before the job started | The normal routes, at once |
| The session went away while the job ran | The job fails on GitHub; re-run it |
| The runner in the session quit without taking the job | The normal routes |
| Another branch, a fork, a push, the merge queue, the default branch | The normal routes, always |

One session runs one job at a time. `tiny-ci session wait` follows a job
wherever it ran.

## Who can run code in the session

The session's network adds your GitHub login to requests, so a stranger's
job must not run there. GitHub gives a job to any runner that has the label
it asks for, and anyone who can open a pull request can ask for
`tiny-ci-pr-42`. Three things stand in the way:

- tiny-ci starts a session runner only for a job from the session's own
  repository and branch, never from a fork.
- The runner checks the job itself before its first step (GitHub's
  job-started hook). A job that is not the session's own pull request is
  refused and the container is killed.
- tiny-ci destroys the container when GitHub reports that someone else's
  job took the runner.

Anyone with write access to the repository can push to the session's branch
and so run code there. For a public repository, also turn on GitHub's
approval for outside contributors' workflows.

## Limits

- Linux only, and the machine's own CPU type (amd64 in Claude cloud). A
  profile that asks for arm64 goes to the normal routes.
- Job containers reach the internet through the session's proxy. Tools that
  ignore `https_proxy` fail. Java keeps its own certificate store and does
  not trust the proxy until the job sets one up.
- `services:` and `container:` jobs do not work: there is no Docker inside
  the job container.
- tiny-ci's own caches are not used. `actions/cache` is not affected.

## Not verified yet

The tests drive the real command, the real server and real Docker with the
real runner image, against a fake GitHub. A real GitHub job has not run in a
cloud session yet. Check these on a private test repository first:

- the runner takes a job, and checkout, cache and artifact uploads work
  through the proxy;
- the hook runs before the first step, and refuses a pull request from
  another branch that asks for the same label;
- a workflow that sets `BASH_ENV` in its top-level `env:` cannot get around
  the hook. **Until this is checked, leave the switch off for public
  repositories**;
- the network secret is added to the session's WebSocket connection. If
  `start` says the key is invalid only while connecting, use
  `TINY_CI_SESSION_KEY`.

To run the Docker tests on a machine with Docker:

```bash
TINY_CI_DOCKER_TEST=1 go test ./agent ./srv -run 'DockerLive|SessionCommandLive' -v
```

## When something is wrong

| You see | Do |
|---|---|
| `cloud sessions are off for …` | Turn the switch on, on the Repositories page |
| `invalid or revoked session key` | Create a new key; update the network secret |
| `tiny-ci has seen no jobs for …` | Check the workflow's `runs-on` line and that the commit is pushed |
| The job ran on exe.dev anyway | Open it on the Jobs page: the events say why |
| Anything else | `~/.cache/tiny-ci/session/session.log` in the session |
