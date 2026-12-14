# Pitfalls and troubleshooting

What to watch out for, what each reason for a waiting job means, and the known limits.

## What to watch out for

- **A runner executes the code of its repository on your node.** Containers and limits keep
  jobs out of each other's way; they are not a security boundary against hostile code. Offer
  classes only for private repositories whose contributors you trust; do not use the scheduler
  for public repositories ([SECURITY.md](../SECURITY.md#self-hosted-runners-and-public-repositories)).
- **A class with the Docker socket in `volumes` gives its jobs root on the node.** The same
  holds for `--privileged` and for devices in `extraArgs`, and for `"docker": {"mode":
  "privileged"}`. Jobs that need Docker get a rootless daemon of their own with
  `"docker": {}` ([Docker in a job](configuration.md#docker-in-a-job)).
- **Whoever can change the class catalog controls your nodes** ([Shared classes](configuration.md#shared-classes)).
  The override file is harmless by comparison: it can reorder and pause for at most a week.
- **The scheduler itself has root:** it holds the Docker socket and a GitHub token that may
  register runners. Give the token only the repositories of your classes, keep `.env` and
  `host.json` on the node, and switch remote updates on only if you trust everyone who can
  push to the branch the images are built from.
- **The overview page has no login.** Without a reverse proxy in front of it, anyone who reaches
  the port sees your job names and repositories, and with `"updates": true` can press Update.
- **Weights are promises.** The planner believes the `weight` and `memoryMB` of a class. A class
  that needs more than it says is throttled at its CPU quota and killed at its memory limit;
  one that says more than it needs wastes the node. The page shows per runner what it uses
  against its limits, and "at limit" when a runner runs into its memory limit.
- **Only Docker is measured.** Work on the node outside Docker is covered by the static
  `reserve…` values alone.
- **GitHub cancels a job that waits in the queue for more than 24 hours.** A paused or
  low-priority class with a long queue can run into that.
- **Labels decide where a job goes.** A job that asks for only some of the labels of a class
  still matches it, so `runs-on: [self-hosted]` alone fits every class that carries that label.
  Give each class a label of its own and ask for it.
- **A renamed or removed class leaves its scale set at GitHub** until you run `-prune`
  ([Quick start](configuration.md#a-node-on-its-own)); jobs for it then wait for a runner that never comes.

## When something is off

`curl -s 127.0.0.1:8095/status`, the overview page and `docker compose logs scheduler` all show
the same reasons.

| What you see | What it means | What to do |
|---|---|---|
| `budget` | the node is full; the status says what is free and what is needed | wait, or change weights, reserve or `max` |
| `reserved` | a more urgent class waits for room, and nothing behind it starts | wait; it frees as runners finish |
| `exclusive` | an exclusive class has jobs | wait, or end the override that made it exclusive |
| `max` | the class runs its maximum number of runners | raise `max` if the node has room |
| `paused` | an override pauses the class or the node | `prio list`, then `prio clear -id …` |
| `backoff` | runners of the class fail to start | the log names the cause: image missing, wrong `command`, a runner that exits at once |
| "the Docker daemon of … did not answer" | a class with `runner.docker` whose daemon does not start; the log has its last lines | rootless: `/dev/net/tun` missing, or user namespaces blocked; on Ubuntu 23.10 and newer `sysctl kernel.apparmor_restrict_unprivileged_userns=0` (or an AppArmor profile for Docker), else `"mode": "privileged"` with host access |
| a job's `docker` says it cannot connect | the runner image has no Docker CLI, or the job overrides `DOCKER_HOST` | use an image with the CLI (the official runner image has one) and keep `DOCKER_HOST` |
| "no connection to GitHub" on a class | its listener cannot reach GitHub; the reason is shown | usually an expired token or one without access to that repository |
| "the coordinator does not answer" on a class | a coordinated node cannot reach the coordinator | check the coordinator and the node's `report.url` |
| a job is queued at GitHub, no class shows it | no scale set matches its labels or runner group | compare `runs-on` with the labels of the class |
| a node is "no report" | a permanent node, or one with running jobs, went silent | check the node and its `report.url` and token |
| "Disk low" on a node | less than `diskGuard.minFree` is free on Docker's disk; the guard cleans up | if it stays, its last cleanup could not free enough: look for large volumes, logs or files outside Docker ([Disk guard](disk-guard.md)) |
| "disk not measured" in the log | the guard's `path` does not exist in the scheduler's container | keep the `state` volume of `compose.yml`, or set `diskGuard.path` |
| a node is amber with "update" | its scheduler differs from the page's | [Updates](updates.md) |

## Limitations

- Linux and Docker only; no Windows or macOS runners.
- Load outside the runners is covered by the static reserve and, with `externalLoad`, by what
  Docker containers use; processes outside Docker only by the reserve. The external load is
  measured every 30 seconds, so a sudden burst can overlap with runners that started just before.
- The capacity reaches GitHub with the next message poll (up to about a minute), so a job can
  still land on a node that filled up a moment before; it then waits there for room.
- Without the coordinator, a job that a node took "to wait" for room stays with that node for
  up to about five minutes, until GitHub takes it back, even when another node frees room
  sooner. The coordinator moves it at once.
- The coordinator orders jobs by each class's priority (with overrides); aging and exclusive
  classes still work on each node, not across nodes.
- The overview keeps its history in memory: after a restart the graphs start empty.
- [actions/scaleset](https://github.com/actions/scaleset) is a public preview: the API is stable,
  but the library's interfaces may change.
