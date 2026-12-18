# The native arm64 runner image for the Mac (tinyci-runner:linux-arm64).
#
# runner-image.Dockerfile builds on exe.dev's exeuntu, which exists for amd64
# only, so on an Apple silicon Mac it runs under Rosetta. This image is plain
# Ubuntu 24.04 (the same release exeuntu is built on) with the tools jobs
# expect from exeuntu, and the same layout: user exedev (uid 1000,
# passwordless sudo), HOME=/home/exedev, the runner in
# /home/exedev/actions-runner. It builds for any arch; CI and
# .github/runner-image.sh build it for linux/arm64.
#
# Node, pnpm, Java and the Android SDK are not baked in: workflows install
# them with setup-node, pnpm/action-setup, setup-java and the like, as on
# exeuntu.
FROM ubuntu:24.04

# The runner version and the SHA-256 of its tarball for the build's arch.
# .github/runner-image.sh passes the latest release and the digest GitHub
# publishes for it; these are the fallback for a plain `docker build`.
ARG RUNNER_VERSION=v2.339.1
ARG RUNNER_SHA256=e281e58381a03c67a5f4387b0323ac57c879e24872a46e14570b1ef0690f49d0
ARG GH_VERSION=2.108.0
ARG TARGETARCH

SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
ENV DEBIAN_FRONTEND=noninteractive LANG=C.UTF-8

# Build tools, the usual CLI tools, Python, and the libraries and fonts that
# Playwright's Chromium needs (its install-deps list for Ubuntu 24.04), plus
# exeuntu's fonts so screenshots render alike.
RUN apt-get update -qq; \
    apt-get install -y -qq --no-install-recommends \
      build-essential ca-certificates curl wget git git-lfs gnupg openssh-client \
      jq unzip zip xz-utils bzip2 zstd rsync file less patch tree \
      sudo locales tzdata procps psmisc lsof iproute2 iputils-ping netcat-openbsd socat dnsutils \
      sqlite3 ripgrep make pkg-config \
      python3 python3-pip python3-venv python-is-python3 pipx \
      libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libcairo2 libcups2t64 \
      libdbus-1-3 libdrm2 libgbm1 libglib2.0-0t64 libgtk-3-0t64 libnspr4 libnss3 libnss3-tools \
      libpango-1.0-0 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxi6 \
      libxkbcommon0 libxrandr2 libxshmfence1 libfontconfig1 libfreetype6 \
      fonts-dejavu-core fonts-liberation fonts-noto-color-emoji fonts-noto-mono fonts-symbola \
      fonts-freefont-ttf fonts-ipafont-gothic fonts-wqy-zenhei fonts-tlwg-loma-otf fonts-unifont \
      xfonts-scalable xfonts-cyrillic; \
    rm -rf /var/lib/apt/lists/*

# On arm64: the amd64 C runtime, so the few build tools Google ships for
# x86_64 Linux only (Android's aapt2, which the Gradle plugin downloads) run
# through Rosetta, which OrbStack registers for every container. Without
# these libraries they fail with "Dynamic loader not found".
RUN if [ "${TARGETARCH:-$(dpkg --print-architecture)}" = arm64 ]; then \
      sed -i '/^Components:/a Architectures: arm64' /etc/apt/sources.list.d/ubuntu.sources; \
      printf '%s\n' 'Types: deb' 'URIs: http://archive.ubuntu.com/ubuntu/' \
        'Suites: noble noble-updates noble-backports' 'Components: main universe' 'Architectures: amd64' \
        'Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg' '' \
        'Types: deb' 'URIs: http://security.ubuntu.com/ubuntu/' 'Suites: noble-security' \
        'Components: main universe' 'Architectures: amd64' \
        'Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg' > /etc/apt/sources.list.d/amd64.sources; \
      dpkg --add-architecture amd64; apt-get update -qq; \
      apt-get install -y -qq --no-install-recommends libc6:amd64 libstdc++6:amd64 zlib1g:amd64; \
      rm -rf /var/lib/apt/lists/*; \
    fi

# gh (setup actions fall back to it), Go and uv, as on exeuntu.
RUN arch=${TARGETARCH:-$(dpkg --print-architecture)}; \
    curl -fsSL "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${arch}.tar.gz" \
      | tar -xz -C /usr/local --strip-components=1 "gh_${GH_VERSION}_linux_${arch}/bin/gh"; \
    gh --version; \
    go=$(curl -fsSL 'https://go.dev/dl/?mode=json' | jq -r '.[0].version'); \
    curl -fsSL "https://go.dev/dl/${go}.linux-${arch}.tar.gz" | tar -xz -C /usr/local; \
    ln -s /usr/local/go/bin/go /usr/local/bin/go; ln -s /usr/local/go/bin/gofmt /usr/local/bin/gofmt; \
    go version; \
    curl -LsSf https://astral.sh/uv/install.sh | env UV_INSTALL_DIR=/usr/local/bin INSTALLER_NO_MODIFY_PATH=1 sh; \
    uv --version

# exedev: Ubuntu's own uid-1000 user, renamed, as exeuntu does.
RUN usermod -l exedev -c "tiny-ci runner" ubuntu; groupmod -n exedev ubuntu; \
    mv /home/ubuntu /home/exedev; usermod -d /home/exedev exedev; usermod -aG sudo exedev; \
    echo 'exedev ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/exedev; chmod 0440 /etc/sudoers.d/exedev; \
    git config --system init.defaultBranch main

RUN case "${TARGETARCH:-$(dpkg --print-architecture)}" in \
      amd64) rarch=x64 ;; arm64) rarch=arm64 ;; *) echo "no actions/runner for ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    tarball=actions-runner-linux-${rarch}-${RUNNER_VERSION#v}.tar.gz; \
    curl -fsSL -o "/tmp/$tarball" "https://github.com/actions/runner/releases/download/${RUNNER_VERSION}/$tarball"; \
    echo "${RUNNER_SHA256}  /tmp/$tarball" | sha256sum -c -; \
    mkdir -p /home/exedev/actions-runner; \
    tar xzf "/tmp/$tarball" -C /home/exedev/actions-runner; \
    apt-get update -qq; \
    /home/exedev/actions-runner/bin/installdependencies.sh >/tmp/runner-deps.log 2>&1 || { tail -20 /tmp/runner-deps.log; exit 1; }; \
    rm -rf /var/lib/apt/lists/* /tmp/runner-deps.log "/tmp/$tarball"; \
    chown -R exedev:exedev /home/exedev

USER exedev
ENV HOME=/home/exedev
WORKDIR /home/exedev
