FROM ghcr.io/boldsoftware/exeuntu:latest

# The runner version and its SHA-256. CI (.github/workflows/runner-image.yml)
# passes the latest release every week; these values are the fallback for a
# local build. GitHub refuses a runner 30 days after a newer release.
ARG RUNNER_VERSION=v2.339.1
ARG RUNNER_SHA256=54f810059f43463d2caf9d57fec2fc04fab8f57fd207c6d77be57ff7f07ba11f

USER root
RUN set -eu; apt-get update -qq; apt-get install -y -qq jq; \
    tarball=actions-runner-linux-x64-${RUNNER_VERSION#v}.tar.gz; \
    curl -fsSL -o "/tmp/$tarball" "https://github.com/actions/runner/releases/download/${RUNNER_VERSION}/$tarball"; \
    echo "${RUNNER_SHA256}  /tmp/$tarball" | sha256sum -c -; \
    mkdir -p /home/exedev/actions-runner; \
    tar xzf "/tmp/$tarball" -C /home/exedev/actions-runner; \
    /home/exedev/actions-runner/bin/installdependencies.sh >/tmp/runner-deps.log 2>&1 || { tail -20 /tmp/runner-deps.log; exit 1; }; \
    chown -R exedev:exedev /home/exedev/actions-runner; \
    rm -f "/tmp/$tarball"

USER exedev
ENV HOME=/home/exedev
WORKDIR /home/exedev
