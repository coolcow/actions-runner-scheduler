# Threat model

What can go wrong when you run this tool, and what to do about it. Each scenario names the
attacker, what they gain, and the countermeasures: first what you configure, then what the
software does on its side. [SECURITY.md](../SECURITY.md) lists which part holds which secret;
[deployment.md](deployment.md) turns this page into a setup and a checklist.

## The parts and where the trust boundaries are

```
 browser, API clients
          │
          ▼
 overview (page, REST API) ───── forwards ─────► coordinator ◄────► GitHub
          ▲                                      (App key,           ▲
          │ reports, sign-in, configuration,      scale sets)        │ jobs, runner
          │ jobs (each node's own token)                             │ registration
          │                                                          │
 node: scheduler (Docker socket = root) ─────────────────────────────┘
          │
          ▼
 runner containers (job code)
```

Four boundaries matter more than all others:

1. **Job code ↔ node.** A runner runs whatever the workflow says. A container with limits
   keeps jobs apart; it is not a wall against hostile code.
2. **Configuration ↔ root.** Whoever decides which image a class runs, and with which volumes,
   devices and flags, decides about every node that runs that class.
3. **Network ↔ the page and the coordinator.** The page has no login of its own and relies
   on what is in front. The coordinator takes the page's settings only from the overview.
4. **Secrets at rest.** The overview's secret, the GitHub App's private key and the node
   tokens are the keys to the rest.

## Job code

### T1 Hostile code in a job

*Who:* anyone who can get code into a workflow run: a contributor, a compromised dependency, a
malicious action, a pull request from a fork.
*Gain:* everything the runner container can reach: the job's secrets and `GITHUB_TOKEN`, the
network the node is in (other nodes, routers, admin pages, cloud metadata), CPU for
mining, and every volume the class mounts.

Configuration:
- Offer classes only for repositories whose contributors you trust. Code from outside runs on
  GitHub-hosted runners.
- Give each class a label of its own and use exactly that label in `runs-on`; a job that asks
  only for `self-hosted` fits every class.
- Keep nodes with runners in a network segment of their own, or block the runners' way into
  your LAN with the host firewall (Docker's `DOCKER-USER` chain), for example everything in
  RFC 1918 except the gateway and DNS.
- Keep `weight`, `memoryMB` and `max` honest: they are the limits a job cannot exceed.
- Keep the hardening preset `standard` (the default), or `strict` for code you trust less;
  depart from it only per switch (`sudo`, `keepCapabilities`), and only where a job needs it.
  The job flow with that node chosen marks every departure.
- Keep classes that run code from dependency updates or anything else you trust less out of
  the LAN: `"hardening": {"lan": false}` ([Internet only](configuration.md#internet-only)).
  [`runner-firewall.sh`](../examples/deploy/maintenance/runner-firewall.sh) does the same for a
  whole node, with the addresses you allow (DNS, a registry).

The software:
- Every runner is a new container that is removed when its job ends (`docker run --rm`), so
  nothing a job leaves in the container reaches the next job. The same holds for a class's own
  Docker daemon (`runner.docker`) and everything pulled and built there; it listens only inside
  the runner's network.
- CPU quota, memory limit without extra swap, and a limit of 8192 processes per runner.
- Hardening by default (`runner.hardening`, preset `standard`): no gain of privileges through
  setuid programs such as `sudo`, and no raw sockets, device files or audit log. `strict` drops
  every capability.
- The one-time runner configuration reaches the runner through its environment only, never
  through an argument list that `ps` would show.

### T2 Pull requests from forks of a public repository

*Who:* anyone on the internet.
*Gain:* T1 on your node, without being a contributor. A pull request can change the
workflow file it runs with, so a condition inside the workflow protects nothing.

Configuration:
- **Do not use the scheduler for public repositories.** If you must, at your own risk, follow
  every step in [SECURITY.md](../SECURITY.md#self-hosted-runners-and-public-repositories);
  the first: Settings → Actions → General → "Fork pull request workflows from outside
  collaborators" → **Require approval for all outside collaborators**, and read every change to
  `.github/` before you approve.
- Never use `pull_request_target` with a checkout of the pull request's code on a self-hosted
  runner.

The software: a class of a public repository gets no scale set and no runner unless it says
`"allowPublicRepository": true`; the scheduler asks GitHub without a token, once an hour.

### T3 Escape through a class with access to the node

*Who:* job code (T1) in a class that mounts the Docker socket, a host directory or a device, or
runs with `--privileged` or other flags in `extraArgs`.
*Gain:* root on the node, and with it every other job, every secret on it, and the
scheduler's token.

Configuration:
- Leave `"hostAccess": false` in every node's own `host.json` unless a class there truly
  needs it. The coordinator cannot turn it on; only the node can.
- If a class needs to build or run images, give it a Docker daemon of its own
  (`runner.docker`, rootless by default; [Docker in a job](configuration.md#docker-in-a-job)) or a
  builder that needs no socket (rootless BuildKit, Kaniko, Buildah), never
  `/var/run/docker.sock`. `"mode": "privileged"` is host access like the socket: the job's own
  privileged containers can reach the node's devices.
- Put classes that need host access on a node (or VM) of their own, for repositories you
  trust like the node itself.

The software: a class with `volumes`, `devices` or `extraArgs`, with a Docker daemon of its
own that is privileged or not Docker's official image, or a process class (`runner.kind`
`process`, [Windows nodes](windows.md)), that comes from the coordinator is skipped on a node
without `"hostAccess": true`, and the page says so.

A process class has no container at all: its job runs with the rights of the user that runs
`arsch.exe` and reaches the machine and its network. The node refuses it for public
repositories, even with `allowPublicRepository`. Run such a node as a user without
administrator rights, on a machine that holds nothing a job of the class must not see.

A rootless daemon (`runner.docker` with Docker's official image) is not host access. Its
container runs without `--privileged` but with seccomp, AppArmor and the masked `/proc` paths
off, and with `/dev/net/tun`, which rootlesskit needs for its namespaces. It runs as an
unprivileged user, and the job reaches it only through its API: the job's containers get Docker's
guards again and run in a user namespace that maps their root to that user. To become root on
the node, job code needs a hole in the kernel, as from any unprivileged user; keep the node's
kernel current. The image is fixed to Docker's own because any other image would run with those
guards off.

### T4 Poisoned caches and shared volumes

*Who:* job code (T1) in a class that mounts a named volume that outlives the job, such as a
package or build cache.
*Gain:* code that runs in later jobs, also of other repositories or branches that mount the
same volume, for example a release build that picks up a tampered dependency.

Configuration:
- One cache volume per repository and trust level; never share a cache between a class for
  pull requests and a class that builds releases or holds deployment secrets.
- Prefer `actions/cache`, which is scoped by branch, to a volume on the node: at GitHub, or
  in the node's own [Actions cache](actions-cache.md).
- Give every cache volume a size limit or a cleanup job ([Disk space](deployment.md#disk-space)).

The node's Actions cache (`actionsCache`) keeps GitHub's rules instead of sharing a volume:
- The repository and the branches come only from the job's runtime token, whose signature the
  scheduler checks against GitHub's published keys. A job reads only its own repository's
  archives, writes only into its own branch or pull request, and reads the branches GitHub
  lets it read (the default branch). A pull request cannot write into the cache of `main`, so
  a release build on `main` restores only what `main` saved.
- A job that may write to a branch can still put a tampered archive into that branch's cache,
  exactly as at GitHub. Keep the cache off for classes of repositories whose contributors you
  do not trust.
- The cache listens only on the scheduler's address on the Docker network `arsch-cache`, which
  only the scheduler and the runners of classes with `actionsCache` join; nothing is published
  on the node. The scheduler's status port refuses requests from containers on that network
  (all but its gateway, the way Docker brings a published port in), so those runners reach the cache and nothing else of the scheduler. Upload and
  download addresses carry the node's signature; a download address expires after an hour.
- The runner patch that keeps `ACTIONS_RESULTS_URL` changes one variable name in the runner
  inside the job's own container; nothing on the node changes.
- What a job's runtime token may do beyond the cache (artifacts, for example) goes on to GitHub
  unchanged; the scheduler neither keeps nor logs the token.

The node's [image cache](configuration.md#image-cache) (`imageCache`) is shared by all jobs with
a Docker daemon of their own, so it must not let one job hand another an image:
- Jobs can only pull through it. What it keeps comes from Docker Hub alone, fetched by the
  scheduler over HTTPS, and is checked against its digest; a tag is resolved at Docker Hub on
  every pull. A job cannot put content into the cache that Docker Hub would not serve for that
  name.
- It signs in to Docker Hub anonymously and never passes on a job's credentials: a private image
  is never kept, so no job reads another's private image through it.
- Daemons reach it by the scheduler's name on its network (`arsch-images`, or `arsch-cache` for
  classes with `actionsCache`), which no job can take, not by an address another container
  could get after a restart of the scheduler. Classes without `actionsCache` do not join
  `arsch-cache`, so the image cache does not bring them to the Actions cache. The jobs' daemons
  share that network; each daemon and the ports its jobs publish listen on `127.0.0.1` of its
  own container, and the scheduler's status port refuses them.
- A job can fill it with public images of its choice, up to `maxGB`; the least recently pulled
  go first.

### T5 Secrets that leak out of a job

*Who:* a careless workflow, or job code (T1).
*Gain:* the secrets of that repository.

Configuration:
- Use environments with required reviewers for deployment secrets, so that a job on a
  self-hosted runner gets them only after approval.
- Every member of the `docker` group on a node can read every runner's environment (`docker
  inspect`), including its one-time runner configuration: the `docker` group is root.

## The configuration

### T6 Someone changes the classes

*Who:* whoever can write to a node's `host.json`, the class catalog, the coordinator's
configuration (the page's Settings, an API token of level `admin`), or the repository the
catalog lives in.
*Gain:* the image, command, volumes and devices of every runner, so code of their choice on every
node that reads it, and with host access (T3) root there.

Configuration:
- Keep the catalog in a repository where `main` changes only through reviewed pull requests,
  never on the branch of the override file.
- Switch on `"pageConfig": true` only while the page is behind a login, and keep API tokens of
  level `admin` few, one per person or program.
- Pin runner images by digest (`image@sha256:…`) in the classes, so that a changed tag at the
  registry does not change what runs.

The software: every version of every node's configuration is kept (the last 20), and the
page and the API can go back to one. Host access stays the node's decision (T3).

### T7 Someone changes the override file

*Who:* whoever can write to the override file (the page with `"pageOverrides": true`, an API
token of level `write`, an AI assistant with such a token, or the repository when the file is at
GitHub). Overrides the coordinator keeps change only through the API and the page.
*Gain:* reorder or pause classes and nodes for at most seven days. No code runs, no running
job is stopped.

Configuration: give API tokens level `read` unless a client must change something; let an AI
assistant's client ask before a tool that changes something runs; a prompt hidden in a job name
or a log is enough to make an assistant pause a node.

## Network

### T8 The page without a login

*Who:* anyone who reaches the overview's port.
*Gain:* the names of your repositories, workflows, branches and jobs; with `"updates": true` the
Update button; with `"pageOverrides": true` the overrides; with `"pageConfig": true` the
configuration of every node the coordinator configures (T6).

Configuration:
- Publish the overview's port on `127.0.0.1` only (the default of the examples), and put a
  reverse proxy with HTTPS and a login in front for everyone else
  ([examples](../examples/deploy/README.md)).
- Without a proxy, switch `updates`, `pageOverrides` and `pageConfig` off.
- At the proxy, let only exact paths past the login: `/api/report` and `/api/host/…` for the
  nodes, `/api/v1` and `/api/v1/…` for API clients, `/healthz`. Never `/api` as a prefix: the
  page's own `/api/…` endpoints carry no token check.
- On a single node the scheduler reaches the overview over the compose network: no node
  path needs to pass the login at all.

The software: the page forbids inline script, other origins and framing, builds its DOM without
HTML strings, and accepts the Update button and changes of settings only with a header that the
page sets and a browser does not send across sites.

### T9 The coordinator reachable by others

*Who:* anyone who reaches the coordinator's port directly, past the overview and its login.
*Gain:* little since the coordinator checks every request: node tokens for the nodes' paths,
API tokens for `/api/v1/config`, and for the page's settings (`/api/config/…`, which carry no
token) a key that only the overview adds, derived from the shared secret. What is left is a
door for attacks on the coordinator itself, and a way around a future mistake.

The software: the page's settings without the overview's key are refused (403), and the
overview drops that header from every request it forwards before it adds its own.

Configuration:
- On one node with the overview: publish no port of the coordinator (the examples
  publish none); only the overview reaches it over the compose network.
- On a node of its own: only the overview's address may reach it. Behind a proxy with an IP
  allowlist, or on a VPN address with a firewall rule; never `0.0.0.0` without one
  ([multi-host coordinator](../examples/deploy/multi-host/coordinator/compose.yml)).
- Never attach runner classes to the network the coordinator is in
  (`--network` in `extraArgs`).

### T10 Plain HTTP between the parts

*Who:* anyone on the network between a node and the overview, or between the overview and a
coordinator on another node.
*Gain:* node tokens, API tokens, GitHub App installation tokens and one-time runner
configurations as they pass, and with them T11.

Configuration: HTTPS for every connection that leaves a node, or a VPN (WireGuard) between
the nodes. `report.url` of a node points to `https://…` unless the overview runs on the
same node.

### T11 A stolen node token

*Who:* whoever reads a node's `.env`, or listens to plain HTTP (T10).
*Gain:* false reports for that node. With the coordinator holding the GitHub App's key:
installation tokens of the app for an hour at a time. With `"coordinated": true`: runners
registered under that node's name, so the jobs of its classes with their secrets.

The software: the coordinator hands a node tokens only for the repositories its configuration
there names (runners for its classes, read for its override file, catalog and update source),
and jobs only of its classes. A node whose configuration the coordinator does not keep gets
neither, so an invented name with a token minted for it (T13) or the token of a node with its
own `host.json` gets nothing.

Configuration:
- Keep every node's configuration in the coordinator (`coordinator` in its `host.json`).
  Leave `coordinator.ownConfigNodes` off; turning it on lets a node with its own `host.json`
  ask for tokens and jobs of every repository the app is installed on.
- Install the GitHub App on the repositories of your classes and the override file, no others.
- One token per node; a lost or retired node goes into `revoked` in `view.json` at once
  (restart the overview and the coordinator). Its app tokens end within the hour.
- `.env` readable by its owner only, never in Git, never in a backup that others read.

### T12 Ports on the nodes

*Who:* anyone on the network of a node.
*Gain:* nothing from the scheduler: it opens no port to the outside. Its status port
(`statusAddr`) is published on `127.0.0.1` only and shows the node's state, no secret. The
[Actions cache](actions-cache.md) answers only on the Docker network `arsch-cache`, not on the
node's own addresses, and wants a job's signed runtime token. The
[image cache](configuration.md#image-cache) answers only on `arsch-images` and `arsch-cache`,
and only pulls.

Configuration: keep it that way; publish the status port elsewhere only behind a firewall.

## Secrets at rest

### T13 The overview's secret

*Gain:* every node token and every API token of every level can be derived from it: reports
for any node, the REST API as admin, and with the coordinator the configuration of every
node.

Configuration: in `.env` of the overview's node (and the coordinator's, if that is
another node), readable by its owner only. If it leaks, set a new one and hand out new
node and API tokens: every old token stops working at once.

### T14 The GitHub App's private key

*Gain:* installation tokens for every repository the app is installed on: register runners
there (and so receive the jobs of those repositories with their secrets), and change those
repositories' settings (Administration).

Configuration:
- Keep it in one place: the coordinator, with `"viaOverview": true` on the nodes.
- On the coordinator's node: `secrets/github-app.pem` owned by the user the service runs
  as (`chown 65534:65534`, `chmod 400`), mounted read-only into that container alone.
- Install the app on the repositories it needs and no others; review its installations now and
  then.
- If it leaks: generate a new key under the app's **Private keys**, delete the old one.

### T15 A compromised overview or coordinator

*Who:* an attacker with code execution in either container, or root on their node.
*Gain:* the overview: T13. The coordinator: T13 and T14, and which node runs which job.

Configuration: run them on a node that runs no runners of untrusted code; keep the images
current; their containers run read-only, as an unprivileged user, without capabilities.
`"hostAccess": false` on the nodes limits what a changed configuration can do there.

## Updates and images

### T16 A tampered scheduler image

*Who:* whoever can push to the branch the images are built from, change the workflow that
publishes them, or write to the registry.
*Gain:* root on every node that updates (the scheduler holds the Docker socket).

Configuration:
- Protect `main` (reviewed pull requests only) and the release tags; let only the workflow
  publish the package.
- `"auto": false` and the Update button, node by node, unless you want every node to
  follow the overview at once.
- Pin the images in your compose files to a release, or a digest; verify a new one before you
  move to it: `gh attestation verify oci://ghcr.io/<owner>/<image>:<tag> --repo <owner>/<repo>`.
- Running a fork: set `update.repo` and `update.image` to it.

The software: a node installs an image only if GitHub confirms its commit is ahead of the
running one in `update.repo`, the image says it was built from exactly that commit, and the new
scheduler stays up; otherwise it goes back.

### T17 The overview's updater

*Who:* whoever takes over the updater's container or its token, or can push to what
`selfUpdate.follow` follows.
*Gain:* the updater holds the Docker socket of the overview's node: root there, and with it the
overview's secret and the App key (T13, T14). With `"nodes": true`, every node that updates
from the overview follows the new version too (T16).

Configuration:
- Add the updater only if you want updates from the page; it is a compose profile of its own.
- Keep `auto` and `nodes` off (the default) and press Update when you have time to look;
  follow `releases`, not `main`, unless the people who can merge to `main` are the people you
  trust with every node.
- Publish no port for it, and revoke its token (`revoked` in `view.json`) when you remove it.
- A registry token for private images needs `read:packages` only.

The software: the updater opens no port; it reports outbound to the overview with a token that
gives no more than a node's, and the GitHub token it gets from the coordinator may only read
the source repository. It installs only the project's published images whose revision label
names the expected commit, updates all services to the same version, and puts all of them back
when one does not stay up. A bug that lets a service start but makes it work wrong is not
rolled back.

### T18 The reverse proxy

*Who:* anyone who reaches ports 80 and 443.
*Gain:* nginx-proxy, acme-companion and Traefik with the Docker provider read the Docker
socket: whoever takes them over is root on that node.

Configuration: keep their images current and pinned; switch off Traefik's dashboard and API;
publish only containers that ask for it (`exposedByDefault=false`); or use Traefik's file
provider, which needs no socket.

## Availability

### T19 A full disk

*Who:* jobs that pull or build large images, caches that only grow, logs without a limit.
*Gain:* a node that stops: Docker cannot start runners, and other services on the same disk
fail too.

Configuration ([Disk space](deployment.md#disk-space)):
- A size limit on every container log (the examples set one; `daemon.json` sets it for runners).
- A limit for the build cache (`builder.gc` in `daemon.json`).
- Docker's data on a partition of its own, so that a full Docker does not fill the system.

The software: the Docker daemon of a class with `runner.docker` keeps its images and build cache
in anonymous volumes that are deleted with it when the job ends; every minute the scheduler
removes daemons whose runner is gone, with their volumes. While a job runs, nothing limits what
it writes, there or in its runner container.

The software: the node's [Actions cache](actions-cache.md) and its
[image cache](configuration.md#image-cache) each need a size (`maxGB`), never grow past it,
keep `minFreeGB` free on their disk and give way when the disk fills for other reasons.

The software: the node's [disk guard](disk-guard.md), on by default, measures the disk of
Docker's data every minute and below `minFree` removes leftovers, build cache, unused images
and the layers of the image cache and the Actions cache's archives, in that order, until `targetFree` is free. It never removes volumes,
running containers or the images of the node's classes, so what fills the disk from there or
from outside Docker stays a matter of the configuration above.

### T20 The coordinator is down

*Gain:* coordinated nodes start no new jobs (jobs wait at GitHub; GitHub cancels a job that
waits for 24 hours); nodes that sign in through it register no new runners after about an
hour. Running jobs finish.

Configuration: watch `/healthz` of the overview and the coordinator with your monitoring;
the overview's alerts (`alert` in `view.json`) tell you when a node falls silent, a class loses GitHub or a job runs out of memory.

## What is not covered

- Windows and macOS runners, and runners outside Docker.
- A hostile node administrator: whoever is root on a node sees everything on it.
- Denial of service against GitHub's API or the overview from the internet: rate limits per
  client exist, but put the overview behind your proxy's own limits if it is public.
