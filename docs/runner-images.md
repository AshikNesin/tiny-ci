# Runner images

Every job runs the unmodified `actions/runner` inside a fresh VM or
container started from its profile's **image** (Profiles page). This page
covers which image runs where, how the Mac agent fetches it, and how the
image is kept new enough for GitHub to keep sending it jobs.

## The images

| Image | Arch | Runner lives in | Built by |
|---|---|---|---|
| `ghcr.io/ashiknesin/tinyci-runner:linux-amd64` | amd64 only | `/home/exedev/actions-runner` | This repo: [`.github/runner-image.Dockerfile`](../.github/runner-image.Dockerfile), [`.github/workflows/runner-image.yml`](../.github/workflows/runner-image.yml) |
| `ghcr.io/actions/actions-runner:latest` | amd64 + arm64 | `/home/runner` | GitHub. The Mac agent uses it when a profile names no image. |

tiny-ci's own image is built `FROM ghcr.io/boldsoftware/exeuntu:latest`,
the exe.dev base image, which is published for amd64 only. That is why
there is no arm64 variant of it yet (see [Known limits](#known-limits)).

Each build also gets a tag naming its runner version, for example
`tinyci-runner:linux-amd64-v2.339.1`, so you can pin a profile to one build.

## Where the runner is found

On exe.dev the runner is started from `/home/exedev/actions-runner`. On
the Mac, the agent starts the container with a small script that looks
for an executable `run.sh` in, in order:

1. `/home/runner/actions-runner`
2. `/home/runner` (GitHub's `actions-runner` image)
3. `/home/exedev/actions-runner` (tiny-ci's image)
4. `/actions-runner`

and runs `./run.sh --jitconfig "$TINYCI_JIT_CONFIG"` from the first hit.
The JIT config travels in the container's environment, never on a command
line. An image with none of these exits 127 with:

```
tiny-ci: no actions/runner (run.sh) in this image; looked in /home/runner/actions-runner, /home/runner, /home/exedev/actions-runner, /actions-runner
```

and that line becomes the job's exit reason in the dashboard.

## Arch selection on the Mac

The profile's **arch** decides which variant of the image the Mac runs:

| Profile arch | What the agent pulls and runs |
|---|---|
| `arm64` | `--platform linux/arm64`. Fails if the image has no arm64 variant. |
| `amd64` | `--platform linux/amd64`, emulated with Rosetta in OrbStack's VM. |
| `either` | The Mac's own arch (arm64) when the image has it. Otherwise the agent logs `image has no native variant; running it emulated` and runs `linux/amd64` under Rosetta. |

So a profile of arch `either` that names `tinyci-runner:linux-amd64` runs
emulated on the Mac and natively on exe.dev. Emulated jobs are noticeably
slower. See [Known limits](#known-limits).

## How the Mac gets the image

This applies to OrbStack. Apple's `container` pulls by itself on `run`.

- **Before each job** the agent checks for the image locally
  (`docker image inspect`). If it is missing, the agent pulls it **before**
  it starts the job container.
- **A failed pull fails the job's provisioning**, with docker's own error:
  "provision failed on ashik-mac-mini: orbstack: could not pull image …:
  <docker's last lines>". It no longer looks like a runner that came online
  and quit.
- **Slow first pulls** (the image is about 1.7 GB, and a cold pull takes
  several minutes) keep going in the background. That job's attempt fails
  after 2 minutes with "image … is still downloading; a later attempt will
  use it", and the retry finds the image. The 2 minutes stay under the
  control plane's 3-minute create timeout.
- **Daily refresh.** A present image is pulled again in the background at
  most once a day per agent process, keeping the same platform. A rebuilt
  tag therefore reaches the Mac within a day. A restart of the agent also
  starts a refresh on the next job.
- The agent runs docker with its own directory, `/usr/local/bin` and
  `/opt/homebrew/bin` on `PATH`. See
  [Mac agent → PATH and Docker credentials](mac-agent.md#path-and-docker-credentials).

## Keeping `actions/runner` current

GitHub stops sending jobs to a self-hosted runner that is **more than 30
days behind** the newest `actions/runner` release. JIT (one-job) runners
cannot update themselves. When an image falls behind, the runner connects,
reports that its version is deprecated, and exits without taking the job.
The dashboard then shows "runner exited before taking the job (exit N: …
deprecated …)".

The **Build runner image** workflow keeps the image inside that window:

- It runs **every Monday at 04:17 UTC**, on `workflow_dispatch`, and on
  pushes that change the Dockerfile or the workflow.
- It asks the GitHub API for the latest `actions/runner` release and reads
  the SHA-256 **digest GitHub publishes for the
  `actions-runner-linux-x64-<version>.tar.gz` asset**. The build fails if
  that digest is missing.
- It passes `RUNNER_VERSION` and `RUNNER_SHA256` as build arguments. The
  Dockerfile checks the tarball with `sha256sum -c` before unpacking it.
- It pushes `:linux-amd64` and `:linux-amd64-<version>`.

The `ARG` defaults in the Dockerfile are only the fallback for a local
build. Bump them now and then, but CI never relies on them.

### Rebuild by hand

Run the workflow now, for example after a new runner release:

```
gh workflow run runner-image.yml -R AshikNesin/tiny-ci
gh run watch -R AshikNesin/tiny-ci $(gh run list -R AshikNesin/tiny-ci -w runner-image.yml -L 1 --json databaseId -q '.[0].databaseId')
```

Get the new image onto the Mac at once, instead of waiting for the daily
refresh:

```
docker --host unix://$HOME/.orbstack/run/docker.sock pull --platform linux/amd64 ghcr.io/ashiknesin/tinyci-runner:linux-amd64
```

Check which runner an image carries:

```
docker --host unix://$HOME/.orbstack/run/docker.sock run --rm --platform linux/amd64 \
  ghcr.io/ashiknesin/tinyci-runner:linux-amd64 \
  sh -c 'cd /home/exedev/actions-runner && ./bin/Runner.Listener --version'
```

Compare it with `gh api repos/actions/runner/releases/latest --jq .tag_name`.

If the workflow cannot run at all ("The job was not started because recent
account payments have failed or your spending limit needs to be
increased"), see
[Troubleshooting → Image builds blocked by GitHub billing](troubleshooting.md#image-builds-blocked-by-github-billing).

## Known limits

- **No native arm64 image yet.** tiny-ci's image inherits amd64-only from
  `boldsoftware/exeuntu`, so on the Mac it runs under Rosetta. That works:
  2.338.2 and later connect, take jobs and pass them. But CPU-heavy steps
  are slower, and fixed test timeouts can trip (5 of 1560 vitest tests hit
  their 5 s limit with five emulated jobs at once). Future work: a
  multi-arch image, built from an arm64-capable base with the matching
  `linux-arm64` runner tarball, or a separate arm64 profile for the Mac.
  Until then, a profile whose jobs need speed on the Mac can name
  `ghcr.io/actions/actions-runner:latest`, which has a native arm64 variant
  but lacks the exe.dev tooling.
- **No Docker inside Mac jobs.** See
  [Mac agent → Known limits](mac-agent.md#known-limits).
