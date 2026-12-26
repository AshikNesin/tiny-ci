# tiny-ci

**Your own GitHub Actions runners, one fresh machine per job.**

tiny-ci is a single Go app. It receives GitHub Actions jobs through a
GitHub App, decides where each one runs (your Mac mini, an [exe.dev](https://exe.dev)
sandbox, or an external drop-in `runs-on` provider), starts a brand-new VM
for jobs on your own hosts, and deletes that VM when the job ends.
`runs-on: tiny-ci` is the whole integration for jobs that stay on your
hosts. Relay jobs can also send work to hosted providers. The design
document is [PRD.md](PRD.md).

```
jobs:
  test:
    runs-on: tiny-ci            # default profile: Linux, 4 vCPU, 8 GB
    steps:
      - uses: actions/checkout@v4
      - run: go test ./...
```

## What is implemented

| Area | Status |
|---|---|
| Webhook intake (HMAC verify, delivery dedupe) | ✅ |
| GitHub App via the manifest flow, key + webhook secret sealed at rest | ✅ |
| Repo-level JIT runners, one-job credentials, runner record cleanup | ✅ |
| Job state machine with SQLite persistence, restart recovery | ✅ |
| Router: ordered rules, overflow wait, per-rule slots, arch, spend caps | ✅ |
| Relay job + external GHA providers, round-robin, monthly caps | ✅ |
| exe.dev backend client (create/start/destroy/list by tag) | ✅ code, ⏳ needs the spike |
| Mac agent: outbound WebSocket, per-job VMs, join codes, launchd | ✅ protocol, ✅ OrbStack (running real jobs on a Mac mini), ⏳ `container` CLI needs macOS 26 |
| Mac image handling: pull before start, daily refresh, native arm64 image for `either` profiles (Rosetta only for `amd64` ones), exit reasons in job notes | ✅ |
| Runner images: `linux-amd64` (exe.dev's exeuntu), native `linux-arm64` (Ubuntu 24.04) and multi-arch `linux`, rebuilt weekly on the latest `actions/runner`, checksum-verified, buildable on the Mac | ✅ ([docs/runner-images.md](docs/runner-images.md)) |
| Cloud sessions: a Claude cloud session runs its own pull request's jobs on its own machine | ✅ code, ⏳ needs a real GitHub job ([docs/cloud-sessions.md](docs/cloud-sessions.md)) |
| Fork PR policy, cache trust rule, public-repo placement (SEC-1) | ✅ |
| Dashboard: Overview / Jobs / Hosts / Router / Repositories / Profiles / Caches | ✅ |
| Missed-webhook redelivery (GH-4), installation/repo resync | ✅ |
| Per-profile warm-image builds from the dashboard, cache data plane (APFS clones / S3 archives) | 🚧 phase 3 (PRD milestones) |
| Real GitHub → Mac mini (OrbStack) end-to-end | ✅ verified with real repositories |
| Real exe.dev / Apple `container` end-to-end | 🚧 phase-0 spike (see "What is not verified") |

Everything in the ✅ rows is covered by tests that drive the real
pipeline — webhooks in, VMs created and destroyed — with a fake GitHub, a
fake exe.dev and a fake Mac (`go test ./...`).

## Quick start (demo, no GitHub needed)

```
make demo          # or: ./tiny-ci serve -demo -listen :9700
```

Opens a dashboard at <http://localhost:9700> animated by the **real**
pipeline — signed webhooks, routing, JIT minting against a fake GitHub,
provisioning through a real in-process agent with fake VMs, teardown —
just without GitHub, a Mac or exe.dev behind it. Sign in with
`demo-password`. The demo keeps its data in a scratch database in the OS
temp dir unless you pass `-db`.

## For real

1. **Deploy the control plane** — one binary or Docker image on any host
   with a public HTTPS URL GitHub can reach:

   ```
   make build
   TINY_CI_SECRET_KEY=<32-byte base64> ./tiny-ci serve \
     -listen :9700 -db db.sqlite3 \
     -base-url https://tiny-ci.example.com
   ```

   `TINY_CI_SECRET_KEY` (32 raw bytes, base64- or hex-encoded) seals the
   GitHub App private key, the webhook secret and the exe.dev token at
   rest. Without it, storing credentials is refused unless
   `ALLOW_PLAINTEXT_CREDS=1` (development only).

2. **Create and install the GitHub App** — Settings → GitHub → Connect.
   tiny-ci registers its own app through GitHub's manifest flow; you pick
   the repositories. Permissions requested: Metadata read, Actions read,
   Administration read/write (repo-level runners need it — nothing on
   contents, PRs, issues, secrets or workflows).

3. **Add hosts** — Hosts page: paste a scoped exe.dev API token
   (`ssh exe.dev ssh-key generate-api-key --cmds=new,cp,ls,ssh,rm --tag=tiny-ci`),
   or add a Mac and run the join command it shows you once:

   ```
   tiny-ci agent join <code> --server https://tiny-ci.example.com --install
   ```

   See [docs/mac-agent.md](docs/mac-agent.md) for the launchd service,
   starting after a reboot, logs, upgrades and uninstalling.

4. **Set the route** — the Router page. The PRD §3 defaults are seeded:
   public repos → exe.dev, private repos → Mac first with overflow to
   exe.dev after 60 s. To run a **public** repo on the Mac, turn on its
   "On Mac" switch and add a rule for it above the public → exe.dev one.
   Keep its fork policy on Refuse or Sandbox: see
   [Public repositories on the Mac](docs/mac-agent.md#public-repositories-on-the-mac).

## Docs

| | |
|---|---|
| [docs/mac-agent.md](docs/mac-agent.md) | Installing and running the Mac agent: launchd, PATH and Docker credentials, logs, upgrades, public repos and fork PRs, known limits |
| [docs/cloud-sessions.md](docs/cloud-sessions.md) | Running a pull request's jobs on the machine of the coding agent that opened it: setup, the workflow line, who can run code there, limits |
| [docs/runner-images.md](docs/runner-images.md) | The amd64, arm64 and multi-arch runner images, arch selection on the Mac, image pulls, the weekly `actions/runner` rebuild, building and pushing from the Mac |
| [docs/troubleshooting.md](docs/troubleshooting.md) | Runbook: "runner exited before taking the job", "provision failed", unhealthy hosts, stuck queued runs, blocked image builds |
| [docs/relay.md](docs/relay.md) | Relay jobs, external `runs-on` providers, round-robin and monthly caps |
| [docs/development.md](docs/development.md) | Code layout, the wire contract, demo mode |

## Development

```
make build   # pnpm builds web/, go build embeds it
make test    # go test ./... + web typecheck
make dev     # Go on :9700 + Vite (HMR) on :5173
```

Needs Go 1.26+, Node 22+ and pnpm. See [docs/development.md](docs/development.md)
for the code layout, the wire contract and the demo mode.

## What is not verified (phase-0 spike, PRD §11)

- **exe.dev**: the exact `new` / `ls --json` response shapes, VM copy
  speed, and running a command in a fresh VM without waiting for SSH. The
  client speaks the documented HTTPS API and its commands are unit-tested;
  the spike confirms them against the real service.
- **Apple `container`**: boot time, flags and cache mounting on a real
  Mac. The agent's darwin VM manager is written but needs macOS 26 +
  Apple silicon to run. (The **OrbStack** path is verified: a Mac mini
  runs real GitHub jobs through it, with JIT runners, image pulls and the
  native arm64 image.)
- **Cloud sessions**: a real GitHub job in a Claude cloud session. The
  checklist is in [docs/cloud-sessions.md](docs/cloud-sessions.md#not-verified-yet).
- **GitHub**: JIT runner latency at scale. The Mac path has proven that
  the JIT flow works against real GitHub. The fake GitHub used in tests
  implements the endpoints tiny-ci calls.

Everything above this section is integration-tested with fakes;
everything in it needs an afternoon with the real services.
