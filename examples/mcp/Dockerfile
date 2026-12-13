# The MCP server of this example (README.md next to this file): one static binary and nothing else.
# Build, from the root of the project:
#   docker build -t actions-runner-scheduler-mcp:local examples/mcp
# The build runs on the builder's own platform and cross-compiles for the target (TARGETARCH).
FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
# The example is a module of its own without dependencies: there is nothing to download.
COPY . .
# VERSION is what the server says about itself to its clients and in its log; empty = "dev".
ARG VERSION=
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-X main.version=${VERSION:-dev}" -o /actions-runner-scheduler-mcp .

FROM scratch
# CA certificates, for an overview that is reached over HTTPS.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /actions-runner-scheduler-mcp /actions-runner-scheduler-mcp
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/actions-runner-scheduler-mcp"]
# MCP over HTTP. Any other arguments replace these: without -listen the server speaks MCP over stdio.
CMD ["-listen", ":8080"]
