# The runtime for this agent.
#
# Privilege moves in one direction: base installs everything as root into system
# paths, and each final stage drops to the unprivileged agent user, which can run
# the binaries but never replace them.
#
#   bubblewrap -- builds the pinned bwrap the run sandbox uses; nothing else
#                 from it reaches the image.
#
#   base    -- OS packages and common tools, pinned bwrap and Pi, the agent user.
#
#   runtime -- base, as the agent user. `openroutines routines run/test` executes
#              the model process in this stage with the run workspace mounted;
#              nothing else from your machine is visible to it.
#
#   agent   -- the deployable image and default build target: base + the pinned
#              openroutines release (the supervisor, its entrypoint) + this repository.
#              A sealed box: no ports, logs on stdout, and two secrets supplied
#              at boot through environment values or mounted at the conventional
#              /agent/master.key and /agent/deploy.key paths. Neither secret is
#              ever built into the image.

# bubblewrap is the preferred run sandbox: the supervisor wraps every model
# process in its own mount, pid, ipc, uts and user namespaces, so one run
# cannot see, signal, or name anything belonging to another. It is the only
# sandbox that needs installing -- where the host will not permit those
# namespaces the supervisor falls back to a Landlock domain, which needs
# nothing but the kernel.
#
# Built from a pinned release rather than taken from the distro, whose package
# compiles out bwrap's fallbacks for syscalls that gVisor -- the sandbox under
# several managed container hosts -- lacks. There that package fails every
# mount, and with no Landlock in gVisor either, no sandbox is left.
FROM debian:trixie-slim AS bubblewrap
ARG BUBBLEWRAP_VERSION=0.13.0
ARG BUBBLEWRAP_SHA256=4734237473c0e5d695e4e9034a34e43b2dbf5164655bd13fa59ae376b2b7a765
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl xz-utils gcc libc6-dev libcap-dev pkg-config meson ninja-build dpkg-dev \
    && curl -fsSLo /tmp/bubblewrap.tar.xz https://github.com/containers/bubblewrap/releases/download/v${BUBBLEWRAP_VERSION}/bubblewrap-${BUBBLEWRAP_VERSION}.tar.xz \
    && echo "${BUBBLEWRAP_SHA256}  /tmp/bubblewrap.tar.xz" | sha256sum -c - \
    && tar -xJf /tmp/bubblewrap.tar.xz -C /tmp \
    && eval "$(DEB_BUILD_MAINT_OPTIONS=hardening=+all dpkg-buildflags --export=sh)" \
    && meson setup --buildtype=release -Dman=disabled -Dselinux=disabled -Dtests=false \
       /tmp/build /tmp/bubblewrap-${BUBBLEWRAP_VERSION} \
    && meson compile -C /tmp/build bwrap

FROM debian:trixie-slim AS base

# Tools every run can rely on: git, gh for GitHub work, jq for reading JSON APIs,
# rg for searching, unzip, Python, Node.js, ssh for git-over-ssh knowledge pushes,
# and curl for the installs below. libcap2 is bwrap's one library.
RUN apt-get update \
    && apt-get install -y --no-install-recommends git gh jq ripgrep unzip python3 nodejs openssh-client curl ca-certificates libcap2 \
    && rm -rf /var/lib/apt/lists/* \
    && find / -xdev -type f -perm /6000 -exec chmod a-s {} + \
    && useradd -m -u 10001 agent
COPY --from=bubblewrap /tmp/build/bwrap /usr/local/bin/bwrap

ARG PI_VERSION=1.12.0
ARG TARGETARCH
RUN case "$TARGETARCH" in \
      amd64) arch=x64; sha=993e539ef8b49a0b90e6ea2bf343521af1f340917e4bbeef66c30b71711a0966 ;; \
      arm64) arch=arm64; sha=5c3c02ebf6df79153b7dba9642b57f42868e00bc6439f43c258b80bb6ac270b7 ;; \
      *) exit 1 ;; \
    esac \
    && curl -fsSL "https://github.com/earendil-works/pi/releases/download/v$PI_VERSION/pi-linux-$arch.tar.gz" -o /tmp/pi.tar.gz \
    && echo "$sha  /tmp/pi.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/pi.tar.gz -C /opt --no-same-owner \
    && ln -s /opt/pi/pi /usr/local/bin/pi \
    && rm /tmp/pi.tar.gz

ENV OPENROUTINES_IN_CONTAINER=1

FROM base AS runtime
USER agent
ENV HOME=/home/agent

FROM base AS agent
# The framework pin, kept in lockstep with .openroutines/version by `openroutines update`.
ARG OPENROUTINES_VERSION={{OPENROUTINES_VERSION}}
RUN curl -fsSL https://get.openroutines.dev/install.sh | OPENROUTINES_INSTALL_DIR=/usr/local/bin bash
COPY --chown=agent . /agent

# The same drop runtime makes: sibling stages each end by shedding root.
USER agent
ENV HOME=/home/agent
WORKDIR /agent
ENTRYPOINT ["openroutines", "supervise"]
