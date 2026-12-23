# tiny-ci: PRD and design doc

**Your own GitHub Actions runners, one fresh machine per job.**

| | |
|---|---|
| Status | Draft 0.1, for review |
| Date | 6 December 2026 |
| Review copy | [Artifact version](https://claude.ai/artifact/XtE54SFuz7nGfy9VGdzJJ9) |

tiny-ci is a single Go app. It receives GitHub Actions jobs through a GitHub App, decides where each one runs (your Mac mini or an exe.dev sandbox), starts a brand-new VM for it, and deletes that VM when the job ends.

## Contents

1. [Summary](#1-summary)
2. [Goals and non-goals](#2-goals-and-non-goals)
3. [What using it looks like](#3-what-using-it-looks-like)
4. [How a job runs](#4-how-a-job-runs)
5. [Routing](#5-routing)
6. [Fresh instance per job](#6-fresh-instance-per-job)
7. [Public and private repos](#7-public-and-private-repos)
8. [Caching](#8-caching)
9. [Requirements](#9-requirements)
10. [Technical design](#10-technical-design)
11. [Milestones](#11-milestones)
12. [Success measures](#12-success-measures)
13. [Open decisions](#13-open-decisions)

---

## 1. Summary

You write `runs-on: tiny-ci` in a workflow. tiny-ci hears about the queued job, picks a place to run it from rules you set in a dashboard, boots a new VM there, and starts the official GitHub Actions runner inside with a one-job credential. The job's logs, checks and status stay in GitHub exactly as they are today. When the job finishes, the VM is destroyed. Nothing a job writes survives into the next job, except caches that tiny-ci controls.

### The six decisions this document proposes

1. **One Go binary, two modes.** `tiny-ci serve` is the control plane (webhooks, router, dashboard, SQLite). `tiny-ci agent` runs on the Mac mini and dials out to the control plane. Same layout as [release-hub](https://github.com/AshikNesin/release-hub): `srv/`, `db/` with sqlc, React UI embedded in the binary.
2. **Plain label, no relay job.** `runs-on: tiny-ci` is the whole integration. RelayRunner's extra relay job buys per-job routing and fallback to GitHub-hosted runners, at the cost of editing every workflow. That is deferred to a later phase.
3. **Every job gets a VM with its own kernel, used once.** On the Mac that is a local VM. On exe.dev it is a standalone sandbox VM created through their API. No job ever runs on the Mac's own macOS session.
4. **The runner is the unmodified `actions/runner`,** registered with a just-in-time (JIT) config that is valid for exactly one job and scoped to one repository.
5. **Routing depends on the repository and the label only,** not on the branch or the event. This keeps the public-repo story sound (see [section 7](#7-public-and-private-repos)).
6. **Caches are written only by trusted jobs.** A pull request from a fork can read a cache but can never change what the next build restores.

### What each reference contributes

| Reference | What tiny-ci takes from it | What it leaves out |
|---|---|---|
| [instabox CI](https://instabox.sh/docs/use-cases/ci) | The user experience: install an App, set a label, each job gets a fresh machine that is deleted afterwards. Snapshot labels for warm starts. A queue reason shown in the dashboard when a job waits. | Hosted fleet, plans and start limits. |
| [RelayRunner](https://github.com/relayrunner/relayrunner) | An ordered runner list with fallthrough. The outbound-connecting machine agent. JIT runner creation on the job's repository. Per-repo cache mounted into the job VM. Blocking the home LAN from job VMs. | The relay job, 20+ hosted providers, spend tracking against provider plans. |
| [release-hub](https://github.com/AshikNesin/release-hub) | Codebase shape: Go server, SQLite migrations, sqlc queries, embedded React UI, GitHub App created through the manifest flow, sealed secrets, single Docker image. | Nothing structural. |

## 2. Goals and non-goals

### Goals

- Run GitHub Actions jobs on hardware you already pay for, with `runs-on: tiny-ci` as the only workflow change.
- Give every job a new, single-use VM, on every backend.
- Be safe to point at public repositories, including pull requests from forks.
- Choose where jobs run from a dashboard, without commits.
- Make the second build of a repo much faster than the first.
- Stay small: one binary, one SQLite file, one person can operate it.

### Non-goals for v1

- A multi-tenant service for other people. One owner, one or a few GitHub accounts.
- Replacing or forking `actions/runner`.
- Windows jobs. GitLab, Buildkite or any non-GitHub CI.
- Billing, plans, usage invoices.
- Fallback to GitHub-hosted runners (needs the relay pattern, phase 5).
- Autoscaling a fleet of Macs. One agent per machine, a handful of machines.

## 3. What using it looks like

### One-time setup

1. **Deploy the control plane.** One Docker image or binary on any host with a public HTTPS URL. An exe.dev persistent VM works, since it comes with an HTTPS endpoint. GitHub needs to reach it for webhooks.
2. **Create and install the GitHub App.** Click "Connect GitHub" in the dashboard. tiny-ci registers its own App through GitHub's manifest flow (the same flow release-hub uses), then you install it on your account or organisation and choose repositories.
3. **Add places to run jobs.** exe.dev: paste a scoped API token. Mac mini: run `tiny-ci agent join <code>` once; it installs a launchd service and appears in the dashboard.
4. **Set the route.** A default is created for you: private repos go to the Mac mini first and overflow to exe.dev; public repos go to exe.dev only.

### In a workflow

```yaml
jobs:
  test:
    runs-on: tiny-ci            # default profile: Linux, 4 vCPU, 8 GB
    steps:
      - uses: actions/checkout@v4
      - run: go test ./...

  build-image:
    runs-on: tiny-ci-large      # a profile you defined in the dashboard
```

A label is `tiny-ci` or `tiny-ci-<profile>`. A profile is a named machine shape you define once: OS, architecture, CPU, memory, base image. Labels never name a backend. Where a profile runs is a dashboard decision, so you can move work between the Mac and exe.dev without touching any repository.

### Dashboard pages

| Page | What you do there |
|---|---|
| **Overview** | Jobs over time, pass rate, wait and run times, what is running now, how full each host is, recent failures. A checklist until the first job has run. |
| **Jobs** | Live list with search (repo, job, branch, profile, host) and filters for repository and result. Shows wait and run times. A side panel shows where one job's time went, its cache use and its timeline. A waiting job shows why it is waiting ("Mac mini full, overflow in 40 s"). Links to the run on GitHub. |
| **Router** | Ordered rules mapping repositories and profiles to backends, with fallback and per-backend limits. |
| **Backends** | Mac mini agents (online, slots in use, disk) and the exe.dev connection (running VMs, month-to-date spend, spend cap). |
| **Profiles and images** | Machine shapes, base image version, runner version, last rebuild, "rebuild now". |
| **Caches** | Per-repo cache size, last write, hit rate, "clear". |
| **Repositories** | Installed repos with their visibility and trust setting. Fork pull request policy per repo. |

## 4. How a job runs

```mermaid
flowchart LR
  subgraph GH["GitHub"]
    WJ["Workflow job<br/>runs-on: tiny-ci"]
    Q["Job queue<br/>waits for a matching runner"]
    RR["Runner record<br/>JIT, this repo, one job"]
  end

  subgraph CP["tiny-ci control plane"]
    WH["Webhook intake"]
    RT["Router (your rules)"]
    PV["Provisioner"]
    CM["Cache manager"]
    DB["Dashboard + SQLite"]
  end

  subgraph MAC["Mac mini (tiny-ci agent, dials out)"]
    VMA["Fresh VM, job A<br/>actions/runner, one job"]
  end

  subgraph EXE["exe.dev (HTTPS API)"]
    VMB["Fresh sandbox VM, job B<br/>actions/runner, one job"]
  end

  WJ --> Q
  Q -- "1 workflow_job: queued" --> WH
  WH --> RT --> PV
  PV -- "2 generate-jitconfig" --> RR
  PV -- "3 start VM" --> VMA
  PV -- "3 new VM" --> VMB
  VMA -- "4 runner connects out, takes one job" --> Q
  VMB -- "4 runner connects out, takes one job" --> Q
  Q -- "5 workflow_job: completed" --> WH
  PV -. "6 destroy" .-> VMA
  PV -. "6 destroy" .-> VMB
  CM --- PV
  DB --- RT
```

The control plane never touches job contents. It handles webhooks, mints a one-job runner credential, and creates and destroys VMs. The runner inside the VM talks to GitHub directly, outbound only.

1. **Job queued.** GitHub sends a `workflow_job` webhook with action `queued`. tiny-ci verifies the signature, drops duplicates by delivery ID, and ignores jobs whose labels do not start with `tiny-ci`.
2. **Route.** The router finds the first rule matching the repository and profile, then the first backend in that rule with a free slot. If none is free the job waits, with a reason shown in the dashboard.
3. **Mint the runner.** tiny-ci calls `POST /repos/{owner}/{repo}/actions/runners/generate-jitconfig`. The result is an encoded config for an ephemeral runner registered on that one repository.
4. **Provision.** The backend creates a new VM from the profile's warm image and starts `run.sh --jitconfig …` inside it. Cache is attached according to the job's trust level.
5. **Run.** The runner connects to GitHub and is handed a job. GitHub sends `in_progress` with the runner's name, which tells tiny-ci exactly which job landed in which VM.
6. **Tear down.** On `completed`, or when the runner process exits, tiny-ci saves cache if the job was allowed to write it, destroys the VM, and deletes the runner record if GitHub has not already.

```mermaid
sequenceDiagram
  autonumber
  participant GH as GitHub
  participant CP as Control plane
  participant BE as Backend (Mac agent / exe.dev)
  participant VM as Job VM

  GH->>CP: workflow_job queued (signed webhook)
  CP->>CP: verify, dedupe, route
  CP->>GH: generate-jitconfig (repo-scoped, ephemeral)
  GH-->>CP: encoded JIT config
  CP->>BE: create instance (profile, image, JIT, cache mode)
  BE->>VM: boot from warm image, attach cache
  VM->>GH: run.sh --jitconfig (outbound)
  GH-->>VM: assign one job
  GH->>CP: workflow_job in_progress (runner name)
  VM->>GH: steps, logs, result
  GH->>CP: workflow_job completed
  CP->>BE: save cache if trusted, then destroy
  BE->>VM: delete VM and disk
  CP->>GH: delete runner record if still present
```

> **One GitHub behaviour that shapes the design**
>
> GitHub does not let you pin a job to a specific runner. It gives a queued job to any idle runner whose labels match. So the VM created for job A may end up running job B if both ask for `runs-on: tiny-ci`.
>
> tiny-ci makes that harmless instead of fighting it. Runners are registered on a single repository, so a runner can only receive jobs from that repo. And routing depends only on repo and profile, so any two jobs that could swap would have been routed identically. The count of VMs matches the count of queued jobs; which one takes which does not matter.

## 5. Routing

The Router page is an ordered list. The first matching rule wins. Within a rule, backends are tried in order.

Example of the default rules (illustration, not a final UI):

| # | When | Run on | If full or offline | Cache |
|---|---|---|---|---|
| 1 | Repository is public | exe.dev sandbox | Wait | Read only for fork PRs |
| 2 | `ashiknesin/release-hub`, profile `large` | exe.dev sandbox, 8 vCPU | Wait | Read and write |
| 3 | Any private repository | Mac mini (3 slots) | exe.dev after 60 s | Read and write |

```mermaid
flowchart TD
  J["Queued job<br/>repo + profile"] --> R1{"Rule 1<br/>public repo?"}
  R1 -- yes --> E1["exe.dev sandbox"]
  R1 -- no --> R2{"Rule 2<br/>release-hub + large?"}
  R2 -- yes --> E2["exe.dev, 8 vCPU"]
  R2 -- no --> R3{"Rule 3<br/>private repo"}
  R3 --> M{"Mac mini<br/>free slot?"}
  M -- yes --> MV["Mac mini VM"]
  M -- "no, after 60 s" --> E3["exe.dev sandbox"]
  E1 & E2 & E3 --> C{"exe.dev under<br/>spend + concurrency cap?"}
  C -- yes --> RUN["Create VM"]
  C -- no --> W["Wait, reason shown in dashboard"]
  MV --> RUN
```

### Rule inputs

- **Match:** repository (exact or glob such as `ashiknesin/*`), visibility (public or private), profile.
- **Backends, in order:** each with a concurrency limit. exe.dev also takes a monthly spend cap; when the cap is reached it is skipped.
- **Overflow wait:** how long a job waits for the preferred backend before trying the next. Zero means overflow immediately.
- **Health:** an offline agent, or a backend that failed to provision three times in a row, is skipped and retried with backoff.

### Cloud sessions come first

A coding agent's cloud session can attach its own machine for its own pull request. A job labelled `tiny-ci-pr-<number>` (or `tiny-ci-<profile>-pr-<number>`) goes to the session attached for that repository and branch before the rules are read; without one it follows the rules as if it said `tiny-ci`. It is the one place where placement depends on the branch, and it is safe only because the runner carries the pull request's own label, refuses any other job before its first step, and is destroyed if a stranger's job takes it. See [docs/cloud-sessions.md](docs/cloud-sessions.md).

### Two limits to know about

- **Architecture.** The Mac mini is arm64. If exe.dev VMs are x86-64 (to confirm in the spike), a Linux job that overflows from the Mac to exe.dev changes CPU architecture. Each profile declares its architecture, and fallback only considers backends that can provide it. A profile can say "either" for jobs that do not care, such as `go test` or `npm test`.
- **No GitHub-hosted fallback with a plain label.** A job that says `runs-on: tiny-ci` can only be picked up by a runner carrying that label. If every backend is down, the job stays queued (GitHub cancels it after 24 hours). Falling through to `ubuntu-latest` needs RelayRunner's relay-job pattern, planned as an opt-in in phase 5.

## 6. Fresh instance per job

Both backends implement one small Go interface: create an instance from an image, run the runner in it, report when it exits, destroy it. Everything else in the system is backend-agnostic.

| | Mac mini | exe.dev |
|---|---|---|
| **Instance** | A Linux VM with its own kernel, started by the agent. Proposed: Apple's `container` tool, which runs each container in its own lightweight VM and boots GitHub's `actions-runner` image directly. RelayRunner uses the same approach. Needs Apple silicon and macOS 26. | A standalone VM: `new --sandbox --name=tci-<job> --tag=tiny-ci` sent to `POST https://exe.dev/exec`. Billed by the second. Their docs claim about one second to create. |
| **Warm image** | A local OCI image built from GitHub's runner image plus your toolchains. | A stopped golden VM that each job copies with `cp <golden> --standalone`. Copy speed to confirm in the spike. |
| **Starting the runner** | Agent passes the JIT config as an environment variable to the VM's entrypoint. | Control plane runs the start command over exe.dev's run-on-VM API or SSH. |
| **Network** | Each slot gets its own virtual network. A `pf` rule set blocks job VMs from your home LAN and from each other. Internet egress allowed. | Public egress by default. exe.dev's `--egress` flag is available for locked-down profiles. |
| **Limits** | CPU and memory per profile. Slots = how many VMs the Mac runs at once. | 1 to 16 vCPU, 2 GB per vCPU. Concurrency and monthly spend caps set in tiny-ci. |
| **Teardown** | VM and its writable disk deleted. Agent runs as an unprivileged macOS user. | `rm tci-<job>` deletes the VM and its disk. |
| **macOS jobs** | Phase 5: macOS guest VMs with Tart, cloned from a golden image. Apple's licence allows two macOS VMs per Mac. | Not available. |

```mermaid
flowchart LR
  subgraph Host["Mac mini host (macOS)"]
    AG["tiny-ci agent<br/>unprivileged user, launchd"]
    PF["pf firewall<br/>blocks LAN + cross-slot"]
    CACHE[("Per-repo cache<br/>APFS clones")]
    subgraph S1["Slot 1 network"]
      V1["Linux VM<br/>actions/runner"]
    end
    subgraph S2["Slot 2 network"]
      V2["Linux VM<br/>actions/runner"]
    end
  end
  CPL["Control plane"] <-- "WebSocket, outbound from Mac" --> AG
  AG -- "create / destroy" --> V1 & V2
  CACHE -. "clone mounted" .-> V1 & V2
  V1 & V2 -- "egress via" --> PF --> NET(("Internet / GitHub"))
  PF -. "blocked" .-> LAN["Home LAN (denied)"]
```

### Things that must never happen

- A job running directly on the Mac's host OS. If the VM tool is missing or broken, the agent reports itself unhealthy and takes no jobs. There is no "run on host" fallback.
- A VM running a second job. The runner is ephemeral and exits after one job; the VM is destroyed even if the runner is somehow still alive.
- A VM outliving its job. A reaper destroys any instance older than the profile's maximum job time (default 60 minutes; GitHub's own ceiling is 6 hours), any instance whose runner did not take a job within 10 minutes, and any exe.dev VM tagged `tiny-ci` that the database does not know about.

## 7. Public and private repos

GitHub advises against self-hosted runners on public repositories because a pull request from a stranger can run arbitrary code on your machine, and a persistent runner keeps whatever that code leaves behind. tiny-ci removes the "persistent" part entirely and contains the "arbitrary code" part in a throwaway VM. What remains is covered below.

| Threat | Control |
|---|---|
| A job leaves malware or stolen tokens for the next job | Single-use VM. Nothing persists except caches, and only trusted jobs write those. |
| A job escapes to the Mac mini or your home network | Hardware-virtualised VM with its own kernel. LAN blocked by firewall. Agent runs unprivileged. By default public repos never run on the Mac at all. |
| A fork PR poisons a cache that a release build later restores | Fork PR jobs get a read-only cache snapshot. Only jobs on the default branch (or branches you list) save cache. Decided from GitHub's webhook, not from anything the job reports. |
| A runner credential leaks from a VM | JIT config works for one job on one repository and is useless after the job starts. No registration token or App key ever enters a VM. |
| A public repo's job lands on a runner meant for a private repo | Runners are registered on the repository, not the organisation. GitHub will not offer them jobs from any other repo. |
| A fork edits the workflow to ask for a bigger or different machine | Labels select a profile, never a backend. The router applies the repo's rule after reading the label, and a repo can restrict which profiles it may use. |
| Fork PRs burn exe.dev spend or mine crypto | Per-repo concurrency limit, monthly spend cap, maximum job time. Recommend GitHub's "require approval for all outside collaborators" setting; the Repositories page shows whether it is on. |
| Someone forges webhooks to make tiny-ci create VMs | HMAC signature check on every delivery. Replays dropped by delivery ID. The repository must belong to a known installation. |
| The control plane itself is compromised | App private key and exe.dev token sealed at rest with a key from the environment (release-hub's `aes:` scheme). App permissions kept minimal: no access to code, pull requests or secrets. |
| A repo is switched from private to public | tiny-ci subscribes to the `repository` event and re-evaluates routing immediately. Visibility is also re-read when each job is routed. |

### Why routing ignores the branch and the event

It is tempting to say "pushes to main run on the Mac, fork PRs run on exe.dev" inside one repo. Because GitHub hands jobs to any matching runner, a fork PR job could then take the Mac VM that was started for a push. So trust is set per repository: a public repo is treated as untrusted for placement, whatever the event. Cache writes can safely depend on the branch because that decision is made after GitHub reports which job actually landed in which VM.

### Fork pull request policy, per repository

| Setting | Behaviour | Default for |
|---|---|---|
| **Sandbox** | Runs on exe.dev only, read-only cache, strict time limit. | Public repos |
| **Refuse** | No VM is created. The job stays queued in GitHub and the dashboard shows "refused: fork PR". Optionally tiny-ci cancels the run (needs one more App permission). | Private repos |
| **Allow** | Treated like any other job in the repo. For private repos where forks are collaborators. | None |

A fork PR's author writes its `runs-on`, and GitHub gives a job to any runner that has the labels it asks for, so no runner label can keep a fork PR job off a Mac runner started for another job in the same repository. Sandbox and Refuse are therefore enforced per repository: the first time tiny-ci sees a fork PR job in a repo whose policy is not Allow, it records it, withdraws any idle Mac runners of that repo, and from then on routes all of the repo's jobs away from the Mac (the Repositories page shows "runs fork PRs: kept off the Mac"). As a safety net, a fork PR job that still lands on a Mac runner (one that was already waiting when the first fork job appeared) has its VM destroyed as soon as GitHub reports it, and the GitHub job fails. A job whose run details cannot be read is treated as a fork for this check.

## 8. Caching

A fresh VM per job normally means a cold start every time. These layers bring the speed back, in the order they will be built.

| Layer | What it saves | How it works | Priority |
|---|---|---|---|
| **1. Warm image** | Installing the runner, language toolchains, common Docker images. | One base image per profile, built from a Dockerfile-like recipe in the dashboard. Rebuilt weekly and on demand. The weekly rebuild also keeps `actions/runner` current: GitHub stops sending jobs to runners more than 30 days behind. | P0 |
| **2. Repo cache** | Dependency downloads and build caches: Go module and build cache, npm, pnpm, Cargo, Gradle, pip. | One cache directory per repo, mounted at a fixed path. The image sets `GOMODCACHE`, `GOCACHE`, `npm_config_cache`, `CARGO_HOME` and friends to point into it. No workflow changes needed. | P0 |
| **3. Docker layers** | Image pulls and `docker build` layers. | A pull-through registry mirror on the Mac. A per-repo Docker data disk attached to the VM for trusted jobs. | P1 |
| **4. actions/cache** | Existing `actions/cache` and `setup-*` cache steps. | These keep working against GitHub's own cache service with no effort, just slower than local. A local drop-in cache server is possible but needs investigation into how the runner resolves the cache URL. | P2 |

```mermaid
flowchart LR
  subgraph Start["Job start"]
    IMG["Warm image<br/>(per profile)"] --> VM["Fresh VM"]
    CUR[("Repo cache<br/>current")] -- "Mac: APFS clone<br/>exe.dev: download archive" --> VM
  end
  VM --> JOB["Job runs"]
  JOB --> T{"Trusted?<br/>allowed branch,<br/>not a fork,<br/>succeeded"}
  T -- yes --> SAVE["Clone / archive becomes<br/>new current cache"] --> CUR
  T -- no --> DROP["Discard copy"]
  SAVE --> DEL["Destroy VM"]
  DROP --> DEL
```

### Repo cache mechanics

- **On the Mac:** the cache lives on the host. Each job gets a copy-on-write clone of the repo's current cache (APFS clones are instant and take no extra space until written). When a trusted job succeeds, its clone becomes the new current cache. An untrusted or failed job's clone is thrown away.
- **On exe.dev:** the cache is a compressed archive in object storage (S3 or R2, the same S3 client release-hub already uses). A runner job-started hook downloads and unpacks it. After a trusted job, the control plane pulls the directory out of the VM and uploads it before destroying the VM. If `cp` turns out to be fast, a per-repo golden VM replaces the archive.
- **Size control:** a cap per repo (default 10 GB) and a total cap per backend. Least recently used repos are evicted first. Caches unused for 14 days are deleted.
- **Trust rule:** a job may write cache only when the `in_progress` webhook shows it runs on an allowed branch and is not from a fork. Everything else reads.
- **Concurrency:** two trusted jobs finishing together do not merge. The later one wins. Simple, and correct for content-addressed caches like Go's and pnpm's.

## 9. Requirements

P0 = needed for v1. P1 = soon after. P2 = later.

| ID | Requirement | Pri |
|---|---|---|
| GH-1 | Create the GitHub App from the dashboard with the manifest flow. Store the private key sealed. | P0 |
| GH-2 | Receive and verify `workflow_job`, `installation`, `installation_repositories` and `repository` webhooks. Process each delivery once. | P0 |
| GH-3 | Create repo-level JIT runners. Delete runner records that were never used. | P0 |
| GH-4 | Recover from missed webhooks: on start and every few minutes, check the App's failed deliveries and redeliver them. | P0 |
| GH-5 | Organisation-level runners with runner groups, for orgs that disable repo-level runners. | P2 |
| RUN-1 | Every job runs in a new VM that is destroyed afterwards, on every backend. | P0 |
| RUN-2 | exe.dev backend: create, start runner, destroy, list by tag. | P0 |
| RUN-3 | Mac backend: agent with outbound connection, Linux VMs, slot limit, LAN firewall. | P0 |
| RUN-4 | Reaper for stuck, idle and orphaned instances. | P0 |
| RUN-5 | Profiles: named machine shapes selected by `tiny-ci-<profile>`. | P0 |
| RUN-6 | macOS guest jobs on the Mac mini. | P2 |
| RT-1 | Ordered routing rules on repo, visibility and profile, with ordered backends and overflow wait. | P0 |
| RT-2 | Backend health tracking and automatic skip with backoff. | P0 |
| RT-3 | Monthly spend cap and concurrency cap for exe.dev. | P1 |
| RT-4 | Opt-in relay job for per-job routing and GitHub-hosted fallback. | P2 |
| SEC-1 | Public repos default to exe.dev only. Running them on the Mac needs an explicit per-repo switch with a warning. | P0 |
| SEC-2 | Fork PR policy per repo: sandbox, refuse or allow. | P0 |
| SEC-3 | Cache writes only from trusted jobs, decided from webhook data. | P0 |
| SEC-4 | Dashboard sign-in. Agent tokens stored hashed and revocable. Audit log of settings changes. | P0 |
| CA-1 | Warm image per profile with scheduled rebuild and runner version tracking. | P0 |
| CA-2 | Per-repo dependency cache on both backends with size caps and eviction. | P0 |
| CA-3 | Docker layer cache and registry mirror. | P1 |
| UI-1 | Jobs page with live state, wait reason, placement, timings and cache result. | P0 |
| UI-2 | Router, Backends, Profiles, Caches and Repositories pages. | P0 |
| UI-3 | Notification when a backend goes offline or a job has waited too long. | P1 |
| UI-4 | MCP server and bearer API, as in release-hub. | P2 |

## 10. Technical design

### Codebase layout

```text
cmd/tiny-ci/main.go        # serve | agent | version
srv/                       # control plane (HTTP, same style as release-hub)
  server.go routes.go auth.go secrets.go spa.go
  github_app.go            # manifest flow, installation tokens
  github_webhook.go        # verify, dedupe, enqueue
  github_runners.go        # generate-jitconfig, delete runner
  router.go                # rules to placement, pure and table-tested
  scheduler.go             # job state machine, reaper, reconcile loop
  agent_hub.go             # WebSocket endpoint for Mac agents
  api_v1.go api_v1_handlers.go
backend/
  backend.go               # the Backend interface
  exedev/                  # HTTPS API client
  remote/                  # proxies Backend calls to an agent
agent/                     # runs on the Mac
  agent.go vm_container.go firewall.go cache_apfs.go launchd.go
cache/                     # trust rule, eviction, S3 archive store
db/                        # migrations, queries, sqlc output
web/                       # React UI, embedded with go:embed
```

### Backend interface

```go
type Backend interface {
    Capacity(ctx context.Context) (free, total int, err error)
    Create(ctx context.Context, spec InstanceSpec) (Instance, error) // profile, image, JIT config, cache mode
    Wait(ctx context.Context, id string) (ExitStatus, error)         // runner process exited
    Destroy(ctx context.Context, id string) error                    // idempotent
    List(ctx context.Context) ([]Instance, error)                    // for orphan sweeps
}
```

### Component view

```mermaid
flowchart TB
  subgraph bin["tiny-ci binary"]
    direction TB
    subgraph serve["tiny-ci serve"]
      HTTP["HTTP server<br/>routes, auth, SPA"]
      WHK["github_webhook"]
      APP["github_app + github_runners"]
      ROU["router (pure)"]
      SCH["scheduler<br/>state machine, reaper, reconcile"]
      HUB["agent_hub (WebSocket)"]
      CCH["cache"]
      SQL[("SQLite via sqlc")]
      UI["web/ (embedded React)"]
    end
    subgraph agentmode["tiny-ci agent"]
      AGT["agent"]
      VMC["vm_container"]
      FW["firewall (pf)"]
      APFS["cache_apfs"]
    end
  end

  GitHub(("GitHub")) -- webhooks --> WHK
  APP -- REST --> GitHub
  WHK --> SCH
  SCH --> ROU
  SCH --> APP
  SCH -- "Backend interface" --> EXEB["backend/exedev"]
  SCH -- "Backend interface" --> REM["backend/remote"]
  REM --> HUB
  HUB <-- WebSocket --> AGT
  AGT --> VMC & FW & APFS
  EXEB -- "POST /exec" --> EXE(("exe.dev"))
  SCH --> CCH
  SCH & ROU & CCH & HTTP --> SQL
  HTTP --> UI
```

### GitHub App permissions

| Permission | Level | Used for |
|---|---|---|
| Metadata | Read | Repository names and visibility. |
| Actions | Read | Job details for the dashboard. Write only if "cancel refused runs" is turned on. |
| Administration | Read and write | Creating and deleting each job's runner on its repository. GitHub offers no narrower permission for repo-level runners. |

Nothing on contents, pull requests, issues, secrets or workflows. Administration write is a strong permission, which is one reason the App is your own private App created through the manifest flow, with its key sealed on your server.

### Job states

```mermaid
stateDiagram-v2
  [*] --> queued
  queued --> refused: policy (e.g. fork PR)
  queued --> waiting: no free slot
  waiting --> routed: slot frees / overflow timer
  queued --> routed
  routed --> provisioning
  provisioning --> queued: provision_failed (try next backend)
  provisioning --> runner_online
  runner_online --> cleaned: idle 10 min, destroy + delete runner
  runner_online --> running: in_progress webhook
  running --> completed: completed webhook / runner exit
  completed --> cleaned: cache saved if trusted, VM destroyed
  refused --> [*]
  cleaned --> [*]
```

All transitions are rows in SQLite, so a control plane restart resumes where it stopped. A reconcile loop runs every 30 seconds: it compares queued jobs with live instances per repo and profile, starts what is missing, and destroys what is surplus.

### Data model

| Table | Holds |
|---|---|
| `github_app`, `installations`, `repos` | The App, where it is installed, and per-repo settings: visibility, fork policy, allowed profiles, cache-write branches. |
| `backends`, `agents` | exe.dev connection and Mac agents: sealed token or hashed agent token, slots, health, last seen. |
| `profiles`, `images` | Machine shapes and the built image per profile and backend, with runner version. |
| `session_keys`, `ci_sessions` | Hashed keys cloud sessions attach with, and the sessions themselves (each is also a `backends` row of kind `session`). |
| `routes` | Ordered rules: match fields, backend order, overflow wait, caps. |
| `jobs`, `instances` | One row per GitHub job and one per VM, with state, timings, runner name and the link between them. |
| `caches` | Per repo and backend: location, size, last write, last use. |
| `deliveries`, `audit_log` | Webhook delivery IDs for dedupe. Settings changes. |

```mermaid
erDiagram
  installations ||--o{ repos : has
  repos ||--o{ jobs : runs
  repos ||--o{ caches : owns
  profiles ||--o{ images : "built as"
  profiles ||--o{ jobs : "requested by label"
  backends ||--o{ agents : "Mac backend has"
  backends ||--o{ instances : hosts
  backends ||--o{ caches : stores
  routes }o--o{ backends : "ordered list"
  jobs |o--o| instances : "landed in"
```

### Agent protocol

- The agent opens one WebSocket to the control plane over TLS and authenticates with its token. The Mac needs no inbound ports and no public address.
- Messages are small JSON frames: `hello` (version, slots, VM tool status), `create`, `created`, `exited`, `destroy`, `heartbeat`.
- If the connection drops, running jobs continue, since the runner talks to GitHub directly. The agent reconnects and reports what it has. Jobs waiting for that agent overflow by the normal rule.
- The JIT config is sent to the agent only at `create` time and is never written to disk on the Mac.

### Deployment

Control plane: single static binary or Docker image, `/data` volume with `db.sqlite3`, config through flags and environment variables, as in release-hub. Agent: the same binary, installed as a launchd service under a dedicated macOS user.

## 11. Milestones

| Phase | Scope | Done when |
|---|---|---|
| **0. Spike** | By hand: mint a JIT config, start the runner in an exe.dev sandbox and in an Apple `container` VM. Measure create and copy times. Confirm exe.dev architecture and the run-on-VM API. | One job runs green on each backend. Open technical questions in this doc are answered. |
| **1. First job** | Control plane skeleton, GitHub App manifest flow, webhook intake, exe.dev backend, reaper, a plain Jobs page. | `runs-on: tiny-ci` works end to end on a private repo with no manual steps. |
| **2. Mac and router** | Agent, Mac VM backend, firewall, profiles, routing rules with overflow, Router and Backends pages. | Private jobs prefer the Mac and overflow to exe.dev when it is full or offline. |
| **3. Caching** | Warm image builds, per-repo cache on both backends, trust rule, Caches page. | Second build of release-hub is at least 2x faster than the first. |
| **4. Public repos** | Fork PR policy, visibility change handling, spend and concurrency caps, webhook redelivery, audit log, security review. | A test public repo takes a hostile fork PR and nothing persists or escapes. |
| **5. Later** | Docker layer cache, macOS guests, relay job with GitHub-hosted fallback, notifications, MCP and API. | Picked individually. |

## 12. Success measures

| Measure | Target |
|---|---|
| Time from job queued to first step running, median | Under 20 seconds on both backends |
| Same, 95th percentile, when a slot is free | Under 45 seconds |
| Build time with a warm cache compared with a cold one | At least 2x faster on release-hub's Go and web build |
| VMs that ran more than one job | Zero, checked by an invariant test and a dashboard counter |
| Instances alive 10 minutes after their job ended | Zero |
| Jobs lost to a missed webhook | Zero over a month of normal use |
| Workflow changes needed to adopt | One line per job |

The timing targets are goals to test in the spike, not measurements.

## 13. Open decisions

**Q1. What does "official GA runner" mean?** Read here as the official `actions/runner` program running inside each VM. The other reading is GitHub-hosted runners as a third place to send jobs.
*If the second, the relay job moves from phase 5 into v1, and workflows need an extra job each. It is the only way GitHub allows a job to fall through to `ubuntu-latest`.*

**Q2. macOS jobs (Xcode, iOS) in v1, or only Linux jobs on the Mac?**
*Proposed: Linux only. It keeps one VM path on the Mac and covers Go, Node and Android builds. macOS guests are a separate, slower-booting path.*

**Q3. Personal account, organisation, or both?**
*Proposed: repo-level runners everywhere, which works for both. Org-level runner groups only matter if an org has disabled repo-level runners.*

**Q4. Should public repos ever run on the Mac mini?**
*Proposed: off by default, with a per-repo switch. The VM boundary is strong, but the Mac sits on your home network and exe.dev does not.*

**Q5. Where will the control plane live?** It needs a public HTTPS address for webhooks.
*Proposed: a small persistent exe.dev VM, like release-hub. Running it on the Mac mini would need a tunnel and ties CI availability to your home connection.*

**Q6. Which architecture should plain `tiny-ci` mean?**
*Proposed: "either" by default so jobs can overflow freely, plus `tiny-ci-arm64` and `tiny-ci-amd64` profiles for jobs that build native binaries or Docker images. Depends on what exe.dev offers.*

**Q7. Is object storage (S3 or R2) acceptable for the exe.dev cache?**
*Proposed: yes, with a bucket you already have. The alternative is a golden VM per repo, which costs storage on exe.dev and depends on copy speed.*

### Technical unknowns the spike must settle

- **exe.dev:** CPU architecture, real create and `cp` times, how to run a command in a new VM without waiting for SSH, whether a copied VM starts cleanly with a different JIT config, API rate limits.
- **Apple `container`:** boot time with GitHub's runner image, Docker inside the VM, mounting a host cache directory, per-slot network isolation. Fallback choice if it disappoints: Tart Linux VMs.
- **GitHub:** how quickly a JIT runner is offered a queued job in practice, and behaviour when a personal account has many repos each with short-lived runner records.

---

*Sources read for this draft: instabox CI docs, relayrunner.dev docs and the relayrunner/relayrunner repository (pick-runner architecture, isolated job code), exe.dev docs, and the AshikNesin/release-hub repository. Statements about exe.dev and Apple's container tool come from their documentation and have not been tested yet.*
