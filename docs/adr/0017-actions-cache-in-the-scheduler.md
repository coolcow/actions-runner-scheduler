# The Actions cache lives in the scheduler, and the runner is patched at its start

A node can keep the Actions cache of its runners on its own disk (docs/actions-cache.md). The
scheduler answers the cache service itself, on a Docker network that only it and the runners
of classes with `actionsCache` join, and stores the archives as plain files with a JSON index
and a fixed size. Runners reach it because the scheduler starts them through a shell step that
renames `ACTIONS_RESULTS_URL` in the runner's binary, so the address the scheduler gives stays.
The repository and the branches of a cache call come only from the job's runtime token, whose
RS256 signature is checked with the standard library against GitHub's published keys (issuer
`https://token.actions.githubusercontent.com`, checked with a real token of a GitHub-hosted job
in December 2026).

## Considered Options

- **A separate cache server** (falcondev-oss/github-actions-cache-server, runscaler's
  receiver): dropped. One more container with its own database, configuration and disk to
  watch, for a homelab that wants one service per node. The scheduler already knows which
  runners should use the cache and when the disk is full.
- **A runner image of our own** with the patch built in: dropped. Every class would have to
  switch images, and the image would lag behind GitHub's. The patch at start works with the
  images people already use and falls back to GitHub's cache when it cannot apply.
- **A secret in the cache's address** to tell our runners from others: not possible. The
  clients build their calls from the address's host only (`new URL("/twirp/…", base)`), so a
  path is dropped. A network of its own, without a published port, does the job instead.
- **A volume per class** as a cache: stays possible, but shares everything between branches and
  has no limit ([T4](../threat-model.md#t4-poisoned-caches-and-shared-volumes)).
- **SQLite for the index:** dropped (ADR 0005, standard library only). The index is small and
  written whole after each save.
