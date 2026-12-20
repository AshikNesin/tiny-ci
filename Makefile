# groot.mk (synced from groot-go) adds web, web-dev, go-build, go-vet,
# go-test and the groot-* sync targets; its `web` replaces the one that
# was here (same recipe).
APP := tiny-ci
include groot.mk
# groot.mk's first target is web; a bare `make` still builds everything.
.DEFAULT_GOAL := build

.PHONY: build go clean test dev run demo

# One binary: the React UI (web/) is built first, then embedded by
# go:embed (web/embed.go). `go build` alone still works — it serves the
# API and webhook endpoints and shows a "UI not built" page.
build: web go

go:
	go build -o tiny-ci ./cmd/tiny-ci

clean:
	rm -f tiny-ci
	find web/dist -mindepth 1 ! -name .gitkeep -exec rm -rf {} +

test:
	go test ./...
	$(PNPM) --dir web typecheck

# Development: Go API on :9700 and Vite (HMR) on :5173, which proxies the
# API. Open http://localhost:5173.
run:
	go run ./cmd/tiny-ci serve -listen :9700 -db db.sqlite3 -base-url http://localhost:9700

dev:
	@trap 'kill 0' INT TERM; \
	$(MAKE) --no-print-directory run & \
	$(PNPM) --dir web dev & \
	wait

# A self-contained demo: fake GitHub, fake VMs, an in-process Mac agent
# and a stream of jobs through the real pipeline. Sign in with
# "demo-password". http://localhost:9700
demo:
	go run ./cmd/tiny-ci serve -demo -listen :9700 -db /tmp/tinyci-demo.sqlite3 -base-url http://localhost:9700
