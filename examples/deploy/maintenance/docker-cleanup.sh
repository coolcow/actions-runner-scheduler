#!/usr/bin/env bash
# Keeps a node that runs runners from filling its disk (docs/deployment.md "Disk space").
# Only for a node whose disk guard is off ("diskGuard": {"off": true}, docs/disk-guard.md): the
# guard does the same, and only when the disk runs low.
# Runner containers are removed when their job ends (docker run --rm), but what jobs leave behind
# stays: images they pulled or built, build cache, and volumes of classes that mount one.
#
#   docker-cleanup.sh          show what would go, change nothing
#   docker-cleanup.sh run      remove it
#
# Run it daily, for example from cron:  17 3 * * *  /usr/local/bin/docker-cleanup.sh run
# Never touched: running containers, images in use, named volumes. The previous scheduler image
# that an update keeps for going back goes after IMAGE_MAX_AGE as well. Settings by environment:
#   IMAGE_MAX_AGE   unused images older than this go (default 72h)
#   CACHE_MAX       the build cache is cut to this size (default 20GB)
set -euo pipefail
MODE=${1:-show}
IMAGE_MAX_AGE=${IMAGE_MAX_AGE:-72h}
CACHE_MAX=${CACHE_MAX:-20GB}

echo "== $(date '+%F %T') $MODE"
df -h /var/lib/docker 2>/dev/null | tail -1 || df -h / | tail -1
docker system df

if [ "$MODE" != run ]; then
  echo "-- images (those no container uses and older than $IMAGE_MAX_AGE would go):"
  docker image ls --format '{{.Repository}}:{{.Tag}}  {{.CreatedSince}}  {{.Size}}' | head -50
  echo "-- (run with 'run' to remove them, and to cut the build cache to $CACHE_MAX)"
  exit 0
fi

# Stopped containers (a runner that could not start leaves one in state "created").
docker container prune -f --filter "until=24h"
# Unused images, also tagged ones, older than the limit. Images of running containers stay.
docker image prune -af --filter "until=$IMAGE_MAX_AGE"
# Build cache above the limit, oldest first.
docker builder prune -f --max-used-space "$CACHE_MAX"
docker system df
