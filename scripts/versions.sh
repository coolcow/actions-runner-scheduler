#!/bin/sh
# Prints the build versions of the checkout as VAR=value lines, for `docker compose build`:
#   env $(scripts/versions.sh) docker compose up -d --build
# VERSION is the release tag (v*) when the checkout is exactly one, else the commit.
# SCHEDULER_VERSION is the last commit that changed the scheduler itself and not only the
# overview page, its API, the docs or the examples, so the page marks a host only when it needs
# an update.
set -eu
cd "$(dirname "$0")/.."
echo "VERSION=$(git describe --tags --exact-match --match 'v*' 2>/dev/null || git rev-parse --short=7 HEAD)"
echo "SCHEDULER_VERSION=$(git log -1 --format=%h --abbrev=7 -- . \
  ':(exclude)internal/view' ':(exclude)internal/api' ':(exclude)Dockerfile.view' ':(exclude)compose.view.yml' \
  ':(exclude)docs' ':(exclude)examples' ':(exclude)*.md' ':(exclude)scripts' ':(exclude).github' ':(exclude)renovate.json' ':(exclude)*_test.go')"
