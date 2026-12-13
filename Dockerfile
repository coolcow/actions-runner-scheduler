# The scheduler of one host (README.md). Build: docker build -t actions-runner-scheduler:local .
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
    -ldflags "-X github.com/coolcow/actions-runner-scheduler/internal/version.Version=${VERSION} -X github.com/coolcow/actions-runner-scheduler/internal/version.Scheduler=${SCHEDULER_VERSION}" \
    -o /out/actions-runner-scheduler . \
 && ln -s actions-runner-scheduler /out/self-hosted-runner-scheduler

# The Docker CLI with the Compose plugin, the same base as the updater: the scheduler starts runners
# and the helper of its update through it and needs nothing else. A full runner image as base would
# bring an operating system and Node.js with their own vulnerabilities (security.yml scans the image).
FROM docker:29.10.2-cli@sha256:7033d6e9290fd5ef08d3844decb87257ec87670a62865d5be57f8fa10bbb3a08
# The binary and its name before the rename (a link): a scheduler of that time starts the helper
# of its update with the old name. Copied as a folder, so the final stage needs no RUN.
COPY --from=build /out/ /usr/local/bin/
ENTRYPOINT ["/usr/local/bin/actions-runner-scheduler"]
CMD ["-config", "/etc/actions-runner-scheduler/host.json"]
