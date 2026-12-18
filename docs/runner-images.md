# Runner images

Every job runs the unmodified `actions/runner` inside a fresh VM or
container started from its profile's **image** (Profiles page). This page
covers which image runs where, how the Mac agent fetches it, and how the
image is kept new enough for GitHub to keep sending it jobs.

## The images

| Image | Arch | Base | Built from |
|---|---|---|---|
| `ghcr.io/ashiknesin/tinyci-runner:linux-amd64` | amd64 | exe.dev's `exeuntu` (Ubuntu 24.04 + exe.dev tooling) | [`.github/runner-image.Dockerfile`](../.github/runner-image.Dockerfile) |
| `ghcr.io/ashiknesin/tinyci-runner:linux-arm64` | arm64 | `ubuntu:24.04` + the tools jobs use from exeuntu | [`.github/runner-image-ubuntu.Dockerfile`](../.github/runner-image-ubuntu.Dockerfile) |
| `ghcr.io/ashiknesin/tinyci-runner:linux` | amd64 + arm64 | One multi-arch tag over the two above | [`.github/runner-image.sh`](../.github/runner-image.sh) |
| `ghcr.io/actions/actions-runner:latest` | amd64 + arm64 | GitHub's | GitHub. The Mac agent uses it when a profile names no image. |

All of tiny-ci's images share one layout: user `exedev` (uid 1000,
passwordless `sudo`), `HOME=/home/exedev`, and the runner in
`/home/exedev/actions-runner`.

Why two Dockerfiles: `exeuntu`, which exe.dev VMs boot from, is published
for amd64 only, and running it on an Apple silicon Mac means Rosetta,
which made CPU-heavy tests several times slower and tripped their
timeouts. The arm64 image is plain Ubuntu 24.04, the same release `exeuntu`
is built on, with what jobs actually use from it:

- build-essential, git, git-lfs, curl, wget, jq, zip/unzip, rsync,
  ripgrep, sqlite3, Python 3 with pip/venv/pipx, `gh`, Go and `uv`;
- the libraries and fonts Playwright's Chromium needs (its Ubuntu 24.04
  `install-deps` list, plus `exeuntu`'s emoji and symbol fonts);
- the amd64 C runtime (`libc6:amd64`, `libstdc++6:amd64`, `zlib1g:amd64`),
  so the x86_64-only tools Google ships for Linux, such as Android's
  `aapt2` that the Gradle plugin downloads, run through OrbStack's Rosetta.

Node, pnpm, Java and the Android SDK are not in either image: workflows
install them (`actions/setup-node`, `pnpm/action-setup`,
`actions/setup-java`, an SDK step). Left out of the arm64 image on
purpose: Docker (Mac jobs cannot use it anyway), exe.dev's agents and
services (Shelley, nginx, Tailscale, the coding CLIs), and DuckDB.

Each build also gets a tag naming its runner version, for example
`tinyci-runner:linux-arm64-v2.339.1`, so you can pin a profile to one build.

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
| `either` | Native arm64. If the image's tag names amd64 (`tinyci-runner:linux-amd64`, `…:linux-amd64-v2.339.1`), the agent runs the same tag naming arm64 instead (`tinyci-runner:linux-arm64`). Otherwise the image's arm64 variant. Only when neither exists does it log `image has no native variant; running it emulated` and run `linux/amd64` under Rosetta. |

So a profile of arch `either` that names `tinyci-runner:linux-amd64` runs
`exeuntu` on exe.dev and the native `linux-arm64` image on the Mac, with no
change to the profile. A profile can also name the multi-arch
`tinyci-runner:linux`, which resolves the same way on both.

To run the amd64 image on the Mac on purpose, emulated, give the profile
arch `amd64` (for example a `tiny-ci-amd64` profile for a job that needs an
x86_64-only tool).

When the arm64 tag cannot be pulled (not pushed yet, a registry error), the
agent logs `agent: no native image; running the profile's image`, runs the
profile's own image emulated, and tries the arm64 tag again a day later or
after a restart.

## How the Mac gets the image

This applies to OrbStack. Apple's `container` pulls by itself on `run`.

- **Before each job** the agent checks for the image locally
  (`docker image inspect`). If it is missing, the agent pulls it **before**
  it starts the job container.
- **A failed pull fails the job's provisioning**, with docker's own error:
  "provision failed on ashik-mac-mini: orbstack: could not pull image …:
  <docker's last lines>". It no longer looks like a runner that came online
  and quit.
- **Slow first pulls** (the amd64 image is about 2.2 GB, the arm64 one
  about 0.55 GB; a cold pull of the amd64 one takes several minutes) keep going in the background. That job's attempt fails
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
- It runs [`.github/runner-image.sh`](../.github/runner-image.sh), which
  asks the GitHub API for the latest `actions/runner` release and reads
  the SHA-256 **digest GitHub publishes for the
  `actions-runner-linux-x64-<version>.tar.gz` and
  `actions-runner-linux-arm64-<version>.tar.gz` assets**. The build fails
  if either digest is missing.
- It passes `RUNNER_VERSION` and `RUNNER_SHA256` as build arguments. Each
  Dockerfile checks its tarball with `sha256sum -c` before unpacking it.
- It pushes `:linux-amd64`, `:linux-arm64`, the multi-arch `:linux`, and
  each with `-<version>` appended. On GitHub's runners the arm64 image
  builds under QEMU.

The `ARG` defaults in the Dockerfiles are only the fallback for a plain
`docker build`. Bump them now and then, but the script never relies on them.

### Rebuild by hand

**On the Mac mini** (also the way to build while GitHub Actions billing is
blocked). OrbStack's buildx builds both arches, arm64 natively and amd64
under Rosetta, in about 5 minutes once the base images are cached.

1. Once: give `gh` the scope to push packages. GitHub shows a device code
   to approve in the browser:

   ```
   gh auth refresh -h github.com -s write:packages
   ```

2. Build and push with a throwaway docker login, so `~/.docker` and the
   keychain are not touched:

   ```
   export DOCKER_HOST=unix://$HOME/.orbstack/run/docker.sock
   export DOCKER_CONFIG=$(mktemp -d) && echo '{}' > $DOCKER_CONFIG/config.json
   ln -s ~/.docker/cli-plugins $DOCKER_CONFIG/cli-plugins   # buildx lives here
   gh auth token | docker login ghcr.io -u "$(gh api user -q .login)" --password-stdin
   .github/runner-image.sh            # ARCHES=arm64 for the Mac image only
   rm -r "$DOCKER_CONFIG"; unset DOCKER_CONFIG
   ```

   A push refused with `permission_denied: The token provided does not
   match expected scopes` means step 1 has not been done.

**With the workflow**, for example after a new runner release:

```
gh workflow run runner-image.yml -R AshikNesin/tiny-ci
gh run watch -R AshikNesin/tiny-ci $(gh run list -R AshikNesin/tiny-ci -w runner-image.yml -L 1 --json databaseId -q '.[0].databaseId')
```

Get the new image onto the Mac at once, instead of waiting for the daily
refresh:

```
docker --host unix://$HOME/.orbstack/run/docker.sock pull --platform linux/arm64 ghcr.io/ashiknesin/tinyci-runner:linux-arm64
```

Check which runner and arch an image carries:

```
docker --host unix://$HOME/.orbstack/run/docker.sock run --rm \
  ghcr.io/ashiknesin/tinyci-runner:linux-arm64 \
  sh -c 'uname -m; cd /home/exedev/actions-runner && ./bin/Runner.Listener --version'
```

Compare it with `gh api repos/actions/runner/releases/latest --jq .tag_name`.

If the workflow cannot run at all ("The job was not started because recent
account payments have failed or your spending limit needs to be
increased"), build on the Mac as above, and see
[Troubleshooting → Image builds blocked by GitHub billing](troubleshooting.md#image-builds-blocked-by-github-billing).

## Known limits

- **Android's x86_64-only tools run emulated.** Google ships `aapt2` (and
  the SDK's build-tools) for x86_64 Linux only. In the arm64 image they run
  through OrbStack's Rosetta, using the amd64 C runtime the image carries.
  Only those tools are emulated: Gradle, the JDK and the tests run
  natively. This is verified with OrbStack only; with Apple's `container`,
  give Android jobs a profile of arch `amd64` until it is.
- **The arm64 image is not `exeuntu`.** It carries what jobs use, not
  exe.dev's own services and agent CLIs (see [The images](#the-images)). A
  job that relied on one of those on the Mac fails with "command not
  found"; add the tool to `runner-image-ubuntu.Dockerfile`, or give the
  job a profile of arch `amd64`.
- **No Docker inside Mac jobs.** See
  [Mac agent → Known limits](mac-agent.md#known-limits).
