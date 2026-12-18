# The scheduler of one host (README.md). Build: docker build -t arsch:local .
# The build runs on the builder's own platform and cross-compiles for the target (TARGETARCH).
FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# VERSION (a release or commit) shows on the overview page and at GitHub; empty = "dev".
# SCHEDULER_VERSION: the last commit that changed the scheduler itself (scripts/versions.sh); the
# overview marks only hosts whose scheduler is older than its own, not hosts behind a page change.
ARG VERSION=
ARG SCHEDULER_VERSION=
RUN mkdir -p /out && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-X github.com/coolcow/arsch/internal/version.Version=${VERSION} -X github.com/coolcow/arsch/internal/version.Scheduler=${SCHEDULER_VERSION}" \
    -o /out/arsch . \
 && ln -s arsch /out/self-hosted-runner-scheduler && ln -s arsch /out/actions-runner-scheduler
# What the final stage needs besides the binaries: /tmp (an update's helper keeps its registry
# login there), a home for the Docker CLI's configuration and the users that tools look up.
RUN mkdir -p /rootfs/tmp /rootfs/root /rootfs/etc \
 && chmod 1777 /rootfs/tmp && chmod 700 /rootfs/root \
 && printf 'root:x:0:0:root:/root:/sbin/nologin\nnobody:x:65534:65534:nobody:/nonexistent:/sbin/nologin\n' >/rootfs/etc/passwd \
 && printf 'root:x:0:\nnobody:x:65534:\n' >/rootfs/etc/group

# The Docker CLI with the Compose plugin, the same as in the updater: the scheduler starts runners
# and the helper of its update through it and needs nothing else. A full runner image as base would
# bring an operating system and Node.js with their own vulnerabilities (security.yml scans the image).
# Only the Docker CLI and its Compose plugin from Docker's image, on an empty base: no shell,
# no busybox and no Buildx, whose own dependencies the image scan (security.yml) would report
# for us. Renovate keeps the digest current.
FROM docker:29.10.2-cli@sha256:7033d6e9290fd5ef08d3844decb87257ec87670a62865d5be57f8fa10bbb3a08 AS cli

FROM scratch
ENV PATH=/usr/local/bin:/usr/bin:/bin HOME=/root
COPY --from=build /rootfs/ /
COPY --from=cli /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=cli /usr/local/bin/docker /usr/local/bin/docker
COPY --from=cli /usr/local/libexec/docker/cli-plugins/docker-compose /usr/local/libexec/docker/cli-plugins/docker-compose
# The binary and its name before the rename (a link): a scheduler of that time starts the helper
# of its update with the old name. Copied as a folder, so the final stage needs no RUN.
COPY --from=build /out/ /usr/local/bin/
ENTRYPOINT ["/usr/local/bin/arsch"]
CMD ["-config", "/etc/arsch/host.json"]
