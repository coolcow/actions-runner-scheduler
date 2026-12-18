# Setting it up safely

How to run the scheduler on one node or on several, with or without a reverse proxy, and
what to check before anyone else can reach it. The files are in
[`examples/deploy`](../examples/deploy/README.md); [threat-model.md](threat-model.md) explains
the reasons (the scenarios T1 to T20 are referred to below).

## The parts

| Part | What it does | Runs where | Holds |
|---|---|---|---|
| **Overview** (`-view`) | The page and the REST API; receives the nodes' reports and forwards their sign-in, configuration and jobs to the coordinator. | Once. | The overview's secret. |
| **Coordinator** (`-coordinator`) | Keeps every node's configuration and the GitHub App's key; hands nodes short-lived GitHub tokens; for coordinated nodes, holds one scale set per class and gives each job to a node with room. | Once, usually beside the overview. | The overview's secret, the App key, the configuration. |
| **Scheduler** (one per node) | Starts and stops the runner containers of its node within its budget. | On every node that runs jobs. | The Docker socket (root on the node) and its own node token. |
| **Runner** | One container per job, removed when the job ends. | Started by the scheduler. | What GitHub hands the job. |

The overview and the coordinator are the same image (`…-view`), started with a different
flag. The page and the REST API are one process: they cannot run apart.

## Pick a layout

| | One node | Several nodes |
|---|---|---|
| Files | [`single-host`](../examples/deploy/single-host) | [`multi-host`](../examples/deploy/multi-host): `coordinator`, `overview`, `node` |
| How the node reaches the overview | Over the compose network, no proxy | Over HTTPS through the overview's proxy |
| What must pass the login | `/api/v1` for API clients, if any | `/api/report`, `/api/host/…`, `/api/v1` |
| Coordinator | Beside the overview, no port | Beside the overview (simplest), or on a node of its own that only the overview reaches |

Each layout comes in three kinds of access:

- **Port only** (the compose file alone): the page on `127.0.0.1:8080`. Reach it with an SSH
  tunnel (`ssh -L 8080:127.0.0.1:8080 node`) or a VPN. No login, so nothing else may reach it.
- **nginx-proxy** (`-f with-nginx-proxy.yml`): HTTPS from Let's Encrypt through
  [nginx-proxy](https://github.com/nginx-proxy/nginx-proxy) with acme-companion, and a password.
- **Traefik** (`-f with-traefik.yml`): HTTPS and a password through
  [Traefik](https://traefik.io/traefik/) labels; swap the password for your single sign-on
  (Authelia, Authentik, oauth2-proxy) as a forward-auth middleware.

If you run no proxy yet, [`proxies/`](../examples/deploy/proxies) has a minimal one of each.
The repository's own `compose.view.yml` has a third choice, Caddy with a password
(`--profile login`).

## Before you start

1. **A GitHub App**, created once ([README.md](configuration.md#github-app)), installed on the
   repositories of your classes and of the override file, **and no others** (T11, T14). Download
   its private key.
2. **Docker** with Compose v2.24 or newer on every node.
3. **Disk limits** on every node that runs jobs ([Disk space](#disk-space)), before the first
   job.
4. **A network plan:** which nodes may talk to which. Nodes that run jobs belong in a
   segment of their own, or get a firewall rule that keeps runners out of your LAN (T1).

## One node

```bash
cd examples/deploy/single-host
cp view.example.json view.json && cp host.example.json host.json && cp env.example .env && chmod 600 .env
# The overview's secret, once:
sed -i "s/^OVERVIEW_SECRET=.*/OVERVIEW_SECRET=$(openssl rand -hex 32)/" .env
# The App's key, readable by the coordinator's user (65534) alone:
mkdir -p secrets && cp ~/Downloads/<app>.private-key.pem secrets/github-app.pem
sudo chown 65534:65534 secrets/github-app.pem && sudo chmod 400 secrets/github-app.pem
# The node's token, for NODE_TOKEN in .env:
docker compose run --rm --no-deps view -view /etc/arsch/view.json -token build-1
docker compose up -d
```

Set `githubApp.clientId` in `view.json` to your app's Client ID and `name` in `host.json` to the
node's name (the one you gave `-token`). The node hands its classes to the
coordinator on its first contact, or you add them on the page's **Settings** (`"pageConfig": true`,
behind a login only).

With a proxy, add its file: `docker compose -f compose.yml -f with-traefik.yml up -d`. The
scheduler keeps reporting over the compose network, so only `/api/v1` passes the login (and you
can drop that too, if no program outside uses the API).

## Several nodes

Three roles, one compose file each. Start them in this order:

1. **The overview's node** ([`multi-host/overview`](../examples/deploy/multi-host/overview)).
   Same steps as above, without the scheduler, and with a proxy file: nodes and browsers
   reach it over HTTPS.
2. **The coordinator** ([`multi-host/coordinator`](../examples/deploy/multi-host/coordinator)).
   The simplest and safest place is the overview's node: then start the overview with the
   repository's `compose.view.yml --profile coordinator` or add the `coordinator` service of
   `single-host/compose.yml`, and publish no port for it (T9). On a node of its own, it needs
   the same `view.json` and `OVERVIEW_SECRET`, HTTPS or a VPN, and an allowlist with the
   overview's address only; `coordinator.url` in the overview's `view.json` points to it.
3. **Every node that runs jobs** ([`multi-host/node`](../examples/deploy/multi-host/node)).
   It needs only `host.json` with its name and the overview's address, and its own token in
   `.env`: no GitHub key, no GitHub token, no open port. Get the token from **Settings → Add a
   node** or with `-token <name>` on the overview's node.

Then, per node, on the page's Settings or through the API:

- its budget, reserve and classes;
- `"coordinated": true` to let the coordinator hand it jobs.

A node's token reaches only what its configuration in the coordinator names: GitHub tokens for
those repositories, jobs of those classes. A node that keeps its classes in its own `host.json`
gets neither, unless `view.json` says `"coordinator": {"ownConfigNodes": true}`; use that only
for a while, to move nodes over one at a time (T11).

**Host access stays local.** A class with the Docker socket, a host directory, a device or
`extraArgs` runs on a node only if that node's own `host.json` says `"hostAccess": true`.
Leave it `false` unless the class needs it and the repositories behind it are trusted like the
node (T3).

## Using it safely

- **Trusted code only.** Self-hosted runners for repositories whose contributors you trust; pull
  requests from forks of public repositories never, or only after approval (T1, T2).
- **One label per class**, asked for exactly in `runs-on`.
- **No Docker socket in classes** unless there is no other way; then on a node of its own
  (T3).
- **Hardening stays on:** the preset `standard` is the default; `strict` for code you trust
  less. If a job needs `sudo` or `ping`, switch on just that (`"hardening": {"sudo": true}`),
  or better, put what the job installs into the runner image (T1).
- **Runners out of the LAN:** `"hardening": {"lan": false}` per class
  ([Internet only](configuration.md#internet-only)), or for a whole node
  `ALLOW="<your DNS>" runner-firewall.sh apply`
  ([maintenance](../examples/deploy/maintenance/runner-firewall.sh)), after a reboot too (T1).
- **Caches per repository and trust level,** each with a size limit (T4, T19).
- **Pin images:** the scheduler's in your compose files (`TAG` to a release), the runners' in the
  classes (`image@sha256:…`) (T6, T16).
- **Tokens per client and per node,** level `read` unless a client must change something;
  revoke a token the day it is no longer needed (`revoked` in `view.json` for nodes,
  `api.revoked` for API clients) (T7, T11).
- **Updates by button,** node by node; `"auto": true` only if `main` of the source
  repository is protected (T16, T17).
- **Secrets stay on their node:** `.env` with mode 600, the App key with mode 400 owned by
  the service's user, nothing of it in Git or in a backup others read (T11, T13, T14).

## Disk space

What fills a node that runs jobs, and what keeps it in check:

| What grows | Limit |
|---|---|
| Container logs (scheduler, overview, runners) | `logging` in the compose files; for runners `log-opts` in `/etc/docker/daemon.json` ([example](../examples/deploy/maintenance/daemon.json)) |
| Images that jobs pull or build, build cache, stopped runners | the node's [disk guard](disk-guard.md), on by default: below 10 % free it cleans up until 20 % are free; `builder.gc` in `daemon.json` as well |
| The node's Actions cache | its `maxGB`, and it gives way when the disk runs low ([Actions cache](actions-cache.md)) |
| Cache volumes of classes | one per repository; empty them on a schedule, or keep the cache in the node's Actions cache instead |
| The scheduler's and coordinator's own volumes | a few kilobytes |

Put `/var/lib/docker` on a partition of its own where you can: a full Docker then cannot stop
the rest of the node. The disk guard does not touch volumes or files outside Docker; watch free
space in your monitoring (`runner_scheduler_disk_free_bytes`). A node with the guard switched
off needs the daily [`docker-cleanup.sh`](../examples/deploy/maintenance/docker-cleanup.sh) from
cron instead.

## Checklist before anyone else can reach it

Network
- [ ] The overview is reachable from outside only through HTTPS with a login.
- [ ] Only exact paths pass the login: `/api/report` and `/api/host/…` (several nodes),
      `/api/v1` and `/api/v1/…` (only if API clients need it), `/healthz`. Never `/api` as a
      prefix.
- [ ] The coordinator publishes no port, or only to the overview's address (allowlist or
      firewall) and over HTTPS or a VPN.
- [ ] Every node's `report.url` is `https://…`, unless the overview runs on the same node.
- [ ] Runner containers cannot reach your LAN's admin interfaces (segment, `"lan": false` per
      class, or `runner-firewall.sh apply` with only DNS and what the jobs need allowed).
- [ ] Without a login: `updates`, `pageOverrides` and `pageConfig` are off.

Secrets
- [ ] `OVERVIEW_SECRET` is random (`openssl rand -hex 32`), in `.env` with mode 600, on the
      overview's and the coordinator's nodes only.
- [ ] The App key is on the coordinator's node only, mode 400, owned by 65534, mounted
      into that container alone.
- [ ] One token per node and per API client; level `admin` only for people who change the
      configuration.
- [ ] No `.env`, `host.json`, `view.json` or key file in Git.

GitHub
- [ ] The App is installed on the repositories of your classes and the override file, no others.
- [ ] Public repositories have no self-hosted classes, or require approval for all outside
      contributors.
- [ ] `main` of the repository the images come from, and of the class catalog, changes only
      through reviewed pull requests.
- [ ] Deployment secrets are in environments with required reviewers.

Nodes
- [ ] `"hostAccess": false` everywhere, except where a trusted class needs it.
- [ ] Every class runs with the hardening preset `standard` or `strict`; each departure (the
      job flow marks it) has a reason.
- [ ] Every node has its configuration in the coordinator, and `coordinator.ownConfigNodes`
      is off (T11).
- [ ] Log limits and the build cache limit are in place, and the disk guard is on (or the daily cleanup runs).
- [ ] The compose files pin a release (`TAG`), and runner images are pinned by digest.
- [ ] `/healthz` of the overview and the coordinator, and free disk space, are monitored.

## When something leaks

| What | Do at once | Then |
|---|---|---|
| A node token | Add the node's name to `revoked` in `view.json`, restart the overview and the coordinator. | Its GitHub tokens end within the hour. Give the node a new name and token. |
| An API token | Add the client's name to `api.revoked` in `view.json`, restart the overview and the coordinator. | Issue a new token under a new name. |
| The overview's secret | Set a new `OVERVIEW_SECRET` on the overview's and the coordinator's nodes, restart both. | Every token stopped working: issue new node and API tokens. |
| The App's private key | Generate a new key under the app's **Private keys**, put it in place, delete the old one. | Check the app's installations and the runners registered in your repositories. |
| A node | Revoke its token; take it off the network. | Check which repositories its classes served; rotate their secrets. |
