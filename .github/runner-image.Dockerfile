FROM ghcr.io/boldsoftware/exeuntu:latest

# Pin the runner version and its SHA-256 (from actions/runner releases) so the
# build never depends on the rate-limited GitHub API.
ARG RUNNER_VERSION=v2.338.2
ARG RUNNER_SHA256=baebf204307bac6193480852732f0aba2ae97b6c5597c244f4d5558390147c40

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
