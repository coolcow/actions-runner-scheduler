# Actions Runner Scheduler (ARSch)

**Priority scheduling for self-hosted GitHub Actions runners.** Ephemeral runners for the jobs
of several repositories start in priority order and only as far as each node's CPU and memory
budget allows. A small service on every node starts the runners; one optional coordinator decides
for all nodes which job goes where. It needs no Kubernetes and no inbound connections.

Website: [arsch.dev](https://arsch.dev)

> **For private repositories only.** Every job runs code of its repository on your node,
> inside your network. With a public repository, anyone can open a pull request whose code then
> runs there. Do not offer classes for public repositories
> ([why, and what to do if you must](SECURITY.md#self-hosted-runners-and-public-repositories)).

> Status: young, in daily use on a handful of nodes. Configuration and API may still change
> before 1.0; [CHANGELOG.md](CHANGELOG.md) says what did. Not affiliated with GitHub.

![Overview page with demo data](docs/overview.png)

## The problem

You run your own nodes for GitHub Actions, and several repositories share them. GitHub hands
each job to any idle runner whose labels match. It does not care how loaded the node already is,
and it knows no priority between jobs or repositories. The usual setups only move the shortage
around:

- **A fixed number of runners per repository** either overbooks the node (heavy jobs time out
  next to light ones) or leaves it idle while another repository's queue grows.
- **CPU shares, pauses and "yield" scripts** per runner do not see the jobs of the other projects,
  and every new repository needs new rules.
- **Autoscalers** start a runner for every waiting job up to a per-repository maximum. Each scale
  set is scaled on its own, so nothing decides which job should get the node first.

The principle here: **queue instead of overload.** A job waits in the GitHub queue, where the wait
does not count against `timeout-minutes`, rather than starving next to other jobs until it times
out.

## What it is for, and what not

It fits when

- one to a handful of Linux nodes with Docker run the CI of several repositories;
- the jobs differ in weight and urgency: a release build and a docs build, browser tests and
  linters;
- the nodes also do other work, sit behind NAT, or come and go like a workstation at night;
- you want to see for every waiting job *why* it waits.

It is not

- an autoscaler that creates nodes: it fills the nodes you have;
- a sandbox: a job runs code of its repository on your node, so it is for private
  repositories whose contributors you trust, not for public ones
  ([What to watch out for](docs/troubleshooting.md#what-to-watch-out-for));
- a replacement for GitHub's queue: jobs wait at GitHub; the scheduler decides which node
  takes a job and when it starts a runner for it;
- for Windows or macOS runners.

## Nodes, overview and coordinator

![The coordinator holds one scale set per class at GitHub and hands each job to a node with room; the nodes report their room and fetch their jobs outbound and run the runners; the overview shows all of them](docs/deployment.svg)

- **A service on every node that runs jobs.** It starts the runners and keeps the node
  within its budget. Without a coordinator it also does the scheduling: it talks to GitHub by
  itself, decides alone which job to start, and keeps working when the overview is away.
- **One overview for all of them,** optional: on one of the nodes or anywhere else. Nodes
  report to it outbound; it needs no list of them and never connects to a node.
- **A coordinator beside the overview,** optional: its own container, usually on the same
  host. It keeps the nodes' settings and the GitHub App's key and hands each node its
  settings and short-lived tokens, so a node needs only its address and its own token
  ([Configure in one place](docs/coordinator.md#configure-in-one-place)). The overview holds neither.
- **Jobs from the coordinator,** optional per node: the coordinator holds one scale set per
  class for all nodes, sees the room of every node and gives each job to one that has room,
  the most urgent class first ([One coordinator for all nodes](docs/coordinator.md#one-coordinator-for-all-nodes)).
  The nodes then only run what it hands them. It is the one place that must not fail: while it
  is down, running jobs finish, but no new ones start on coordinated nodes.
- **An Actions cache on the node,** optional: `actions/cache` and the setup actions save and
  restore on the node's disk instead of at GitHub, per repository and branch as at GitHub, and
  never beyond the size you give it ([Actions cache](docs/actions-cache.md)).
- **An image cache on the node,** optional: the Docker daemons of the jobs pull Docker Hub's
  images through the node, so the next job gets them from the disk, within the size you give it
  ([Image cache](docs/configuration.md#image-cache)).
- **A disk guard on every node:** when the disk of Docker's data runs low, the node cleans up
  in steps, leftovers first and its caches last, until there is room again. Running
  jobs, volumes and the classes' images stay; no cron job needed ([Disk guard](docs/disk-guard.md)).
- **Windows nodes,** optional and for your own private repositories: the official runner as a
  process in a fresh directory per job, capped in memory and CPU ([Windows nodes](docs/windows.md)).
- **A single node** needs only its own service, and the overview can run next to it.
- **Updates from the page:** the Update button tells a node in the answer to its report, and
  the node pulls the new version itself ([Updates](docs/updates.md)).

## Try it in a minute

The overview page has a demo with made-up nodes. It needs Go and nothing else: no GitHub
token, no Docker, no runners.

```bash
git clone https://github.com/coolcow/arsch
cd arsch
go run . -view examples/view.json -demo      # http://localhost:8080
```

With [`examples/view-api.json`](examples/view-api.json) instead, the demo also serves the REST API
and keeps overrides in memory, so the API and the MCP server can be tried the same way
([docs/api.md](docs/api.md), [examples/mcp](examples/mcp/README.md)).

## Quick start

One node with the overview, the coordinator and the scheduler, from one compose file.
Requirements: Linux with Docker Engine 25 or newer and Compose v2.24 or newer, and a
[GitHub App](docs/configuration.md#github-app) installed on the repositories of your classes
(five minutes, once for all nodes).

```bash
git clone https://github.com/coolcow/arsch
cd arsch/examples/deploy/single-host
cp view.example.json view.json && cp host.example.json host.json && cp env.example .env && chmod 600 .env
sed -i "s/^OVERVIEW_SECRET=.*/OVERVIEW_SECRET=$(openssl rand -hex 32)/" .env
mkdir -p secrets && cp ~/Downloads/<app>.private-key.pem secrets/github-app.pem
sudo chown 65534:65534 secrets/github-app.pem && sudo chmod 400 secrets/github-app.pem
docker compose run --rm --no-deps view -view /etc/arsch/view.json -token build-1   # NODE_TOKEN for .env
docker compose up -d                       # page on http://127.0.0.1:8080
```

Set `githubApp.clientId` in `view.json` and the node's `name` and classes in `host.json` first.
Then ask for the labels of a class in the workflow:

```yaml
jobs:
  test:
    runs-on: [self-hosted, linux, check]
```

Many repositories to move? `arsch -migrate` lists their `runs-on` and opens the pull requests
([Moving workflows over](docs/configuration.md#moving-workflows-over)).

[docs/deployment.md](docs/deployment.md) walks through it step by step, adds several nodes, a
reverse proxy with login and a checklist before anyone else can reach the page. A node without
overview, with its own `host.json`, is in [docs/configuration.md](docs/configuration.md#a-node-on-its-own).

## Documentation

| Read | for |
|---|---|
| [docs/deployment.md](docs/deployment.md) | setting it up on one node or several, with or without a proxy, safely |
| [docs/how-it-works.md](docs/how-it-works.md) | what a node measures, how the planner decides, how jobs reach a node |
| [docs/configuration.md](docs/configuration.md) | GitHub App or token, every key of `host.json`, shared classes |
| [docs/coordinator.md](docs/coordinator.md) | configuration in one place, and one coordinator that hands out the jobs of all nodes |
| [docs/overview.md](docs/overview.md) | the page: views, `view.json`, login, alerts, demo |
| [docs/overrides.md](docs/overrides.md) | changing priorities for an afternoon |
| [docs/actions-cache.md](docs/actions-cache.md) | keeping `actions/cache` on the node, with a size limit |
| [docs/job-statistics.md](docs/job-statistics.md) | what each class's jobs wait, run and use, and what to reserve for them |
| [docs/disk-guard.md](docs/disk-guard.md) | how a node keeps its disk from filling up |
| [docs/windows.md](docs/windows.md) | Windows nodes: runners as processes, what a job can reach |
| [docs/api.md](docs/api.md) | the REST API, its tokens and the Prometheus metrics |
| [docs/updates.md](docs/updates.md) | updating nodes, the overview and the coordinator without stopping a job |
| [docs/troubleshooting.md](docs/troubleshooting.md) | pitfalls, why a job waits, known limits |
| [SECURITY.md](SECURITY.md), [docs/threat-model.md](docs/threat-model.md) | who holds which secret, what each part guards against, how to report a vulnerability |
| [GLOSSARY.md](GLOSSARY.md), [CHANGELOG.md](CHANGELOG.md), [CONTRIBUTING.md](CONTRIBUTING.md) | the words, what changed, how to contribute |

## REST API and MCP server

Programs get what the page shows, and can set overrides and ask nodes to update, through the
overview's **REST API** under `/api/v1`: one token per client with level `read` or `write`, one
error format, a request rate per client, and an OpenAPI description that tests keep in step with
the server. It is off until `view.json` has an `api` section.

```bash
curl -H "Authorization: Bearer $TOKEN" https://runners.example.org/api/v1/hosts
```

[docs/api.md](docs/api.md) is the guided tour;
[`internal/api/openapi.json`](internal/api/openapi.json) is the reference, also served at
`GET /api/v1/openapi.json`.

[`examples/mcp`](examples/mcp/README.md) is a complete client of that API: an **MCP server** that
gives an AI assistant such as Claude Code the tools `status`, `prio_list`, `prio_set`,
`prio_clear`, `versions` and `update`. It is a program and a Go module of its own, imports nothing from the scheduler and
holds no secret: it passes the caller's API token on. Run it as one more small service next to
the overview (`docker compose --profile mcp up -d` in [`examples/deploy`](examples/deploy)), or
copy it as the starting point of your own client.

**Prometheus** reads the same state at `GET /api/v1/metrics` with a read token: hosts, budgets,
running and waiting jobs per class, the longest wait and why jobs are held.
[`examples/deploy/monitoring`](examples/deploy/monitoring) adds Prometheus, a Grafana dashboard
and alert rules ([docs/api.md, "Metrics"](docs/api.md#metrics)).

## Security in one paragraph

A runner runs the code of its repository on your node, and the scheduler holds the Docker
socket: offer classes only to repositories whose contributors you trust, never run pull requests
from forks of a public repository on them, and keep the page behind a login. Runners are
hardened by default (no `sudo`, fewer capabilities), and a class can keep them out of your LAN
(`"lan": false`), but a container is not a sandbox against hostile code. [SECURITY.md](SECURITY.md) has the details.

## Compared to existing tools

| Tool | Runs on | Node budget | Priority across repositories | Several nodes | Needs inbound access |
|---|---|---|---|---|---|
| [Actions Runner Controller](https://github.com/actions/actions-runner-controller) | Kubernetes | via Kubernetes | no | yes (cluster) | no |
| [actions/scaleset](https://github.com/actions/scaleset) | library (Docker example) | no | no | no | no |
| [GARM](https://github.com/cloudbase/garm) | clouds, LXD/Incus, Kubernetes | not described | no (pools, round robin) | yes | webhooks for pools |
| [runscaler](https://github.com/ysya/runscaler) | Docker, macOS and Linux VMs (Tart) | no (limits per runner, max per scale set) | no | no (one process per host) | no |
| [Zoomies](https://github.com/eyupio/zoomies) | Docker/Podman agents, Linux and Windows | yes (elastic CPU and memory) | yes (pool priorities with fairness) | yes | webhooks to the controller (polling fallback) |
| **Actions Runner Scheduler** | Docker on each node | yes | **yes** | yes (self-registration) | **no** |

What each one does for a single job, where several now overlap:

| | Docker per job | Warm runners | Actions cache on the node | Faster nodes first | Disk guard |
|---|---|---|---|---|---|
| runscaler | yes | yes (`min-runners`) | yes | single host | yes |
| Zoomies | yes | yes (pool minimum) | not described | yes (host score) | partly (a host below its disk reserve takes no new runner; no cleanup) |
| **Actions Runner Scheduler** | yes (rootless, no socket) | yes (give way to waiting jobs) | yes (size limit) | yes (measured speed × preference) | yes (cleans up in steps when Docker's disk runs low) |

From the projects' own documentation, December 2026; "not described" does not mean missing. What
this project adds as a combination:

- **Priority across repositories and job kinds,** with aging, reservation, exclusive classes,
  time windows and room for load beside the runners.
- **Time-limited priority overrides at run time** from a file in a repository, set by command,
  workflow, person, REST API or AI assistant.
- **No inbound connections and no webhooks at all:** the official scale set API works with
  outbound long polling, so a node behind NAT or a home router needs no public address.
- **Nodes stand on their own:** every node schedules by itself from a JSON file; the overview
  page and the coordinator are optional, and nothing needs a database.
- **GPU-aware classes:** a class that requires a GPU is only offered where one is.
- **Warm runners that give way:** idle runners leave the moment a waiting job of any class
  needs their room.

Prefer **ARC** if you already run Kubernetes, **GARM** for fleets of cloud VMs, **runscaler**
for one Docker host or a Mac that needs macOS VMs, **Zoomies** if you want a complete fleet
product (GitHub App, web UI with configuration, elastic CPU and memory, backups; AGPL-3.0) and
can reach its controller from GitHub, and a fixed runner if you have one repository and one
node. This project stays small and Apache-2.0: one binary per node, a JSON file, and rules you
can read in one Go package.

## Development

```bash
scripts/check.sh                            # lint, then tests, of both modules: what CI and the pre-commit hook run
scripts/check.sh lint                       # gofmt, go mod tidy, go vet (type check), staticcheck
scripts/check.sh test                       # go test -race (planner rules, simulated days, Docker calls, the API, the MCP example)
git config core.hooksPath .githooks         # once per clone: scripts/check.sh and scripts/private-check.sh before every commit and push
go run . -config examples/host.json -check  # measure this node with an example
go run . -view examples/view.json -demo     # overview page with demo data on :8080
```

| Path | What is in it |
|---|---|
| `main.go`, `github.go`, `prio.go`, `prune.go`, `update.go` | the command line and the wiring to GitHub and Docker |
| `internal/plan` | the planner: a pure function from a node's state to the runners to start |
| `internal/manager` | the scheduler of one node: scale sets, runners, status, reports |
| `internal/config`, `internal/capacity`, `internal/runtime` | `host.json`, measuring the node, the Docker CLI |
| `internal/override`, `internal/update` | the override file at GitHub, updates of a node and of the overview (`updater.go`) |
| `internal/view`, `internal/api` | the overview page and its REST API |
| `internal/migrate` | `-migrate`: moving the `runs-on` of workflows to the labels of classes |
| `examples/` | example configurations, and the MCP server as an example client of the API |
| `docs/` | the documentation, from deployment to troubleshooting |

The planner is a pure function of the node's state, so rules are tested and simulated without
GitHub or Docker. Go standard library plus `github.com/actions/scaleset`, no other dependencies;
the MCP example uses the standard library alone. [CONTRIBUTING.md](CONTRIBUTING.md) says what a
change needs.

## Support

Actions Runner Scheduler is developed by a single person in spare time. It relies on
Claude Code, an AI tool by Anthropic. That costs money, but without it, a project like this would
never have been possible for me in this form.

If you'd like to, you can [buy me a coffee on Ko-fi](https://ko-fi.com/coolcowdotorg) towards
those costs. It is entirely voluntary and comes with nothing in return: it is neither a donation
nor a request. The tool remains free either way.

## License

[Apache License 2.0](LICENSE). Copyright 2026 coolcow.

The software is provided "as is", without warranties or conditions of any kind, and the authors
are not liable for any damages arising from its use (sections 7 and 8 of the license). You run
code on your own machines; securing them is up to you.
