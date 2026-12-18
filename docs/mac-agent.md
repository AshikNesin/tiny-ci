# Mac agent

The Mac agent is the same `tiny-ci` binary run as `tiny-ci agent`. It dials
out to the control plane over a WebSocket (no inbound port needed), and
starts one fresh Linux instance per job with a VM tool: Apple's `container`
or OrbStack. This page covers installing it as a background service that
survives restarts.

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
  the job container is unprivileged and has no Docker engine inside.
- The agent pulls the profile's image before the first job and pulls it
  again in the background once a day, so the weekly runner-image rebuild
  (which keeps `actions/runner` within GitHub's 30-day window) reaches the
  Mac. A failed pull fails the job's provisioning with docker's own error,
  shown on the job and on the host in the dashboard.
- The image may be GitHub's `actions-runner` image or tiny-ci's own
  runner image; the agent finds `run.sh` in `/home/runner/actions-runner`,
  `/home/runner`, `/home/exedev/actions-runner` or `/actions-runner`.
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

## Upgrade

Rebuild over the same path, then restart the service:

```
git pull && go build -o ~/.local/bin/tiny-ci ./cmd/tiny-ci
launchctl kickstart -k gui/$(id -u)/dev.tinyci.agent
```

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
| Jobs requeue with "runner exited before taking the job (exit N: …)" | The text in brackets is the runner's (or docker's) last output. "Runner version … is deprecated" means the image is out of date: run the "Build runner image" workflow. |
| Provisioning fails with `error getting credentials … docker-credential-osxkeychain` | An agent older than this fix runs docker with launchd's minimal PATH. Rebuild the binary and restart the service. |
| Service restarts in a loop | The binary or config path in the plist no longer exists. Re-run the join with `--install` from the new location. |
