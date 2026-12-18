# Mac agent

The Mac agent is the same `tiny-ci` binary run as `tiny-ci agent`. It dials
out to the control plane over a WebSocket (no inbound port needed), and
starts one fresh Linux instance per job with a VM tool: Apple's `container`
or OrbStack. This page covers installing it as a background service that
survives restarts, operating and upgrading it, and running public
repositories on it.

Related: [runner-images.md](runner-images.md) covers which image a job
runs and how it stays current, and
[troubleshooting.md](troubleshooting.md) is the runbook for jobs that do
not run.

## Requirements

- Apple silicon Mac.
- One VM tool (see [VM tools](#vm-tools)): Apple's `container` (macOS 26 or
  later) or OrbStack. Without either the agent still connects, but reports
  itself unhealthy and is never given a job.
- Go 1.26+ to build the binary. Node and pnpm are not needed for the agent.

## VM tools

| | Apple `container` | OrbStack |
|---|---|---|
| Value of `vm_tool` | `container` | `orbstack` |
| Isolation per job | Its own lightweight VM and kernel | A container; all jobs share the kernel of OrbStack's one Linux VM |
| Setup | Install the signed `.pkg` from [apple/container](https://github.com/apple/container/releases) so the tool is at `/usr/local/bin/container`, then run `container system start` once | Install [OrbStack](https://orbstack.dev) in `/Applications` |

The default, `auto`, uses Apple's `container` when it is installed and
OrbStack when only OrbStack is. To pin one, set `"vm_tool"` in
`~/.config/tiny-ci/agent.json` and restart the service:

```
{ "server": "…", "token": "…", "name": "…", "slots": 2, "vm_tool": "orbstack" }
```

`tiny-ci agent --vm-tool orbstack` and `TINY_CI_VM_TOOL=orbstack` do the
same for a foreground run.

## Slots

How many job VMs run at once on a Mac is the lower of two numbers:

- **The host's slots**, set on the Hosts page in the dashboard.
- **The agent's own `"slots"`** in `~/.config/tiny-ci/agent.json` (2 after
  `tiny-ci join`). It is the machine-side ceiling, so the dashboard can never
  send a Mac more VMs than its owner allowed on the machine.

**Keep it at 3 on the Mac mini** (M4: 4 performance and 6 efficiency
cores; OrbStack's VM has 10 CPUs and 16 GB). The default profile gives a job
4 vCPUs and 8 GB, so five jobs asked for twice the CPUs and 2.5 times the
memory there is, and CPU-heavy test suites with fixed 5 s timeouts timed
out one another, a different test each run. Three jobs keep the CPUs only
slightly oversubscribed (12 vCPUs on 10) and leave about 5 GB each. More
jobs queue and start as slots free up, or overflow to exe.dev where the
router allows it. With a bigger profile (8 vCPUs), use 2.

To run more jobs at once, raise both: edit `"slots"` in `agent.json`, restart
the service (`launchctl kickstart -k gui/$(id -u)/dev.tinyci.agent`),
then set the host's slots on the Hosts page. `tiny-ci agent --slots N` overrides
the file for a foreground run.

What to know about OrbStack:

- **Weaker isolation between jobs.** A job is separated from macOS by
  OrbStack's VM, but from other jobs only by container boundaries. Use
  Apple's `container` for code you do not trust, such as fork pull
  requests on public repositories.
- The agent talks to OrbStack's own engine socket
  (`~/.orbstack/run/docker.sock`), whatever the current Docker context is.
- Job containers are named `tci-<id>` and labelled `dev.tinyci.vm=1`. The
  agent lists and removes only containers with that label, so your own
  containers on the same engine are never touched.
- If OrbStack is not running when the agent starts (after a reboot, for
  example), the agent runs `orbctl start` and waits for the engine.
- Jobs cannot use Docker themselves (`docker build`, service containers):
  the job container is unprivileged and has no Docker engine inside. See
  [Known limits](#known-limits).
- The agent pulls the profile's image before the job starts and refreshes
  it in the background once a day. Jobs run natively on arm64: for a
  profile of arch `either` that names `tinyci-runner:linux-amd64`, the
  agent runs `tinyci-runner:linux-arm64` instead. Only a profile of arch
  `amd64`, or an image with no arm64 variant at all, runs under Rosetta. A
  failed pull fails provisioning with docker's own error. Details:
  [runner-images.md](runner-images.md#arch-selection-on-the-mac).
- CPU and memory per job come from the profile and are capped by what
  OrbStack's VM has (OrbStack → Settings → System).

## Install

1. Build the binary into a path that will not move. The launchd service
   records the absolute path of the binary that ran `join`, so do not run
   it from a temporary directory or a checkout you may delete.

   ```
   git clone https://github.com/ashiknesin/tiny-ci && cd tiny-ci
   mkdir -p ~/.local/bin
   go build -o ~/.local/bin/tiny-ci ./cmd/tiny-ci
   ```

2. In the dashboard, open **Hosts → Add host → Mac**. It shows a join
   command with a single-use code that expires after 15 minutes.

3. Run it on the Mac, as the user the agent should run as:

   ```
   tiny-ci agent join <code> --server https://tiny-ci.example.com --install
   ```

   | Flag | Meaning |
   |---|---|
   | `--server` | Control plane base URL. Required (or set `TINY_CI_SERVER`). |
   | `--install` | Also install and start the launchd service. |
   | `--name` | Name shown in the dashboard. Defaults to the hostname. |
   | `--config` | Where to store the token. Defaults to `~/.config/tiny-ci/agent.json`. |

   `tiny-ci join <code> …` is the same command.

The join exchanges the code for a long-lived agent token and writes it to
`~/.config/tiny-ci/agent.json` (mode 0600). Without `--install`, start the
agent in the foreground with `tiny-ci agent`.

## What `--install` sets up

| | |
|---|---|
| Service label | `dev.tinyci.agent` |
| Plist | `~/Library/LaunchAgents/dev.tinyci.agent.plist` |
| Runs | `<binary> agent --config <config path>` |
| Log | `~/Library/Logs/tiny-ci/agent.log` |
| Restart policy | `RunAtLoad` + `KeepAlive`: started at login, restarted if it exits |

## PATH and Docker credentials

launchd starts the agent with a minimal environment:
`PATH=/usr/bin:/bin:/usr/sbin:/sbin`. That matters for OrbStack, because:

- `~/.docker/config.json` usually says `"credsStore": "osxkeychain"`
  (Docker Desktop and OrbStack both write it).
- docker then runs `docker-credential-osxkeychain` on **every** pull, even
  of a public image, and fails the pull if it cannot find it:

  ```
  docker: error getting credentials - err: exec: "docker-credential-osxkeychain": executable file not found in $PATH
  ```

- The helper ships beside OrbStack's docker
  (`/Applications/OrbStack.app/Contents/MacOS/xbin/`) and is linked into
  `/usr/local/bin`, neither of which is on launchd's `PATH`.

The agent therefore runs docker with docker's own directory,
`/usr/local/bin` and `/opt/homebrew/bin` put in front of its `PATH`. You do
not need to edit the plist or `~/.docker/config.json`. Agents built before
PR #8 lack this, and every job on them fails as
"runner exited before taking the job". [Upgrade](#upgrade) them.

To see what docker does under launchd's environment:

```
env -i HOME=$HOME PATH=/usr/bin:/bin:/usr/sbin:/sbin \
  /Applications/OrbStack.app/Contents/MacOS/xbin/docker \
  --host unix://$HOME/.orbstack/run/docker.sock pull busybox
```

The keychain helper reads the login keychain. Under a LaunchAgent that
works while the user is logged in (see
[Starting after a reboot](#starting-after-a-reboot)). Public images need
no stored credentials either way.

## Starting after a reboot

The service is a per-user LaunchAgent, so launchd starts it when **that
user logs in**, not when the machine boots. For a headless Mac mini that
must come back on its own after a restart or power cut:

- Turn on automatic login for that user: System Settings → Users & Groups →
  *Automatically log in as*. This requires FileVault to be off.
- Optionally, System Settings → Energy → *Start up automatically after a
  power failure*.

Check the current setting with:

```
defaults read /Library/Preferences/com.apple.loginwindow autoLoginUser
```

It prints the user name when automatic login is on, and an error when it
is off.

## Operating it

```
# Status: look for "state = running" and the pid
launchctl print gui/$(id -u)/dev.tinyci.agent

# Logs
tail -f ~/Library/Logs/tiny-ci/agent.log

# Restart (for example after rebuilding the binary)
launchctl kickstart -k gui/$(id -u)/dev.tinyci.agent

# Stop and disable
launchctl bootout gui/$(id -u)/dev.tinyci.agent

# Start again
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/dev.tinyci.agent.plist
```

A healthy start logs `agent: VM tool ready` with the tool it picked, then
`agent: connected to control plane`, and the machine shows as connected
with "VM tool ok" on the Hosts page.

### Logs

Everything goes to `~/Library/Logs/tiny-ci/agent.log` (stdout and stderr
of the service). Times are the Mac's local time, while the dashboard and
GitHub use UTC.

| Line | Meaning |
|---|---|
| `agent: connected to control plane` / `connection lost, reconnecting` | The WebSocket. A reconnect every few hours (Cloudflare restarting its proxy) is normal. |
| `agent: pulling image … platform=…` / `image pulled` / `image pull failed … error=…` | Image fetches. See [runner-images.md](runner-images.md#how-the-mac-gets-the-image). |
| `agent: no native image; running the profile's image … native=…:linux-arm64` | The arm64 sibling of an `…-amd64` tag could not be pulled, so the job runs the amd64 image under Rosetta. Retried a day later. See [runner-images.md](runner-images.md#arch-selection-on-the-mac). |
| `agent: image has no native variant; running it emulated` | An amd64-only image on a profile of arch `either`. |
| `… vm=tci-2228` | Output of one job container: docker's own messages, then the runner's (`√ Connected to GitHub`, `Current runner version`, `Listening for Jobs`, `Running job: …`, `Job … completed with result: …`). |

Follow one job's VM: `grep 'vm=tci-2228' ~/Library/Logs/tiny-ci/agent.log`.

The log is not rotated. Truncate it if it grows large:
`: > ~/Library/Logs/tiny-ci/agent.log`.

## Upgrade

Keep the previous binary next to the new one, rebuild over the same path,
then restart the service:

```
cp ~/.local/bin/tiny-ci ~/.local/bin/tiny-ci.bak-$(date +%Y%m%d)
git pull && go build -o ~/.local/bin/tiny-ci ./cmd/tiny-ci
launchctl kickstart -k gui/$(id -u)/dev.tinyci.agent
tail -3 ~/Library/Logs/tiny-ci/agent.log   # VM tool ready, connected
```

The backup is named `tiny-ci.bak-YYYYMMDD`. To roll back, copy it over
`~/.local/bin/tiny-ci` and restart the same way. Delete old backups once
the new build has run jobs.

A restart can interrupt jobs that are running: the new agent process no
longer watches their containers. Restart when the Mac is idle (`docker
--host unix://$HOME/.orbstack/run/docker.sock ps --filter
label=dev.tinyci.vm=1` lists running job containers). On reconnect the agent sends a fresh
`hello`, which also clears a host the dashboard marked degraded or offline.

The agent and the control plane are versioned together but deploy
separately. The agent speaks the same protocol to older and newer control
planes. A control plane older than PR #8 ignores the exit reason the agent
sends, so job notes stay a bare "runner exited" until it is redeployed.

## Public repositories on the Mac

By default, public repositories never run on the Mac (SEC-1): anyone can
open a pull request against them, and the Mac is your machine. To run a
public repository's CI on the Mac, all of these must hold:

1. **The repo's host switch is on.** Repositories page → the **On Mac**
   column → switch it to "allowed". For a public repo, tiny-ci asks you to
   confirm ("Allow this public repo on your Mac?").
2. **A routing rule sends the repo to the Mac.** Rules are matched top to
   bottom and the first match wins. The seeded defaults put
   "public → exe.dev" first, so a public repo never reaches a later rule
   that lists the Mac. Add a rule above it that matches the repo (by exact
   name, an `owner/*` glob, or visibility `public`) and lists the Mac
   host, with exe.dev after it for overflow if you like. When a repo is
   allowed but no rule can send it to the Mac, the Repositories page warns
   under its switch, for example "Router rule 1 matches first".
3. **The workflow asks for tiny-ci.** `runs-on: tiny-ci` (the default
   profile) or `runs-on: tiny-ci-<profile>`. The profile's arch must fit
   the Mac (`arm64` or `either`, or `amd64` run emulated). See
   [runner-images.md](runner-images.md#arch-selection-on-the-mac).
4. **The repo has not run untrusted fork PRs** (below).

### Fork pull requests

A fork PR runs code its author wrote. The repo's **fork policy** decides
what happens to it:

| Policy | Fork PR jobs | Default for |
|---|---|---|
| **Refuse** | No VM is created. The job stays queued, marked `refused: fork PR`. | Private repos |
| **Sandbox** | exe.dev only, with a read-only cache and a strict 15-minute limit. Never the Mac. | Public repos |
| **Allow** | Treated like any other job in the repo, so the Mac too. | — |

**Use Refuse or Sandbox for any repo that runs on the Mac. Never Allow.**
With Allow, a stranger's pull request runs on your Mac, separated from
macOS only by OrbStack's VM and from your other jobs only by a container
boundary.

**After a repo has seen a fork PR, none of its jobs use the Mac** unless
its policy is Allow. GitHub hands a queued job to *any* online runner
whose labels match its `runs-on`, and a fork PR's author writes its own
`runs-on`. A Mac runner started for one of the repo's own jobs could
therefore pick up a fork PR job waiting for the same labels. To rule that
out, tiny-ci sends all jobs of such a repo to exe.dev. The Repositories
page shows "runs fork PRs: kept off the Mac", and the job's routing note
says "… does not take this repo's jobs: it runs fork PRs". This is
deliberate. The only way to use the Mac again is
Allow, which is exactly the exposure above, so for a public repo that
receives fork PRs, accept exe.dev.

## Known limits

- **No Docker inside jobs.** Mac job containers are unprivileged and have
  no Docker engine. Steps such as `docker build`,
  `docker/setup-qemu-action`, `docker/build-push-action` or `services:`
  fail at their first docker call. Route those jobs to exe.dev: give them
  their own profile (`runs-on: tiny-ci-<profile>`) and a routing rule
  matching that profile that lists only exe.dev, placed above the Mac
  rule.
- **Emulation is slower.** Jobs run natively on the arm64 image, but a
  profile of arch `amd64` (or an image with no arm64 variant) runs under
  Rosetta, where CPU-heavy steps take several times longer and short fixed
  test timeouts trip. Keep such profiles for jobs that need x86_64. See
  [runner-images.md](runner-images.md#known-limits).
- **Weaker isolation with OrbStack.** See [VM tools](#vm-tools).

## Uninstall

```
launchctl bootout gui/$(id -u)/dev.tinyci.agent
rm ~/Library/LaunchAgents/dev.tinyci.agent.plist
rm -r ~/.config/tiny-ci ~/Library/Logs/tiny-ci
rm ~/.local/bin/tiny-ci
```

Then delete the agent on the Hosts page, which revokes its token.

## Troubleshooting

| Symptom | Cause |
|---|---|
| `--server is required` | The join command was run without `--server`. |
| `join rejected (403): invalid, expired or used join code` | Codes are single-use and last 15 minutes. Generate a new one. |
| Log says `VM tool not usable; reporting unhealthy` with `status=missing` | Neither VM tool is installed, or the one named in `vm_tool` is not. See "VM tools". |
| Same message with `status=broken` | OrbStack is installed but its engine did not start. Open OrbStack, then restart the service. |
| Service is not running after a reboot | Nobody has logged in yet. See "Starting after a reboot". |
| `error getting credentials … docker-credential-osxkeychain` in the log | An agent older than PR #8 runs docker with launchd's minimal PATH. See [PATH and Docker credentials](#path-and-docker-credentials), then [upgrade](#upgrade). |
| Service restarts in a loop | The binary or config path in the plist no longer exists. Re-run the join with `--install` from the new location. |

For jobs that do not run (runner exits, provision failures, an unhealthy
host, stuck queued runs), see [troubleshooting.md](troubleshooting.md).
