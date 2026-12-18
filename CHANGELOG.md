# Changelog

What changed for people who run the scheduler. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions follow
[Semantic Versioning](https://semver.org/) from the first tagged release on.

## 0.17.3 – 2026-12-18

### Fixed

- **Internet only (`lan`: `false`):** a class with it can no longer mount the node's Docker
  socket, or `/`, `/run`, `/var/run`, another `.sock` file or `--volumes-from`: a job could
  have started a container outside the block. Nodes refuse such a class, so check yours before
  updating. The runner also does not start any more while its namespace has an IPv6 link-local
  address; IPv6 is now off for interfaces made later too.

## 0.17.2 – 2026-12-18

### Added

- **A node's status page leads to the overview:** a node that reports to an overview shows a
  button there that opens this node in it: *Edit in the overview* at the node's settings when the
  coordinator keeps its configuration, else *Open in the overview* in the job flow. The status
  page itself still changes nothing. Nothing to do.

## 0.17.1 – 2026-12-18

### Changed

- **Smaller scheduler and updater images without a shell:** both now hold only their binary, the
  Docker CLI and its Compose plugin on an empty base, instead of all of Docker's CLI image (busybox,
  Buildx). That removes most of the image scan's findings. Nothing to do, unless you open a shell
  in these containers (`docker exec … sh`): that is no longer possible; use `docker logs` and
  the status page instead.

## 0.17.0 – 2026-12-18

### Changed

- **Windows nodes run without a console window:** started from the Startup file, Explorer or an
  update, the node shows an icon in the notification area instead (status in its tooltip, *Open
  status page*, *Open log file*, *Quit node…* with a question first), writes its log to
  `C:\arsch\arsch.log` (at most 10 MB) and serves a status page at `http://127.0.0.1:8095/`.
  Nothing to do: installed nodes switch at their next start. To stop a node, quit it from its icon
  instead of closing its window ([windows.md](docs/windows.md#status-page-and-icon)).

### Added

- **Status page of a node** at `/` of its `statusAddr`: classes, running and waiting jobs, why they
  wait, the budget in use, and on a Windows node the end of its log.

## 0.16.4 – 2026-12-18

### Fixed

- **Devcontainers and non-root job containers on classes with `runner.docker`:** the user of a
  devcontainer (or a `container:` job that runs as the runner's uid) could not write the
  checkout in a rootless daemon. The daemon now maps the runner's uid and gid to themselves in its
  containers and keeps its own user; root in a job's container can still write the checkout.

## 0.16.3 – 2026-12-18

### Fixed

- **Jobs in containers on classes with `runner.docker`:** a job with `container:` or `services:`
  failed, as the job's Docker daemon could not mount the runner's work directory. The runner and
  its daemon now share `_work` and `externals` (two volumes per runner that go with it), and a
  rootless daemon runs as the runner's user, so the job's container can write the checkout.
  Nothing to set; the runner's command must be an absolute path (`/home/runner/run.sh`).

## 0.16.2 – 2026-12-18

### Fixed

- **Internet only lost the internet now and then:** the block refused the node's address on the
  runner's own Docker network, which is also the gateway to the internet; the kernel checks its
  own lookups of the gateway against the routes, and connections failed at random. The gateway now
  keeps its route, and rules refuse it as the destination of a job's traffic (TCP, UDP, ICMP and
  the like). Update the nodes before you set `"lan": false` again.

## 0.16.1 – 2026-12-18

### Fixed

- **Coordinated classes see their queued jobs while every node is full:** the coordinator now
  takes the jobs GitHub holds for a class even when no node has room, and hands the most urgent
  one out the moment one has. A big job (four cores, say) beside smaller jobs of the same
  priority now waits on a node and keeps the room that frees up, instead of starving at GitHub
  while the small jobs take every core. Update the coordinator and the nodes; nothing to set.

## 0.16.0 – 2026-12-18

### Added

- **Internet only, per class:** `"runner": {"hardening": {"lan": false}}` keeps a class's
  runners, and the containers of their own Docker daemon, out of the LAN: they reach the
  internet, DNS, the node's caches and the addresses in `lanAllow`, but no private address,
  not the node itself and not other containers (docs/configuration.md "Internet only"). Nothing
  to set up on the node. Update every node before you give a class the option: older nodes
  refuse a configuration with it.

## 0.15.1 – 2026-12-14

### Fixed

- **No false alarms after a configuration change:** when a class leaves a node's configuration,
  the node still offers it for the moment until it starts anew. The coordinator no longer
  refuses it during that moment (two minutes at most), a coordinated class starts no warm runner
  before the coordinator took it, and a node signs off only after the starts under way are done.
  Before, the page showed "Refused" and a "Backoff" of another class for a change that was on
  its way.

## 0.15.0 – 2026-12-14

### Added

- **Windows nodes update from the overview:** the Update button, `POST
  /api/v1/hosts/{name}/update`, "Update all" and `auto` now work for Windows nodes too. The node
  downloads `arsch.exe` of the overview's release, checks its SHA-256 and version, and a helper
  puts it in place, starts it and goes back to the old program if the new one does not start.
  Running jobs keep running. Set `"update": {}` in the node's configuration and update it once
  more by hand with `install`; the overview must run a release (docs/updates.md "Windows nodes").

## 0.14.0 – 2026-12-14

### Added

- **Overrides at the coordinator:** without `api.overrides` in `view.json`, the coordinator keeps
  the priority overrides itself (`overrides.json` in its directory, with the last 20 versions).
  Page, REST API and MCP server set them as before, with no repository and no GitHub token, and
  every node that reports to the overview and has no `overrides` in its `host.json` reads them
  once a minute at `/api/host/overrides`. `GET /api/v1` names the place in `overrides.store`.
  A proxy with a login must let that path pass like the other `/api/host/…` paths.

### Changed

- **Coordinated nodes hear of changes at once** of their configuration and of the overrides the
  coordinator keeps, on the poll for jobs they keep open anyway, instead of reading both every
  minute. After a disruption the first poll catches up; on their own they read both only every
  ten minutes, in case a notice got lost. Unchanged answers are a short 304. Nothing to set up.
- **Override file at GitHub** stays as it was, for nodes without a coordinator and for writers
  outside your network: with `api.overrides` the coordinator keeps none, and a node with
  `overrides` in its `host.json` reads only that file. To move to the coordinator, set the
  overrides in force again there, then remove `api.overrides` and the nodes' `overrides`.

## 0.13.1 – 2026-12-14

### Fixed

- **Time windows without `timeZone`** now follow the node's local time, as documented; they ran
  in UTC before. A node in a container has UTC as its local time unless you set `TZ`, so set
  `schedule.timeZone` if its windows should follow your clock.
- **Windows:** the node's window is titled "Actions Runner Scheduler". Run `install` again to
  get the new title.

## 0.13.0 – 2026-12-14

### Added

- **Windows nodes:** `arsch.exe` on Windows starts the runners of classes with
  `"runner": {"kind": "process"}` as processes: the official runner, downloaded and checked
  once, copied into a fresh directory per job, capped in memory and CPU by a job object, and
  deleted when it ends. Such a class is host access and never runs a public repository's jobs.
  Existing classes are untouched; a Linux node skips process classes (docs/windows.md).
- **Installing a Windows node:** `arsch.exe install -config host.json` puts the node into
  `C:\arsch`, keeps the report token as a user variable, starts it minimized at every logon and
  lists it under the installed apps; `arsch.exe uninstall` removes all of it, but not while a
  runner has a job. Each release carries `arsch-windows-amd64.exe` and `arsch-windows-arm64.exe`,
  not signed yet.

## 0.12.0 – 2026-12-14

### Added

- **Image cache for Docker in a job:** `"imageCache": {"maxGB": 30}` in a node's `host.json`
  makes the scheduler a Docker Hub mirror for the Docker daemons of classes with
  `runner.docker`, so the next job gets its images from the node instead of pulling them
  again. Only public images are kept; what it cannot serve, the daemon pulls from Docker Hub as
  before. It never grows past `maxGB`, keeps `minFreeGB` (default 5) free on its disk and drops
  what nobody pulled for `maxAgeDays` (default 14). The node's page, the REST API (`imageCache`
  in a host's state) and the metrics (`runner_scheduler_image_cache_*`) show it.
- **More push notifications:** `alert` in `view.json` now also tells you when jobs of a class
  wait longer than `waitMinutes` (30), a class does not reach GitHub for `offlineMinutes` (10),
  `startFailures` (3) runner starts fail in a row, or a job runs out of memory, each once when it
  starts and once when it is over, at most 10 messages a minute. Anyone with `alert` set gets
  these new messages after the update; `"mute": ["wait", "offline", "start", "oom"]` keeps the
  old behaviour. Out-of-memory kills need the node updated too: it logs them as the new event
  `oom` and reports `oomKills` in a runner's usage (docs/overview.md, "Alerts").
- **Disk guard:** every node now watches the disk of Docker's data once a minute. Below
  `minFree` (default 10 %) it cleans up in steps until `targetFree` (default 20 %) is free:
  stopped runner containers, dangling images and old build cache first, then all build cache,
  then images no container uses (oldest first), and the node's Actions cache last. Running jobs,
  volumes, the images of the node's classes and `keepImages` stay (docs/disk-guard.md). It is
  **on without any setting**: if you keep images on a node that no container uses and that must
  survive a full disk, name them in `diskGuard.keepImages` (a repository, or a pattern such as
  `"*:local"`), or switch the guard off with
  `"diskGuard": {"off": true}`. A node that runs it no longer needs the daily
  `docker-cleanup.sh` from cron. The page warns "Disk low" and shows the node's disk and its
  last cleanup; the API has `disk` in the node's state, `/metrics` `runner_scheduler_disk_*`,
  and the example alerts `RunnerSchedulerDiskLow`.
- **Moving workflows over:** `arsch -migrate owner/repo,…` lists the `runs-on` of a repository's
  workflows; with `-map from=to` it shows which jobs move to a class's labels, and with
  `-open-pr` it opens one pull request per repository. Public repositories are skipped
  ([Moving workflows over](docs/configuration.md#moving-workflows-over)).
- **Job statistics with suggested reservations:** every node keeps its jobs of the last 30 days
  (at most 2000, in `/var/lib/arsch/jobs.jsonl`, below a megabyte) with how long each waited and
  ran and the CPU and memory its runner used, and whether it ran out of memory. The job flow
  shows them per class and node, with a suggested `weight` and `memoryMB` once 10 jobs were
  measured; Settings › Shared classes marks classes whose measured values differ. Nothing
  changes by itself. The REST API has them as `jobStats` on each class
  ([docs/job-statistics.md](docs/job-statistics.md)).

## 0.11.1 – 2026-12-14

### Fixed

- On a node with the Actions cache, a published status port answered 403 "not for runners"
  when Docker brought it in over the cache's network. Only the runners on that network are
  refused now.

## 0.11.0 – 2026-12-14

### Added

- **Warm runners:** `warm` on a class (on the page: "Warm runners" in the class's form) keeps
  that many idle runners started on each node that offers it, so a job starts within seconds
  instead of waiting for `docker run` and the runner's registration. They take only room no
  waiting job needs: a job of any class that does not fit makes idle runners give way, and so do
  an exclusive class, a closed time window, a pause and load beside the runners. With the
  coordinator, a node with a warm runner for a class gets its next job first. The default 0
  changes nothing. Update all nodes before you set it: older nodes refuse a configuration with
  `warm`.
- **Docker in a job without the node's socket:** `"docker": {}` in a class's `runner` gives every
  runner a Docker daemon of its own, rootless and without `--privileged`, that goes with the job,
  together with everything pulled and built there. Jobs find it through `DOCKER_HOST`. Such a
  class needs no host access; `"mode": "privileged"` (for kind, k3d) does. `weight` and `memoryMB` cover
  runner and daemon together ([Docker in a job](docs/configuration.md#docker-in-a-job)). Classes
  that mount `/var/run/docker.sock` can switch to it.
- **Actions cache on the node:** `actionsCache` in a node's `host.json` (`maxGB` required) and
  `"actionsCache": true` on a class keep `actions/cache` and the setup actions' caches on the
  node's disk instead of at GitHub. The cache keeps every repository and branch apart by the
  job's signed token, never grows past `maxGB`, leaves `minFreeGB` (default 5) free on its
  disk and drops archives nobody restored for `maxAgeDays` (default 14). The scheduler puts
  such runners on the Docker network `arsch-cache` and starts them through a one-line patch of
  the runner (docs/actions-cache.md). Nothing to do for nodes without it. The page shows the
  cache on the node cards and the node's page, the API `actionsCache`, `/metrics`
  `runner_scheduler_actions_cache_*`. Update all nodes before a class from the coordinator
  gets `actionsCache`: older nodes refuse a configuration with it.

### Changed

- Removing a runner also removes the anonymous volumes of its container (`docker rm -v`); named
  volumes, such as caches, stay.

## 0.10.0 – 2026-12-13

### Added

- **Faster nodes first:** every node measures the speed of one core when it is quiet and keeps
  it in `/var/lib/arsch/speed.json`. Among the nodes that would start a job at once, the
  coordinator now prefers the one with the highest speed × free starts instead of only the most
  room, and says so in its journal. `preference` in a node's configuration (a factor for the
  node or per class, 0 for a reserve) adjusts it. Nothing to do: without measurements and
  preferences the choice stays as before. The page shows the speed beside each node, the API
  `speed`, `capacity.cpuModel` and `capacity.cpuMHz`, `/metrics` `runner_scheduler_host_speed`.

## 0.9.3 – 2026-12-13

### Fixed

- **Updates of a public source repository work with a GitHub App on selected repositories:** the
  updater and the nodes read the releases without a token when the coordinator's App is not
  installed on the source repository, also where GitHub answers 422 instead of 404.

## 0.9.2 – 2026-12-13

### Changed

- **New look of the name and logo:** the page shows "Actions Runner Scheduler" with A·R·SCH
  highlighted ("ARSCH" on phones) and a new logo: job lanes around a time line.

## 0.9.1 – 2026-12-13

### Changed

- **New name: arsch** (Actions Runner SCHeduler). The repository is `coolcow/arsch`, the
  website https://arsch.dev, the images `ghcr.io/coolcow/arsch`, `arsch-view`, `arsch-mcp` and
  `arsch-updater`, the binary `arsch`, the Go module `github.com/coolcow/arsch`. Coming from
  0.9.0: switch the image names in your compose files, and move `/etc/actions-runner-scheduler`
  and `/var/lib/actions-runner-scheduler` to `/etc/arsch` and `/var/lib/arsch` (or mount them
  there). Running runners and update helpers of 0.9.0 are still adopted by their labels.
- **The page is live:** the overview pushes every change over Server-Sent Events
  (`GET /api/events`) instead of the page asking every 10 seconds, and nodes report at once when
  a job starts or ends. A reverse proxy must not buffer `/api/events` (Traefik and Caddy don't;
  nginx follows the `X-Accel-Buffering: no` header). Without the stream the page asks every
  10 seconds as before.

## 0.9.0 – 2026-12-13

The first public version. What it does:

### Added

- **A service per node** that starts ephemeral runners in priority order and only within the
  node's CPU and memory budget; on its own it takes its jobs from runner scale sets itself, with
  the coordinator it runs what the coordinator hands it (reserve, offer, external load), with
  reservation, aging, exclusive classes, burst, time windows and GPU classes. Running jobs are
  never stopped.
- **Runner hardening by default** (`standard`, `strict`, `off`, per class), a process limit per
  container, and host-access classes (volumes, devices, extra flags) only where the node allows
  them.
- **No runners for public repositories** unless a class says `"allowPublicRepository": true`:
  anyone could run code on the node through a pull request.
- **Priority overrides** for a limited time, on every node at once, from a file in a
  repository, the page or the API.
- **The overview:** a page of all nodes with a dashboard, a job flow (for any choice of nodes,
  so also per node) and the settings, plus a REST API (`/api/v1`, OpenAPI) with tokens of level read, write and admin, and
  Prometheus metrics.
- **The coordinator** beside it: it keeps every node's configuration (with its last versions)
  and the GitHub App's key, gives nodes short-lived GitHub tokens, and optionally hands jobs of
  coordinated nodes to the node with room, the most urgent first.
- **Sign in as a GitHub App** (recommended), or with a personal access token.
- **Updates from the page:** nodes and the overview stack (overview, coordinator, MCP server,
  updater) move to a new version by button or on their own, with rollback.
- **An MCP server** (`examples/mcp`) as a client of the REST API, and deployment examples for
  one node, several nodes, reverse proxies with a login, and monitoring.
- Images for `linux/amd64` and `linux/arm64`, with a signed build provenance.

### Security

- Built with Go 1.27.5.
- The overview's page forbids inline script and other origins; all answers carry `nosniff`,
  `no-referrer` and frame denial; containers drop all capabilities.
- [SECURITY.md](SECURITY.md) and [docs/threat-model.md](docs/threat-model.md) describe who holds
  which secret, what a leaked token can do and how far the update chain can be trusted.
