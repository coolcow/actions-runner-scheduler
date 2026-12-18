# Configuration

How a node signs in to GitHub, what `host.json` holds, and how several nodes share their classes. [deployment.md](deployment.md) shows the ready setups; this page explains the keys.

## A node on its own

The simplest setup: one node with its own `host.json` and the GitHub App's key, no overview. For a node with the overview and the coordinator, follow [deployment.md](deployment.md) instead.

Requirements: Linux with Docker (Engine 25 or newer, with Compose), and a GitHub App that may
manage the runners of your repositories ([GitHub App](#github-app), five minutes, once for all
nodes). A personal access token works too ([without an app](#without-an-app-a-token)).

```bash
git clone https://github.com/coolcow/arsch
cd arsch
cp examples/minimal-host.json host.json    # edit: name, githubApp.clientId, reserve, and the classes with your repository
mkdir -p secrets && cp ~/Downloads/<your-app>.*.private-key.pem secrets/github-app.pem && chmod 600 secrets/github-app.pem
# Measures this node and lists the classes it would offer; changes nothing:
docker compose run --rm --no-deps scheduler -config /etc/arsch/host.json -check
docker compose up -d --build               # starts the scheduler (restart: always)
curl -s 127.0.0.1:8095/status              # budget, queue, reasons
docker compose logs -f scheduler           # what it decides, and why
```

In the workflow, ask for the labels of a class:

```yaml
jobs:
  test:
    runs-on: [self-hosted, linux, check]
```

`docker compose down` stops the scheduler; running runners finish their job. `host.json` and
`.env` stay out of Git. The scheduler builds no images: the runner images of your classes must
exist on the node or in a registry.

A scale set stays registered at GitHub when its class is renamed or removed (it is never deleted
on shutdown, so queued jobs wait). After such a change, `docker compose run --rm --no-deps
scheduler -config /etc/arsch/host.json -prune` deletes the scale sets of
this node (`<class>-<node>`) whose class is no longer in `host.json`; those of other
nodes stay. It refuses with a `catalog`, where `host.json` alone does not list all classes.

## GitHub App

The scheduler signs in to GitHub as a GitHub App: once for all your nodes, with only the
rights it needs, tokens that last an hour and renew themselves, and no person's account behind
it. Create it once:

1. GitHub → your organization's (or your own) **Settings → Developer settings → GitHub Apps →
   New GitHub App**. Any name and homepage URL; untick **Webhook → Active** (the scheduler needs
   no webhooks).
2. **Repository permissions:** **Administration: Read and write** (to register runners) and
   **Contents: Read-only** (for the override file, the class catalog and the update check);
   Metadata stays read-only.
3. **Create GitHub App**, note its **Client ID**, and under **Private keys** generate a key: the
   browser downloads a `.pem` file.
4. **Install App** on the account or organization, for the repositories of your classes and of
   the override file (or all of them).

On every node, the key goes to `secrets/github-app.pem` next to `compose.yml` (readable by its
owner only, never in Git), and `host.json` names the app:

```json
"githubApp": { "clientId": "Iv23li…", "privateKeyFile": "/etc/arsch/secrets/github-app.pem" }
```

With more than one node, the overview can keep the key for all of them instead
([Sign in through the overview](#sign-in-through-the-overview)). The scheduler finds the
installation through the repository of its first class
(`installationId` sets it instead). The override file, the class catalog and the update check
read with the app as well, unless their `tokenEnv` names a variable that is set. Whoever has the
key can manage the runners of every repository the app is installed on: keep it on the nodes,
and replace it under **Private keys** if one leaks.

### Sign in through the overview

With several nodes and an [overview](coordinator.md#the-overview), the key need not be on every node:
the coordinator beside the overview keeps it ([Configure in one place](coordinator.md#configure-in-one-place)
says how to start it), and each node gets tokens from it with its report token.
A token lasts an hour, holds only the repositories the node asks for, and only the rights it
needs: **Administration** for the repositories of its classes, **Contents: read** for the files
it reads. In the overview's `view.json`:

```json
"githubApp": { "clientId": "Iv23li…", "privateKeyFile": "/etc/arsch/secrets/github-app.pem" }
```

with `coordinator` as below and the key in `secrets/github-app.pem` next to `compose.view.yml`
(owned by the user the coordinator runs as: `sudo chown 65534:65534 secrets/github-app.pem
&& sudo chmod 400 secrets/github-app.pem`),
which only the coordinator mounts, and in each node's
`host.json`, next to its `report`:

```json
"githubApp": { "viaOverview": true }
```

The node then needs no key and no GitHub token, only its report token. It asks at
`/api/host/token` of the overview's address, next to `/api/report`, and the overview forwards
it to the coordinator, so a login in front of the overview lets that path through as well
([docs/overview.md](overview.md#login)). While the coordinator is down, the
nodes keep their runners and tokens; after about an hour without it they register no new
runners until it is back. A node gets tokens only for the repositories its configuration in the
coordinator names: **Administration** for those of its classes, **Contents: read** for its
override file, class catalog and update source. A node whose configuration the coordinator does
not keep (its `host.json` holds its classes) gets none, unless `view.json` says
`"coordinator": {"ownConfigNodes": true}`; then it may ask for any repository the app is
installed on, so install the app only where your classes and files are.

### Without an app: a token

A [fine-grained personal access token](https://github.com/settings/personal-access-tokens) with
access to the repositories of your classes and the permissions **Actions** and **Administration**
(read and write), plus **Contents: read** on the override repository if you use overrides, works
the same way. Leave `githubApp` out of `host.json` and put the token into `.env`:

```bash
echo 'GITHUB_RUNNER_ACCESS_TOKEN=github_pat_…' > .env && chmod 600 .env
```

It is quicker to try, but it acts as you, can reach every repository you gave it, and expires.

## `host.json`

One JSON file per node, `host.json`. Examples:
[`examples/minimal-host.json`](../examples/minimal-host.json) (the least a node needs),
[`examples/host.json`](../examples/host.json) (two repositories and a release class, with overview
page, overrides and updates: each of those needs its own setup, described below),
[`examples/gpu-host.json`](../examples/gpu-host.json) and
[`examples/laptop-host.json`](../examples/laptop-host.json) (a temporary node that offers at
most 4 cores and 8 GB, on weekday nights and weekends). A field the scheduler does not know is an
error, so a typo does not pass silently.

| Field | Meaning |
|---|---|
| `name` | node name in the scale set names (`<class>-<name>`): lower case, digits, `-` |
| `reserveCpus`, `reserveMemoryMB` | what the node keeps for other work |
| `offerCpus`, `offerMemoryMB` | the most the node gives to runners, whatever is free (0 = no cap) |
| `externalLoad` | count what Docker containers outside the runners use (databases, app instances) against the budget, on top of the reserve: `ignore` (container name patterns such as `ci-*` for containers that jobs start themselves, which their class weight already covers), `windowMinutes` (how long a peak keeps its room, default 5) |
| `lifetime` | `permanent` (a server: silence is a fault, default) or `temporary` (a desktop or laptop that comes and goes) |
| `schedule` | when the node takes new jobs: `timeZone` (IANA, default local) and `windows` with `days` (`mon` … `sun`, empty = every day), `from`, `to` (`HH:MM`; past midnight when `from` is later, the whole day when equal). Outside them it tells GitHub that it has no room, so other nodes get the jobs; jobs it already took still run |
| `runnerGroup` | runner group (default `default`) |
| `preference` | with the coordinator: how much to prefer this node among those that would start a job at once, on top of its measured speed. `factor` (default 1; 0 = only when no other node starts it), `classes` (a factor per class name). See [Faster nodes first](coordinator.md#faster-nodes-first) |
| `diskGuard` | how the node keeps the disk of Docker's data from filling up ([Disk guard](disk-guard.md)): `minFree` (default `"10%"`), `targetFree` (default `"20%"`), `keepImages`, `path`, `off`. On without the key. Stays in the node's own `host.json` with the coordinator |
| `actionsCache` | keep the Actions cache of classes with `actionsCache` on this node ([Actions cache](actions-cache.md)): `maxGB` (required), `minFreeGB` (default 5), `maxAgeDays` (default 14), `dir`. Stays in the node's own `host.json` with the coordinator |
| `imageCache` | keep the Docker Hub images that the Docker daemons of classes with `runner.docker` pull on this node ([Image cache](#image-cache)): `maxGB` (required), `minFreeGB` (default 5), `maxAgeDays` (default 14), `dir` (default `/var/lib/arsch/image-cache`). Stays in the node's own `host.json` with the coordinator |
| `coordinated` | take the jobs from the coordinator instead of listening to GitHub ([One coordinator for all nodes](coordinator.md#one-coordinator-for-all-nodes)); `classes[].coordinated` overrides it per class |
| `githubApp` | sign in as a GitHub App ([GitHub App](#github-app)): `clientId`, `privateKeyFile` (path in the container), `installationId` (optional) |
| `tokenEnv` | without `githubApp`: environment variable with the token (default `GITHUB_RUNNER_ACCESS_TOKEN`) |
| `statusAddr` | address of the node's status page (`GET /`) and of `/status`, `/api/state` and `/healthz`, e.g. `127.0.0.1:8095`; with `report` the page has a button to this node in the overview; a Windows node takes `127.0.0.1:8095` without it ([windows.md](windows.md#status-page-and-icon)) |
| `report` | report to an overview page: `url`, `tokenEnv` (default `RUNNER_SCHEDULER_REPORT_TOKEN`), `intervalSeconds` (default 10; a job that starts or ends is reported at once, at most every 2 seconds) |
| `catalog` | read the classes shared by all nodes (see [Shared classes](#shared-classes)): `repo`, `branch` (default `priority`), `path` (default `classes.json`), `classes` (the names this node offers; empty = all it can run), `tokenEnv`, `intervalSeconds` (default 60) |
| `overrides` | read priority overrides from a repository at GitHub (without it, a node with `report` follows the overrides the coordinator keeps, [overrides.md](overrides.md)): `repo` (`owner/repo`), `branch` (default `priority`), `path` (default `priority.json`), `tokenEnv` (default: the node's token, or the GitHub App), `intervalSeconds` (default 60) |
| `update` | update from the overview page (see [Updates](updates.md)): `auto` (follow the page's version without a button), `repo` (source repository, default the project's), `tokenEnv` (a token that may read `repo`, default the node's token), `image` (published image without tag, default `ghcr.io/<owner>/arsch`), `registryTokenEnv` (a token that may pull a private image, default `RUNNER_SCHEDULER_REGISTRY_TOKEN`; empty = public image) |
| `classes[].name`, `repo`, `labels` | job kind, repository URL, labels for `runs-on` |
| `classes[].weight`, `memoryMB` | CPU units and memory of one runner (memory default 1024 MB) |
| `classes[].priority`, `max`, `agingMinutes`, `exclusive` | priority (smaller first), maximum runners, aging step, exclusive mode |
| `classes[].warm` | idle runners the node keeps started for the class, so a job starts at once (0 to 20, default 0). They count against the budget and `max`, and give way to any waiting job ([warm runners](how-it-works.md#warm-runners)) |
| `classes[].allowPublicRepository` | `true` lets the class run jobs of a **public** repository. Without it the scheduler asks GitHub (without a token) whether the repository is public, at most once an hour, and refuses a public one: anyone could run code on the node through a pull request. Do not set it unless you have read [SECURITY.md](../SECURITY.md#self-hosted-runners-and-public-repositories) |
| `classes[].actionsCache` | `true`: the runners keep `actions/cache` and the setup actions' caches on the node, where it has an `actionsCache`; elsewhere GitHub's as before ([Actions cache](actions-cache.md)) |
| `classes[].requires` | node features the class needs, e.g. `gpu`, `gpu:nvidia`, `gpu:wsl` |
| `classes[].runner` | `image`, `command` (starts the runner with `ACTIONS_RUNNER_INPUT_JITCONFIG`), `user`, `env`, `volumes`, `devices`, `gpus` (`docker run --gpus`), `memory`, `cpus`, `burst` (CPU shares by weight instead of a hard quota: the runner may use idle cores, the planner still counts only its weight), `extraArgs` (more `docker run` flags; the last one wins, so `["--pids-limit", "-1"]` lifts the default limit of 8192 processes), `hardening` (below) |
| `classes[].runner.kind` | `container` (the default) or `process`: on a Windows node, the official runner as a process in a fresh directory per job, with `version` (`latest`, the default, or a release such as `2.330.0`), `env`, `cpus` and `burst` only. Host access, never for public repositories ([Windows nodes](windows.md)) |
| `classes[].runner.docker` | a Docker daemon of its own for every runner, gone with the job ([Docker in a job](#docker-in-a-job)): `mode` (`rootless`, the default, or `privileged`), `image` (default Docker's official `docker:dind-rootless` or `docker:dind`), `memoryMB` and `cpus` (the daemon's share of the class's `memoryMB` and CPU, default half of each) |
| `classes[].runner.hardening` | how much a job may do in its container. `preset`: `standard` (the default: setuid programs such as `sudo` raise no rights, and the capabilities ordinary jobs never use, raw sockets, device files and the audit log, are dropped), `strict` (no capability at all, for code you do not trust) or `off` (Docker's defaults). Switches override the preset: `sudo` (`true` allows it), `keepCapabilities` (give back some that the preset drops, such as `NET_RAW` for `ping`; only Docker's default ones), `dropCapabilities` (drop more). `lan`: `false` keeps the runners out of the LAN, `lanAllow` lists what they may still reach ([Internet only](#internet-only)). The job flow with one node chosen shows each class's hardening and marks every departure from `standard` |

Notes:

- With `externalLoad`, the node measures its other containers every 30 seconds
  (`docker stats`) and leaves room for the peak of the last `windowMinutes`, in whole cores
  (rounded, so a few idle containers cost nothing). A rising load only holds back new runners;
  running jobs are never stopped. The overview shows the load beside the meters.
- The JIT configuration reaches the runner only through its environment, never through the
  argument list, where `ps` would show it.
- `command` is `["/home/runner/run.sh"]` in the official `ghcr.io/actions/actions-runner` image
  and `["/actions-runner/run.sh"]` in `myoung34/github-runner`. An image that runs as root needs
  `"env": {"RUNNER_ALLOW_RUNASROOT": "1"}`.
- Named Docker volumes in `volumes` give ephemeral runners a cache (e.g. the Go build cache).
  `actionsCache` is the safer way for most caches: it keeps GitHub's rules per repository and
  branch and has a size limit ([Actions cache](actions-cache.md)).
- A runner that cannot be registered or started, or that exits within its first minute without
  taking a job, is a failed start: the class waits 30 s before the next one, doubling after each
  further failure up to 10 minutes. The status shows it as `backoff`.
- Several nodes can offer the same class: without the coordinator, each registers its own scale set with the same
  labels. Each tells GitHub, as its scale set's capacity, how many jobs of the class it can start
  right now within its budget (updated every few seconds), so GitHub offers a job only to a
  node that can start it, and a busy node does not hold a job that an idle one could run.
  One exception keeps the reservation working: when the most urgent class does not fit only
  because runners of less urgent classes use the budget, the node takes one job of it to wait.
  Its budget then goes to that job as runners finish, instead of to the next small job. Jobs that
  GitHub holds back for a class (`available` in the status) count as waiting for aging, so a low
  priority class that takes no job still gains priority and gets its turn.
- GitHub takes a job back that waited a few minutes on a node and assigns it anew a moment
  later. The class keeps its place in the meantime (`expected` in the status), so no less urgent
  job slips in.
- NVIDIA GPUs in containers need the NVIDIA Container Toolkit (`"gpus": "all"` or the CDI device
  `nvidia.com/gpu=all` in `devices`); browsers also want `NVIDIA_DRIVER_CAPABILITIES=all` and a
  large `/dev/shm` (`"extraArgs": ["--ipc=host"]`). Intel and AMD GPUs come in through
  `"devices": ["/dev/dri"]`.
- A Windows node running the scheduler in WSL2 has no `/dev/dri`; its GPU shows up as `wsl`
  (the `/dev/dxg` device of WSL). Browsers reach it through Mesa's d3d12 driver:
  `"devices": ["/dev/dxg"]`, the volume `/usr/lib/wsl:/usr/lib/wsl:ro` and the environment
  `LD_LIBRARY_PATH=/usr/lib/wsl/lib`, `GALLIUM_DRIVER=d3d12` (see `examples/laptop-host.json`).

## Docker in a job

Jobs that build or run images (`docker build`, `docker compose`, Testcontainers) need a Docker
daemon. Mounting the node's socket (`/var/run/docker.sock` in `volumes`) gives them root on the
node and every other job's containers. Give the class a daemon of its own instead:

```json
{"name": "images", "repo": "https://github.com/example-org/web", "labels": ["images"],
 "weight": 2, "memoryMB": 4096,
 "runner": {"image": "ghcr.io/actions/actions-runner:latest", "command": ["/home/runner/run.sh"],
            "docker": {}}}
```

Every runner of the class then gets a second container, `<runner>-docker`, that starts before it
and goes with it:

- **Its own daemon.** The job finds it through `DOCKER_HOST` (`tcp://127.0.0.1:2375`); the
  runner image needs the Docker CLI, which the official runner image has. The job sees neither
  the node's containers nor those of other jobs, and other jobs and containers cannot reach its
  daemon or the ports it publishes, which bind to `127.0.0.1`: `docker run -p 8080:80` is
  `localhost:8080` for the job.
- **Rootless by default.** The daemon runs as an unprivileged user in Docker's official
  `docker:dind-rootless` image, without `--privileged`. A job that breaks out of its containers
  is that user, not root on the node. Such a class needs no host access. Jobs that need privileged
  containers themselves (kind, k3d) take `"mode": "privileged"`: root on the node, so host access
  ([T3](threat-model.md#t3-escape-through-a-class-with-access-to-the-node)).
- **Nothing stays on the disk.** Images, layers and build cache live in the daemon's anonymous
  volumes and are deleted with it when the job ends. The scheduler also removes, every minute,
  every daemon whose runner is gone (a crash, a restart of the scheduler), with its volumes. A job
  can still fill the disk while it runs, as it can in its runner container; keep Docker's data
  on a partition of its own ([T19](threat-model.md#t19-a-full-disk)).
- **Inside the class's budget.** `weight` (or `runner.cpus`) and `memoryMB` cover runner and
  daemon together: the daemon gets `docker.cpus` and `docker.memoryMB` (default half of each)
  as its limits, the runner the rest. With `burst`, both share idle cores in that proportion.
  So `runner.memory` is left out, and `extraArgs` cannot change the runner's network (`-p`,
  `--add-host`, `--dns` and the like): it shares the daemon's. The external load does not count
  the daemons.
- **Jobs in containers.** A job with `container:` or `services:` asks the daemon to mount the
  runner's work directory and externals. The runner and its daemon therefore share both, in two
  volumes per runner (`<runner>-work`, `<runner>-externals`) at the same paths: the `_work` and
  `externals` directories beside the runner's command (`/home/runner/run.sh`: `/home/runner`). In
  a rootless daemon's containers the runner's uid and gid (read from its image) are the same as
  outside, so a container user of that uid owns the checkout, and root there may write it too. A
  devcontainer adopts the runner's uid on its own; a `container:` job with another user
  (`options: --user 1000`) cannot write the checkout. The volumes go with the runner like the
  daemon.
- **Faster pulls:** each job starts with an empty daemon. A registry mirror in the node's Docker
  (`registry-mirrors` in `daemon.json`) does not reach it; the node's [image cache](#image-cache)
  does.

Rootless needs on the node: Linux 5.11 or newer, `/dev/net/tun` (present on common
distributions) and unprivileged user namespaces. On Ubuntu 23.10 and newer, AppArmor restricts
those; if the daemon does not start, see [Troubleshooting](troubleshooting.md#when-something-is-off).

## Internet only

A job runs whatever its dependencies bring. A poisoned package release that reaches a pull
request (a dependency bot opens one on its own) runs on the node and can scan and attack your
LAN from there: routers, admin pages, the other nodes. Keep such classes out of it:

```json
"runner": {"image": "ghcr.io/actions/actions-runner:latest", "command": ["/home/runner/run.sh"],
           "hardening": {"lan": false, "lanAllow": ["192.168.1.5"]}}
```

- **What stays reachable:** the internet (GitHub, registries, package mirrors), DNS through
  Docker (a resolver in your LAN still answers), the node's [Actions cache](actions-cache.md)
  and [image cache](#image-cache), and the IPv4 addresses and networks in `lanAllow`, such as
  a package mirror in your LAN.
- **What does not:** every private address (10/8, 172.16/12, 192.168/16), shared address space
  (100.64/10, also Tailscale), link-local (169.254/16, also cloud metadata) and the other
  special-purpose ranges, the node itself, and the other containers on the runner's Docker
  network. A refused address fails at once ("permission denied"), it does not time out.
- **How:** every runner gets a small container `<runner>-net`, the scheduler's own image with
  no capabilities, that holds its network namespace. A short helper sets routes there that
  refuse those ranges, checks them, and ends; only then do the runner and its Docker daemon
  start, in that namespace, without the right to change its routes. If the routes cannot be set
  or checked, the runner does not start. They live as long as the runner: nothing on the node
  to set up, and nothing to restore after a restart of the node or Docker. IPv6 is switched off
  for these runners, link-local addresses included: the runner does not start while its
  namespace has any IPv6 address but loopback. Runners without a cache are on a Docker network of their own,
  `arsch-internet`.
- **With [Docker in a job](#docker-in-a-job):** the daemon is in the same namespace, so the
  job's containers are kept out too. Rootless only: a privileged daemon could change the routes.
- **Not with:** `runner.kind` `process`, the preset `off` or `keepCapabilities` `NET_RAW` (a raw
  socket sends frames past the routes), `extraArgs` that touch the network (`--network`, `-p`,
  `--add-host`, `--dns` and the like) or add `NET_ADMIN`, `NET_RAW`, `SYS_ADMIN` or all
  capabilities, or `--privileged`, and mounts that could hand over the socket of the node's
  container engine: `volumes`, `-v`, `--volume` or `--mount` of a `.sock` file or of `/`, `/run`,
  `/var/run` or a directory in them, and `--volumes-from`. Through that socket a job could start a
  container outside the block. The node refuses such a class. It cannot tell a socket elsewhere
  inside a mounted directory (say a home directory with a rootless daemon's socket): mount only
  what the jobs need.
- **Limits:** the node's public address, and whatever you publish on the internet, is reached
  like any other internet host. Broadcast and multicast on the runner's own Docker network are
  not covered: a job can still send such a datagram to the node and the containers there
  (service discovery), but it cannot send anything back to an answer, nor open a connection. Nodes older than this option refuse a configuration with it;
  update the nodes first. The scheduler must run in a container (it does in every example).

For a whole node instead of a class, see
[`runner-firewall.sh`](../examples/deploy/maintenance/runner-firewall.sh).

## Image cache

Each job's own Docker daemon starts empty, so every job pulls its images again from Docker Hub:
slow, and the node soon reaches Docker Hub's limit for anonymous pulls. Give the node an image
cache in its own `host.json`:

```json
"imageCache": {"maxGB": 30}
```

The scheduler then answers as a registry mirror for Docker Hub on a Docker network of its own,
`arsch-images` (port 8097), and the daemon of every runner with `runner.docker` joins it and
pulls through it (`--registry-mirror`). A class that also uses the [Actions cache](actions-cache.md)
stays on that cache's network, where the mirror answers too. The first job that pulls an image fetches it; the next ones get its layers
from the node.

- **Never in the way.** What the cache cannot serve, the daemon pulls from Docker Hub itself, as
  without it: a private image, a full cache, a scheduler that restarts.
- **Only public images.** The cache pulls anonymously and never passes on a job's credentials,
  so it holds only what anyone may pull, and one job cannot read another's private images
  through it. A job that signs in to Docker Hub pulls its private images directly.
- **Always current.** A tag is asked at Docker Hub on every pull (a `HEAD` request, which
  Docker Hub's pull limit does not count), so a moved tag such as `latest` is seen at once. Only
  content the cache does not hold yet counts as a pull. When Docker Hub cannot be reached, a tag
  the cache knows still resolves.
- **Checked content.** Layers and manifests are kept under their digest and checked against it,
  so a broken download is never served.
- **A fixed size.** It never holds more than `maxGB`, keeps `minFreeGB` (default 5) free on its
  disk and gives way when the disk fills for other reasons; the least recently pulled layers go
  first, and what no job pulled for `maxAgeDays` (default 14) goes too. A layer larger than the
  room left is passed on without being kept.
- **Docker Hub only.** A daemon uses a mirror only for Docker Hub; images from `ghcr.io` and other
  registries are pulled from there as before.

The node's page shows what the cache holds and how much of the jobs' pulls came from the node; the
metrics are `runner_scheduler_image_cache_*` ([REST API](api.md#metrics)). Like the Actions
cache, it keeps its files in the scheduler's volume (`/var/lib/arsch`), and the coordinator
cannot turn it on or change it. Why the cache lives in the scheduler:
[ADR 0019](adr/0019-image-cache-in-the-scheduler.md).

## Shared classes

With several nodes, the same class (repository, labels, image, weight) would otherwise be
written into every `host.json`. Instead, put the classes into one file in a repository,
`classes.json` by default ([`examples/classes.json`](../examples/classes.json), the same format as
`classes` in `host.json`), and give each node a `catalog`:

```json
{"name": "workstation", "lifetime": "temporary", "offerCpus": 4, "offerMemoryMB": 8192,
 "catalog": {"repo": "example-org/runner-classes", "branch": "main", "classes": ["web-check", "docs"]}}
```

The node still decides everything about itself: its budget, reserve, schedule and which
classes it takes (`classes`, or all it can run). Classes only one node has (a GPU class with
its devices) stay in its own `host.json`; a name in both is an error. The node reads the file
at start, retrying until GitHub answers, and then once a minute. When its classes change, it
sets up its scale sets anew; busy runners keep running and are adopted again. An invalid file
changes nothing: the node keeps the classes in force and logs why.

**The catalog decides what runs on your nodes:** which image, with which volumes, devices and
`docker run` flags. Whoever may change that file can get root on every node that reads it.
Keep it where changes are reviewed, and not next to the priority overrides, which are meant to
be written by many hands. The scheduler warns at start when both lie on the same branch, which
is where the defaults put them (`branch` is `priority` for both).

## Moving workflows over

Jobs reach ARSch only when their `runs-on` asks for the labels of a class. `-migrate` finds every
`runs-on` in a repository's `.github/workflows` and moves the ones you name, so you need not
edit each file by hand. It needs no `host.json`; the token comes from `GITHUB_TOKEN`.

```bash
export GITHUB_TOKEN=$(gh auth token)      # or a fine-grained token for these repositories
# 1. What do the jobs ask for today? Changes nothing.
arsch -migrate example-org/app,example-org/site
# 2. What would move? Still changes nothing.
arsch -migrate example-org/app,example-org/site \
  -map 'ubuntu-latest=self-hosted,linux,check' -map 'self-hosted,linux=self-hosted,linux,heavy'
# 3. One pull request per repository, from the branch arsch/runs-on.
arsch -migrate example-org/app,example-org/site -map 'ubuntu-latest=self-hosted,linux,check' -open-pr
```

With the image instead of a local build: `docker run --rm -e GITHUB_TOKEN ghcr.io/coolcow/arsch -migrate …`.

- A rule `from=to` matches a job that asks for exactly the labels `from`, in any order and
  case; a job that asks for more or fewer stays as it is.
- Only the `runs-on` lines change; comments, order and the rest of the file stay. A `runs-on`
  with an expression (`${{ matrix.os }}`) or a runner group is listed as "left alone": change
  those by hand.
- **Public repositories are skipped,** because ARSch runs no jobs of them
  ([SECURITY.md](../SECURITY.md)).
- For `-open-pr` the token needs **Contents**, **Pull requests** and **Workflows** with write
  access (a classic token: `repo` and `workflow`). Listing needs only read access.
- Merge a pull request once a node offers the class for that repository; until then its jobs
  wait in the queue.
