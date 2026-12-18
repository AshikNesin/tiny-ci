#!/usr/bin/env bash
# Build and push tiny-ci's runner images on the latest actions/runner:
#
#   :linux-amd64[-vX]  runner-image.Dockerfile (exe.dev's exeuntu, amd64 only)
#   :linux-arm64[-vX]  runner-image-ubuntu.Dockerfile (Ubuntu 24.04, native on
#                      Apple silicon Macs)
#   :linux[-vX]        one multi-arch tag over both
#
# Each runner tarball is checked against the SHA-256 digest GitHub publishes
# for that release asset; the build fails if a digest is missing.
#
# Used by .github/workflows/runner-image.yml, and by hand on any machine with
# docker buildx that can build both platforms (an Apple silicon Mac with
# OrbStack does: amd64 builds run under Rosetta). Needs `gh` (or GH_TOKEN)
# and a docker login to ghcr.io that may push packages. See
# docs/runner-images.md#rebuild-by-hand.
#
#   .github/runner-image.sh                # both arches + the :linux tag
#   ARCHES=arm64 .github/runner-image.sh   # one arch only, no :linux tag
#   PUSH=0 .github/runner-image.sh         # build only, into the local engine
set -euo pipefail

REPO=${IMAGE_REPO:-ghcr.io/ashiknesin/tinyci-runner}
ARCHES=${ARCHES:-"amd64 arm64"}
PUSH=${PUSH:-1}
here=$(cd "$(dirname "$0")" && pwd)

rel=$(gh api repos/actions/runner/releases/latest)
version=${RUNNER_VERSION:-$(jq -r .tag_name <<<"$rel")}
[ "$version" = "$(jq -r .tag_name <<<"$rel")" ] || rel=$(gh api "repos/actions/runner/releases/tags/$version")
echo "actions/runner $version"

digest() { # runner arch: x64 | arm64
  local d
  d=$(jq -r --arg n "actions-runner-linux-$1-${version#v}.tar.gz" \
    '.assets[] | select(.name == $n) | .digest' <<<"$rel")
  if [[ ! "$d" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    echo "error: no sha256 digest for the linux-$1 tarball of $version (got '$d')" >&2
    exit 1
  fi
  echo "${d#sha256:}"
}

out=(--load)
[ "$PUSH" = 1 ] && out=(--push)
for arch in $ARCHES; do
  case $arch in
    amd64) file=runner-image.Dockerfile sha=$(digest x64) ;;
    arm64) file=runner-image-ubuntu.Dockerfile sha=$(digest arm64) ;;
    *) echo "error: unknown arch $arch" >&2; exit 1 ;;
  esac
  echo "building $REPO:linux-$arch ($file)"
  docker buildx build "${out[@]}" --provenance=false --platform "linux/$arch" \
    -f "$here/$file" \
    --build-arg "RUNNER_VERSION=$version" --build-arg "RUNNER_SHA256=$sha" \
    -t "$REPO:linux-$arch" -t "$REPO:linux-$arch-$version" "$here"
done

if [ "$PUSH" = 1 ] && [ "$ARCHES" = "amd64 arm64" ]; then
  for tag in linux "linux-$version"; do
    docker buildx imagetools create -t "$REPO:$tag" \
      "$REPO:linux-amd64-$version" "$REPO:linux-arm64-$version"
  done
  docker buildx imagetools inspect "$REPO:linux-$version" | sed -n '1,20p'
fi
