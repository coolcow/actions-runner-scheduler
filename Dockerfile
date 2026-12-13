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

# A common runner image as base: it brings the Docker CLI the scheduler uses to start runners, and
# hosts that use the same image for their runners share its layers.
FROM myoung34/github-runner:2.338.1-ubuntu-noble@sha256:36782fe0e5994b301652408c32113a3562fabb1f0ead865ccc196d3e870f9109
# The binary and its name before the rename (a link): a scheduler of that time starts the helper
# of its update with the old name. Copied as a folder, so the final stage needs no RUN.
COPY --from=build /out/ /usr/local/bin/
ENTRYPOINT ["/usr/local/bin/actions-runner-scheduler"]
CMD ["-config", "/etc/actions-runner-scheduler/host.json"]
