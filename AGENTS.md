# Agent Instructions

tiny-ci: a Go control plane (srv/, SQLite) with a React UI (web/) embedded
into one binary, plus a Mac-side agent (agent/). The product spec is
PRD.md; the conventions come from release-hub (same author).

- Build: `make build` (pnpm builds web/, then go build embeds web/dist).
  Test: `make test` (go test ./... and the UI typecheck).
- Demo: `make demo` — the real pipeline with a fake GitHub, fake VMs and
  an in-process agent; sign in with "demo-password".
- The UI uses groot's kit and shell, vendored in `web/vendor/groot/`. Never
  edit vendored files; refresh them with `web/scripts/sync-groot.sh`. The
  only tiny-ci overrides there are `shell/src/store/auth.ts` (single admin
  password) and `shell/src/pages/settings/sections.tsx` (types only).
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
- srv/dev.go is demo-only code; it must never run in production mode.
