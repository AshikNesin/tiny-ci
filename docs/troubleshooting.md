# Troubleshooting

A runbook for jobs that do not run. Start with the job in the dashboard,
then the host, then the machine. Commands that touch the Mac run on the Mac
as the agent's user. Commands that touch GitHub need the `gh` CLI.

For jobs in a coding agent's cloud session, see
[docs/cloud-sessions.md](cloud-sessions.md#when-something-is-wrong).

## Read the job first

Open the job on the **Jobs** page. The detail dialog has two parts.

**Events**: every state change with a note, in order. The notes that
matter:

| Note | Meaning |
|---|---|
| `runner_online` | The VM started and its runner process is running. It does not yet mean the runner took the job. |
| `runner exited before taking the job (exit N: …); requeued` | The runner process ended while GitHub still had the job queued. The text in brackets is the last lines the runner (or docker) printed. See [below](#runner-exited-before-taking-the-job). |
| `provision failed on <host>: …` | The host could not start the VM at all. See [below](#provision-failed-on-host-). |
| `runner exited before completion was reported (exit N: …)` | The runner ended mid-job, before GitHub's completion webhook arrived. |
| `refused: fork PR (<fork>)` | A fork PR in a repo whose fork policy is Refuse. Intended. |
| A routing reason, such as "no routing rule matches this repository" | The job is waiting for a place to run. Fix it on the Router page. |

**Instance**: the VM the job ran on. **External id** is the VM name
(`tci-<id>`), which is also the container name on the Mac and appears as
`vm=tci-<id>` in the agent log. **Exit code** is the runner's exit code: `—`
while it runs, `0` for a normal exit, anything else is a failure. A control
plane older than PR #8 never recorded it, so `—` there tells you nothing.

The same `tci-<id>` is the runner name on GitHub. The job's page in GitHub
Actions shows it under "Set up job".

## "runner exited before taking the job"

The VM started, the runner process ran, and it ended before GitHub gave
it the job. tiny-ci requeues the job with a fresh VM and a fresh JIT
config, up to 3 attempts. After the third, it completes the job and cleans
up with the note `runner exited (exit N: …)`.

Read the text in brackets:

| Reason contains | Cause | Fix |
|---|---|---|
| `deprecated` (for example `Runner version … is deprecated and cannot receive messages`) | The image's `actions/runner` is more than 30 days behind the newest release. | Rebuild the image. See [Runner images → Rebuild by hand](runner-images.md#rebuild-by-hand). |
| `no actions/runner (run.sh) in this image` | The profile's image has no runner where the agent looks. | Use an image from [Runner images](runner-images.md#the-images), or put the runner in one of the listed paths. |
| `exec format error` | The image's arch cannot run on this host. | Set the profile's arch to match the image, or `either`. See [Arch selection](runner-images.md#arch-selection-on-the-mac). |
| `Unable to find image …` / `error getting credentials …` | An agent older than PR #8: docker could not pull the image. | [Upgrade the agent](mac-agent.md#upgrade). |
| Nothing (no brackets) | A control plane older than PR #8 does not record the reason. | Read the agent log for that VM (below). |

On the Mac, the full output of that VM is in the agent log:

```
grep 'vm=tci-2219' ~/Library/Logs/tiny-ci/agent.log
```

The runner's own diagnostic logs (`_diag/`) live inside the container and
go when the VM is destroyed. To keep them, reproduce by hand: run the
image with `--platform` as the profile would, and start
`./run.sh` yourself (see [Runner images](runner-images.md)).

## "provision failed on <host>: …"

The host never started the VM. The text after the colon comes from the
host:

| Text | Cause | Fix |
|---|---|---|
| `orbstack: could not pull image …: …` | docker could not fetch the image: a wrong name, a private image, network trouble, or `no matching manifest` for a profile pinned to an arch the image lacks. | Fix the profile's image or arch. Try the pull by hand: `docker --host unix://$HOME/.orbstack/run/docker.sock pull <image>`. |
| `image … is still downloading; a later attempt will use it` | First pull of a large image. | Nothing. The next attempt uses it. |
| `timed out waiting for agent created` | The agent did not answer within 3 minutes. | Check the agent log, and that OrbStack is running. |
| `agent offline` | The Mac's agent is not connected. | [Check the service](mac-agent.md#operating-it). |

Each provision failure counts against the host's health.

## Mac marked unhealthy

The **Hosts** page shows the health of each host:

- **degraded**: a recent provision failed. The note is the last error.
  New jobs wait 30 s × (number of failures, up to 5) before trying it
  again.
- **offline**: 3 provisions failed in a row ("… (skipped after 3
  failures)"). Routing skips the host until its cooldown ends (at most
  2½ minutes), then tries it again. Meanwhile, jobs overflow to the rule's
  next host or wait.
- An agent that has not answered pings for 90 s counts as disconnected.
  Routing skips its host until the agent reconnects.

Health goes back to **healthy** on the next successful provision, or when
the agent reconnects. So after fixing the cause:

```
launchctl kickstart -k gui/$(id -u)/dev.tinyci.agent
```

and the host is healthy again within seconds. If it keeps going offline
without provision failures, read the agent log for `connection lost`.
Short Cloudflare WebSocket restarts are normal, and the agent reconnects
in 30 s.

## Cleaned jobs are not retried

When tiny-ci gives up on a job (`cleaned` after 3 attempts), **GitHub
still shows the run as queued**, and nothing will pick it up: tiny-ci acts
only on webhooks, and GitHub sends no new one for a job already queued.
After fixing the cause, cancel each stuck run and rerun it, which sends
fresh webhooks:

```
repo=AshikNesin/tiny-agents
for id in $(gh run list -R $repo -L 100 --json databaseId,status \
            -q '.[] | select(.status=="queued" or .status=="pending") | .databaseId'); do
  gh run cancel $id -R $repo
  until [ "$(gh run view $id -R $repo --json status -q .status)" = completed ]; do sleep 3; done
  gh run rerun $id -R $repo
done
```

`gh run rerun` works only once a run is completed, which is why the loop
waits for the cancel to finish. Pending runs (waiting on a `needs:` or a
concurrency group) start once the queued ones they wait on are rerun.

## Image builds blocked by GitHub billing

The **Build runner image** workflow runs on GitHub-hosted runners. When
the account's Actions billing fails, every run ends in seconds with:

```
The job was not started because recent account payments have failed or your spending limit needs to be increased.
```

This is not a code failure. Fix the payment method or raise the spending
limit under GitHub → Settings → Billing and plans, then
[run the workflow by hand](runner-images.md#rebuild-by-hand). Until then,
[build and push from the Mac mini](runner-images.md#rebuild-by-hand). While billing
is blocked, the weekly rebuild does not run. Keep an eye on the 30-day
runner window, because the Mac keeps running the last image it pulled.

## More

- Mac service, logs, PATH and upgrade: [mac-agent.md](mac-agent.md)
- Images, arch and runner version: [runner-images.md](runner-images.md)
- Agent-specific setup errors (join codes, VM tool missing): the table in
  [Mac agent → Troubleshooting](mac-agent.md#troubleshooting).
