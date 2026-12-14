#!/usr/bin/env bash
# The checks of CI job "check" and "lint" in one command, for both modules (this one and
# examples/mcp). Used by the pre-commit hook (.githooks/pre-commit), CI and people:
#
#   scripts/check.sh          lint, then test
#   scripts/check.sh lint     gofmt, go mod tidy, go vet (the type check), staticcheck
#   scripts/check.sh test     go test -race, then -check against every example host configuration
#   scripts/check.sh vuln     govulncheck (needs the network; CI only by default)
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

STATICCHECK=honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOVULNCHECK=golang.org/x/vuln/cmd/govulncheck@v1.9.0
MODULES=(. examples/mcp)

# `go run tool@version` ignores go.mod; pin the toolchain go.mod selects, so the tools understand
# the language version of the code.
GOTOOLCHAIN="$(go env GOVERSION)"
export GOTOOLCHAIN

each_module() {
  local m
  for m in "${MODULES[@]}"; do
    (cd "$m" && "$@")
  done
}

step_lint() {
  local unformatted
  unformatted="$(gofmt -l .)"
  if [ -n "$unformatted" ]; then
    echo "check: not gofmt-formatted (run gofmt -w .):" >&2
    echo "$unformatted" >&2
    return 1
  fi
  each_module go mod tidy -diff
  each_module go vet ./...
  # A Windows node is built from the same code (docs/windows.md): it must type-check there too.
  GOOS=windows go vet ./...
  each_module go run "$STATICCHECK" ./...
  hosted_runners_only
}

# Every workflow job runs on a GitHub-hosted runner: pull requests come from anyone, and no
# self-hosted runner may run their code. Allowed are the hosted labels below, directly or as
# a matrix value named runner.
hosted_runners_only() {
  local bad
  bad="$(grep -nE '^[[:space:]]*(runs-on|runner):' .github/workflows/*.yml |
    grep -vE '(runs-on|runner):[[:space:]]*(ubuntu-latest|ubuntu-24\.04|ubuntu-24\.04-arm|windows-latest|\$\{\{ matrix\.runner \}\})[[:space:]]*$' || true)"
  if [ -n "$bad" ]; then
    echo "check: workflows must run on GitHub-hosted runners only:" >&2
    echo "$bad" >&2
    return 1
  fi
}

step_test() {
  local f
  each_module go test -race ./...
  for f in examples/*host*.json; do
    go run . -config "$f" -check > /dev/null
  done
}

step_vuln() {
  each_module go run "$GOVULNCHECK" ./...
}

case "${1:-all}" in
  all)
    step_lint
    step_test
    ;;
  lint | test | vuln) "step_$1" ;;
  *)
    echo "check: unknown step '$1' (all, lint, test, vuln)" >&2
    exit 2
    ;;
esac
