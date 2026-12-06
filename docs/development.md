# Development

## Layout

```
cmd/tiny-ci/       one binary: serve | agent | join | version
srv/               the control plane
  server.go        Server, Options, New(), Serve()
  routes.go        THE route table (used by Serve and tests; no drift)
  auth.go          sessions, admin password, audit
  api_v1.go        UI API: envelope, session guard, route registration
  api_v1_handlers.go UI API handlers (wire types: web/src/lib/types.ts)
  github_app.go    manifest flow, install flow, disconnect
  github_client.go app JWTs, installation tokens, JIT runners, run details
  github_webhook.go verify, dedupe, dispatch (workflow_job et al.)
  router.go        rules → placement, pure and table-tested
  scheduler.go     job state machine, reaper, reconcile, backend health
  agent_hub.go     WebSocket endpoint for Mac agents
  agent_join.go    POST /api/agent/join (one-time code → token)
  secrets.go       aes:/plain: sealed secrets (TINY_CI_SECRET_KEY)
  spa.go           embedded UI serving
  dev.go           demo mode (fake GitHub + fake VMs; never in production)
backend/
  backend.go       the Backend interface + Spec (JIT config: a secret)
  exedev/          exe.dev HTTPS API client (spike-pending shapes)
  remote/          drives a Mac agent through the hub as a Backend
  fake/            in-memory backend for tests and -demo
agent/             the Mac side: dial-out loop, VM managers, join, launchd
db/                migrations + sqlc queries; db/dbgen is generated
web/               React UI on the vendored groot shell, embedded at build
```

## The pipeline

A `workflow_job: queued` webhook (HMAC-verified, deduped by delivery id)
inserts the job; the run's event/branch/fork is fetched from GitHub (the
trust decisions never read anything a job reports). The scheduler's
`place()` pass routes queued/waiting jobs through the pure `route()`
function: first matching rule, ordered backends, overflow waits, per-rule
slot limits, architecture and public-repo placement (SEC-1). Provisioning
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

Same stack as release-hub: React + Vite on the vendored groot kit and
shell (sidebar, ⌘K, settings, theme), polling `/api/v1` with react-query
(jobs every 2 s, backends 5 s, the rest 15 s). The shell's auth store is
the password-only single-admin override. `make dev` runs the Go API on
:9700 and Vite on :5173 (proxying /api, /webhook and /health).

The wire contract is `web/src/lib/types.ts`; change it together with
`srv/api_v1_handlers.go`. The envelope is the groot shell's:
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
