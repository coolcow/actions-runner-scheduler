# Actions cache on the node

`actions/cache`, the caches of the setup actions (`setup-node`, `setup-go`, `setup-python`,
`setup-java` …) and every other client of GitHub's cache service can keep their archives on the
node instead of at GitHub. A restore then comes from the node's disk instead of over the
internet, and GitHub's 10 GB per repository no longer limit you.

The cache is part of the scheduler: no extra container, no database. It is off until you turn it
on, and it never takes more disk than you give it.

## Turn it on

In the node's `host.json`, give the cache a size:

```json
{
  "name": "build-1",
  "actionsCache": { "maxGB": 20 },
  "classes": [
    {
      "name": "web-check",
      "repo": "https://github.com/example-org/webapp",
      "labels": ["self-hosted", "linux"],
      "weight": 1,
      "actionsCache": true,
      "runner": { "image": "ghcr.io/actions/actions-runner:latest", "command": ["/home/runner/run.sh"] }
    }
  ]
}
```

and set `"actionsCache": true` on every class whose jobs should use it. Restart the scheduler
(`docker compose up -d`). Nothing changes in the workflows.

| Field of `actionsCache` | Meaning |
|---|---|
| `maxGB` | required: the most the cache keeps, uploads in progress included |
| `minFreeGB` | what the cache always leaves free on its disk, whatever `maxGB` allows (default 5) |
| `maxAgeDays` | an archive nobody restored for that many days goes (default 14) |
| `dir` | where the files are, in the scheduler's container (default `/var/lib/arsch/actions-cache`, in the `state` volume of `compose.yml`) |

`actionsCache` belongs to the node: with the coordinator it stays in the node's own `host.json`,
and the coordinator can neither turn it on nor point the runners elsewhere. The class setting
`actionsCache` can come from the coordinator; on a node without a cache, such a class uses
GitHub's cache as before. `-check` prints what the node would do.

## The disk stays yours

- The cache never holds more than `maxGB`. When a new archive needs room, the archives that
  were restored longest ago go first. An archive larger than `maxGB` is refused.
- It always leaves `minFreeGB` free on its disk. When the disk fills up for other reasons
  (images, logs), the cache gives way within a minute, down to nothing if it must.
- An archive nobody restored for `maxAgeDays` goes; an upload that stalls for an hour (a
  cancelled job) goes too.
- A save the cache refuses for want of room is a warning in the job, as at GitHub; the job goes
  on.

The page shows on every node card what the cache holds of its limit, and on the node's page the
archives, the repositories, how many restores found something, what was removed and the free
disk. The REST API has the same as `actionsCache` in the node's state, `/metrics` as
`runner_scheduler_actions_cache_*`.

## How it works

1. The scheduler answers the cache service of GitHub Actions (version 2, the one GitHub runs
   since 2025) on port 8096, on a Docker network of its own, `arsch-cache`. It creates the
   network and joins it when it starts.
2. A runner of a class with `actionsCache` starts on that network with
   `ACTIONS_RESULTS_URL=http://arsch-cache:8096/`. A class with its own Docker daemon
   (`runner.docker`) shares the daemon's network, so there the daemon joins `arsch-cache`.
3. The runner sets `ACTIONS_RESULTS_URL` from GitHub on every job, which would send the cache
   back to GitHub. So the scheduler starts the runner through a short shell step that renames
   that one variable in the runner's `bin/Runner.Worker.dll` (the same patch as
   [falcondev-oss/github-actions-cache-server](https://github.com/falcondev-oss/github-actions-cache-server)).
   The address the scheduler gave stays.
4. Cache calls are answered on the node. Everything else of the results service, artifacts
   for example, the scheduler passes on to GitHub unchanged.

The runner image needs `/bin/sh` and `sed`, and the runner's files must be writable by the
container's user: true for `ghcr.io/actions/actions-runner` and `myoung34/github-runner`. A
runner the scheduler cannot patch still runs; its job then uses GitHub's cache, and the
container log says `arsch: … not patched`.

## Repositories stay apart

Every cache call carries the job's runtime token, which GitHub signs. The scheduler checks the
signature against GitHub's published keys and takes the repository and the branches from the
token alone, never from the request:

- A job sees only the archives of its own repository.
- It saves into its own branch (or pull request) and restores from it and from the branches
  GitHub lets it read, such as the default branch: the same rules as GitHub's cache. A pull
  request cannot write into the cache of `main`.
- Upload and download addresses are signed by the node and a download address works for an
  hour.
- The cache listens only on the scheduler's address on the `arsch-cache` network, which only
  the scheduler and its cache runners join. Nothing is published on the node, and the
  scheduler's status port refuses what the runners on that network send it. A published status
  port still works: Docker may bring it in over that network, but from its gateway.

More in the [threat model](threat-model.md#t4-poisoned-caches-and-shared-volumes).

## Limits

- Clients of the old cache service (version 1) are not answered; GitHub switched them off in
  2025.
- Containers that a job starts itself through the Docker socket (for example BuildKit with
  `cache-to: type=gha`) are not on the `arsch-cache` network and keep using GitHub's cache.
- A class that picks its own network (`--network` in `extraArgs`) cannot reach the cache and
  keeps GitHub's; `-check` says so.
- Only github.com: the calls that are not about the cache go to github.com's results service,
  so GitHub Enterprise Server and GHE.com with data residency are not supported yet.
- The scheduler must run in a container (as in `compose.yml`). If it cannot set up the network
  or open its port, the page says why and the runners use GitHub's cache.
- When GitHub makes a runner update itself before a job, the new runner is not patched and
  that job uses GitHub's cache. Keep the runner image current.
- The results service's calls for artifacts go through the scheduler to GitHub (the files
  themselves go straight to GitHub's storage). While the scheduler restarts or updates, those
  calls and saves in progress fail like at a short network fault: `actions/cache` warns and
  goes on, the artifact actions try again.
