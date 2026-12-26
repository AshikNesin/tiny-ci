# Development

## Layout

```
cmd/tiny-ci/       one binary: serve | agent | join | version
srv/               the control plane
  server.go        Server, Options, New(), Serve()
  routes.go        THE route table (used by Serve and tests; no drift)
  auth.go          sessions, admin password (throttled), audit
  ratelimit.go     per-client token bucket for password guesses
  api_v1.go        UI API: envelope, session guard, route registration
  api_v1_handlers.go UI API handlers
  wire.go          the payload types (twins of web/src/lib/types.ts, test-enforced)
  github_app.go    manifest flow, install flow, disconnect
  github_client.go app JWTs, installation tokens, JIT runners, run details
  github_webhook.go verify, dedupe, dispatch (workflow_job et al.)
  router.go        rules → placement, pure and table-tested
  placement.go     one placement pass: occupancy snapshot + pure decide()
  backends.go      backend registry: rows → live Backend clients, rebuilt on change
  repos.go         repo normalisation + upsert (visibility, fork-policy defaults)
  trust.go         pure trust rules: cache writes (forks never write), job ceilings
  ledger.go        the only writer of jobs.state: allowed edges + compare-and-set
  scheduler.go     job lifecycle, reaper, reconcile, backend health
  agent_hub.go     WebSocket endpoint for Mac agents
  agent_join.go    POST /api/agent/join (one-time code → token)
  labels.go        runs-on labels: tiny-ci[-<profile>][-pr-<number>], tiny-ci-relay, tiny-ci-r-<id>
  relay.go         zero-minute relay: runner protocol, pick, outputs.runner
  providers.go     external drop-in GHA providers, presets, monthly usage
  runner_protocol.go  JIT decode + Actions runner protocol client
  sessions.go      cloud sessions: keys, attach, matching, retirement
  secrets.go       aes:/plain: sealed secrets (TINY_CI_SECRET_KEY)
  spa.go           embedded UI serving
  dev.go           demo mode (fake GitHub + fake VMs; never in production)
backend/
  backend.go       the Backend interface + Spec (JIT config: a secret)
  exedev/          exe.dev HTTPS API client (spike-pending shapes)
  remote/          drives a Mac agent through the hub as a Backend
  fake/            in-memory backend for tests and -demo
agent/             the Mac side: dial-out loop, VM managers, join, launchd;
                   session*.go + vm_docker.go: `tiny-ci session` in a cloud session
db/                migrations + sqlc queries; db/dbgen is generated
web/               React UI on the vendored groot shell, embedded at build
```

## The pipeline

A `workflow_job: queued` webhook (HMAC-verified, deduped by delivery id)
inserts the job; the run's event/branch/fork is fetched from GitHub (the
trust decisions never read anything a job reports). The scheduler's
`place()` pass routes queued/waiting jobs through the pure `route()`
function: first matching rule, ordered backends, overflow waits, per-rule
slot limits, architecture, public-repo placement (SEC-1) and the fork
sandbox (a sandboxed fork PR only ever lands on exe.dev). Each pass loads
one occupancy snapshot (`placement.go`); the decision per job is pure and
the pass reserves slots as it places, so one tick never oversubscribes. Provisioning
mints a repo-scoped JIT runner (one job, one repository), creates a VM
through the backend's interface, and records `runner_online`.
`in_progress` names the runner that took the job and decides the cache
trust (`read-write` only on allowed branches, never for forks).
`completed` tears down: cache bookkeeping, VM destroyed, runner record
deleted, `cleaned`. A reaper destroys anything that outlives its job
(10-min idle runners, per-profile ceilings, orphans the database does not
know about), and a reconcile loop resyncs installations and redelivers
failed webhooks. Every transition is a row in SQLite (`jobs` +
`job_events`), so a restart resumes.

## The UI

The dashboard calls the places jobs run (a Mac mini, an exe.dev account)
**hosts**; the code, database and API call them backends (`backend.Backend`,
the `backends` table, `/api/v1/backends`). "Runner" always means GitHub's
one-job runner inside a VM.

Same stack as release-hub: React + Vite on the vendored groot kit and
shell (⌘K, settings, theme) under its own top bar (`components/TopNav.tsx`), polling `/api/v1` with react-query
(jobs every 2 s, hosts and cloud sessions 5 s, the Overview's longer job list 10 s, the
rest 15 s). A job's result in words (`passed`, not the scheduler's
`cleaned`) comes from `outcome` in `web/src/lib/jobs.ts`. The shell's auth store is
the password-only single-admin override. `make dev` runs the Go API on
:9700 and Vite on :5173 (proxying /api, /webhook and /health).

The wire contract is `web/src/lib/types.ts`; change it together with
`srv/wire.go` (`TestWireContract` compares their field names). The envelope is the groot shell's:
`{success, data}` / `{success: false, error: {code, message}}`, with
`SESSION_INVALID` on 401 signing the UI out.

## Demo mode

`make demo` (`tiny-ci serve -demo`) runs the real pipeline against fakes:
a fake GitHub API (installation tokens, JIT config, run details, runner
deletion), a fake exe.dev (per-job timers instead of VMs), a real
in-process agent with fake VMs connected through the real hub, and a
simulator that sends signed webhooks through the real intake. It exists so
the dashboard can be developed and demoed without credentials; nothing in
srv/dev.go runs in production mode.

Without `-db`, `-demo` uses a scratch database in the OS temp dir. The demo
marks the database it creates and refuses to seed one that already has an
admin password or GitHub App it did not make, so pointing `-demo` at a real
database cannot overwrite it.

## Security notes

- Password sign-in and password change are throttled per client (5
  attempts, then one every 12 s; 429 with Retry-After).
- `/api/v1` refuses cross-site requests (Origin/Sec-Fetch-Site), and every
  response carries nosniff, frame-deny, a restrictive CSP and, behind
  https, HSTS.
- First-run setup and GitHub App registration are claimed atomically: a
  racing second request is refused, never silently overwrites the first.
- A fork PR under the sandbox policy runs on exe.dev only, read-only cache,
  with a 15-minute ceiling.
- Changing the password keeps the current browser signed in and revokes
  every other session.
- The JIT runner config reaches a Mac VM through a 0600 env file, never a
  process argument; the file is removed when the VM stops.
- Agent frames are scoped to the backend whose token sent them, so one Mac
  cannot answer for another's VMs.

## Tests

`go test ./...` covers: the pure router (tables: matching, overflow,
eligibility, per-rule slots), the exe.dev client (command builders, ndjson
parsing, tolerant reply shapes — against a fake exe.dev HTTP server), and
the end-to-end pipeline in srv/integration_test.go: signed webhooks →
scheduler → JIT minting against a fake GitHub → provisioning (fake
backend or a real agent over the real hub) → in_progress/completed →
teardown, plus fork refusal, public-repo placement, cache trust, webhook
signature/dedupe, backend health recovery and the Jobs API.

## sqlc

After changing db/migrations or db/queries:

```
cd db && go tool github.com/sqlc-dev/sqlc/cmd/sqlc generate
```

(`go generate ./db` from the root works too.) Never hand-edit db/dbgen.
