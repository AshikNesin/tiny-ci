# Agent Instructions

tiny-ci: a Go control plane (srv/, SQLite) with a React UI (web/) embedded
into one binary, plus a Mac-side agent (agent/). The product spec is
PRD.md; the conventions come from release-hub (same author).

- Build: `make build` (pnpm builds web/, then go build embeds web/dist).
  Test: `make test` (go test ./... and the UI typecheck).
- Demo: `make demo` — the real pipeline with a fake GitHub, fake VMs and
  an in-process agent; sign in with "demo-password".
- The UI uses groot's kit and shell, vendored in `web/vendor/groot/` and
  synced from groot-go (below). The only tiny-ci overrides there are
  `shell/src/store/auth.ts` (single admin password) and
  `shell/src/pages/settings/sections.tsx` (types only).
- Follow groot's design rules in web/src: semantic colour tokens only
  (`text-success`, `bg-muted`, …, never raw palette classes), `Text` /
  typography classes instead of ad-hoc text sizes, `PageLayout` for every
  routed page, `useAction` for mutations (confirm + toast + invalidate).
- The UI talks only to `/api/v1` (srv/api_v1.go), which uses the groot
  shell envelope. Change `srv/wire.go` and `web/src/lib/types.ts` together:
  types.ts is the wire contract, and `srv/wire_test.go` fails when the two
  disagree on a field name.
- db/ holds migrations + sqlc queries; regenerate with
  `go tool github.com/sqlc-dev/sqlc/cmd/sqlc generate` from db/ (or
  `go generate ./db`) after touching either. Never hand-edit db/dbgen.
- The scheduler (srv/scheduler.go) owns the job state machine; the router
  (srv/router.go) is pure and table-tested — keep it that way. Backends
  implement backend.Backend; the JIT config is a secret: never persist or
  log it.
- Cloud sessions (srv/sessions.go, agent/session*.go, docs/cloud-sessions.md)
  run a pull request's jobs on its coding agent's machine. Only the
  session's own repo + branch may ever run there: `sessionOwns` on the
  server and the hook in agent/session_hook.go both enforce it.
- srv/dev.go is demo-only code; it must never run in production mode.

## groot-go

tiny-ci is built on groot-go (the Go twin of groot) and carries its synced
files: `groot/` (groot's packages in Go, laid out like groot's workspace:
`groot/core/*` is `@groot/core/*`; tiny-ci uses `groot/core/sqlitedb`,
`groot/core/spa` and `groot/core/api.SameOrigin`), `.groot/` (the sync tool), `web/vendor/groot/`,
`groot.mk` and a few web and docs files. `.groot/patterns.go` owns the list;
`.groot/boilerplate-sync.json` holds tiny-ci's exclusions (the two
overrides above). See docs/groot/sync.md.

- `make groot-sync` pulls groot-go's updates (three-way merge);
  `make groot-check` is the dry run.
- `make groot-upstream` sends a fix to a synced file back to groot-go as a
  pull request.
- Don't edit `groot/` or `web/vendor/groot/` except to fix something you
  will upstream; change behaviour from tiny-ci's own code instead.
- The Makefile sets `APP := tiny-ci` and includes `groot.mk` (its `web`,
  `web-dev`, `go-build`, `go-vet`, `go-test` and `groot-*` targets).
