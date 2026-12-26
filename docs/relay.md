# Relay jobs and external providers

tiny-ci can be the only `runs-on` front door for a repository. A workflow
asks tiny-ci where the next job should run; tiny-ci answers in about a
second, without booting a VM or spending hosted minutes.

Existing `runs-on: tiny-ci` workflows keep working unchanged: those jobs
still go to a Mac mini or exe.dev through a just-in-time runner.

## Workflow

```yaml
jobs:
  relay:
    runs-on: tiny-ci-relay
    outputs:
      runner: ${{ steps.route.outputs.runner }}
    steps:
      - id: route
        run: |
          echo "::error::tiny-ci did not answer this relay"
          exit 1

  test:
    needs: relay
    runs-on: ${{ needs.relay.outputs.runner }}
    steps:
      - uses: actions/checkout@v4
      - run: go test ./...
```

Or call the reusable workflow in this repository:

```yaml
jobs:
  relay:
    uses: ./.github/workflows/relay.yml
    with:
      os: linux
      arch: x64

  test:
    needs: relay
    runs-on: ${{ needs.relay.outputs.runner }}
    steps:
      - uses: actions/checkout@v4
      - run: go test ./...
```

Add OS/arch labels on the relay job when the downstream job needs them:
`linux`, `macos`, `windows`, `x64`, `arm64`. The default is Linux, either
arch, 2 vCPU.

One relay routes one job. Give each job its own relay.

## What happens

1. GitHub queues the relay job with `runs-on: tiny-ci-relay`.
2. tiny-ci mints a one-job runner with that label, speaks the Actions
   runner protocol itself, and claims the job. No VM starts.
3. The router picks a local host or an enabled external provider
   (round-robin or ordered failover). It skips anything disabled, offline,
   full, the wrong OS/arch, or past its monthly cap.
4. The relay finishes with `outputs.runner`:
   - a local host: a one-time label `tiny-ci-r-<relayJobId>`. The
     downstream job queues on that label and tiny-ci provisions a fresh
     JIT runner on the host the relay chose, as it already does.
   - an external provider: that provider's `runs-on` label. The
     provider's own GitHub App runs the job.
5. If nothing fits, the relay fails with the reason and the next job does
   not start.

Do not put the `tiny-ci-relay` label on any runner of your own.

## Providers

The Hosts page lists presets from the verified free-tier drop-in runners
(GitHub Actions, Groundbox, Runloft, Checklane, Avrea, InstaBox CI,
Ubicloud, AWS CodeBuild). They start **disabled**. Turn one on after you
install that provider's GitHub App on the same account.

Each provider has:

- an enabled switch
- OS/arch/size → `runs-on` label map
- monthly minute cap (0 = uncapped), optional start caps
- concurrency limit
- priority (ordered routing)

Usage is counted from GitHub `workflow_job` `in_progress` / `completed`
webhooks and resets each UTC month. You can add a custom provider with
any labels.

## Routing

The Router page sets each rule's strategy:

- **Ordered failover** — try hosts in list order, then providers. This is
  the default and matches the original tiny-ci behaviour for
  `runs-on: tiny-ci`.
- **Round-robin** — spread jobs across every eligible host and provider.

Direct `runs-on: tiny-ci` jobs still only use local hosts. External
providers are reached through the relay, because GitHub hands a job to a
runner whose labels match `runs-on`.
