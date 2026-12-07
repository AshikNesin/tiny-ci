FROM ghcr.io/boldsoftware/exeuntu:latest

USER root
RUN set -eu; apt-get update -qq; apt-get install -y -qq jq; \
    rel=$(curl -fsSL https://api.github.com/repos/actions/runner/releases/latest); \
    version=$(printf '%s' "$rel" | jq -r .tag_name); \
    tarball=actions-runner-linux-x64-${version#v}.tar.gz; \
    curl -fsSL -o "/tmp/$tarball" "https://github.com/actions/runner/releases/download/$version/$tarball"; \
    printf '%s  /tmp/%s\n' "$(printf '%s' "$rel" | sed -n 's/.*<!-- BEGIN SHA linux-x64 -->\([0-9a-f]\{64\}\)<!-- END SHA linux-x64 -->.*/\1/p')" "$tarball" | sha256sum -c -; \
    mkdir -p /home/exedev/actions-runner; \
    tar xzf "/tmp/$tarball" -C /home/exedev/actions-runner; \
    /home/exedev/actions-runner/bin/installdependencies.sh >/tmp/runner-deps.log 2>&1 || { tail -20 /tmp/runner-deps.log; exit 1; }; \
    chown -R exedev:exedev /home/exedev/actions-runner; \
    rm -f "/tmp/$tarball"

USER exedev
ENV HOME=/home/exedev
WORKDIR /home/exedev
