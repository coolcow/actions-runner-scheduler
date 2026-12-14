# The overview page

One page for all nodes: what each has and uses, which jobs run and which wait and why, the
priority overrides in force, the latest decisions, and the load over the last day. The same
binary that schedules runners serves it with `-view view.json`. In that mode it starts no
runners, has no access to Docker and holds no GitHub token (unless its
[REST API](api.md) may change overrides).

![Overview page with demo data](overview.png)

Nodes register themselves. A scheduler with `report` in its `host.json` sends its state every
ten seconds to `POST /api/report`, with a token of its own, and shows up on the page with its
first report. There is no list of nodes to keep, and no connection ever goes from the page to
a node: what the page wants from a node (an update) travels back in the answer to its
report.

To look at the page before you have nodes: `go run . -view examples/view.json -demo` shows
made-up ones on <http://localhost:8080>.

## Set it up

```bash
cp examples/view.json view.json
echo "RUNNER_SCHEDULER_REPORT_TOKEN=$(openssl rand -hex 32)" > .env && chmod 600 .env
docker compose -f compose.view.yml up -d --build      # the page on 127.0.0.1:8080
```

That page has no login yet: either add the one this project brings ([Login](#login), three lines
in `.env` and `--profile login`), or put your own reverse proxy with a login in front of
port 8080 ([Behind a reverse proxy](#behind-a-reverse-proxy)).

The value in `.env` is the overview's **secret**. It never leaves this node: every scheduler
and every API client gets a token of its own that is derived from it.

To add a node, print its token on the overview and put it into the `.env` of that node as
`RUNNER_SCHEDULER_REPORT_TOKEN`, next to `"report": {"url": "https://runners.example.org/api/report"}`
in its `host.json`:

```bash
docker compose -f compose.view.yml exec view /arsch \
  -view /etc/arsch/view.json -token build-1
```

The token is `<name>.<HMAC of the name>`, keyed with the secret. The overview keeps no list of
tokens, the same name gives the same token again, and a node cannot report under another
name. To lock a node out, add its name to `revoked` in `view.json` and restart the overview;
changing the secret replaces all tokens at once, those of the API clients included.

The container is small and locked down on purpose: an image from scratch with one static binary,
an unprivileged user, a read-only file system, no capabilities, 64 MB.

## `view.json`

| Key | Meaning |
|---|---|
| `listen` | address of the page (default `:8080`) |
| `tokenEnv` | environment variable with the overview's secret (default `RUNNER_SCHEDULER_REPORT_TOKEN`) |
| `revoked` | node names whose report tokens are no longer accepted |
| `staleSeconds` | a node that is silent for this long is no longer "active" (default 60) |
| `forgetDays` | a temporary or signed-off node leaves the page after this many silent days (default 7) |
| `maxHosts` | how many nodes the page keeps (default 64); a report of one more is refused |
| `projectUrl` | where the source link in the footer goes (default: the project) |
| `alert` | post a message (ntfy or any webhook) when a node falls silent, jobs wait long, a class does not reach GitHub, runners fail to start or a job runs out of memory, see [Alerts](#alerts) |
| `updates` | `true` puts an **Update** button on nodes that run another scheduler than the page and allows `POST /api/v1/hosts/{name}/update` ([updates.md](updates.md)). Off by default |
| `api` | serve the REST API under `/api/v1`, see [api.md](api.md). Off by default |

A key the overview does not know is an error. Examples: [`examples/view.json`](../examples/view.json)
for the page alone, [`examples/view-api.json`](../examples/view-api.json) with the REST API.

## What the page shows

**Nodes.** Every node has a card with its budget, as two values per bar: what its runners
reserve (their limits, light) and what they use right now (solid). Below it are the node's
runners with links to their jobs. Every runner shows what it uses against its limits, measured
every 15 seconds with `docker stats`: CPU in cores against its quota, memory against its limit.
A runner turns amber at 90 % of its memory limit and says "at limit" while the `max` counter of
its cgroup's `memory.events` rises: the runner is slowed down by reclaim there, a sign that its
class needs more `memoryMB`.

| State | When |
|---|---|
| active | the last report is younger than `staleSeconds` |
| signed off | the scheduler signed off when it stopped |
| off | a temporary node without running jobs is silent (normal, grey) |
| no report | a permanent node, or one with running jobs, is silent (a fault, red) |

A node's `lifetime` in its `host.json` says which of the last two applies: `permanent` for a
server, `temporary` for a workstation or laptop that comes and goes.

**Views.** A side bar leads to the views and to each node; the colours follow the system or are
set to day or night at its foot, and that choice stays in the browser.

- **Dashboard**: all nodes at a glance. Key numbers (running, waiting with the longest wait,
  finished and failed, the wait before a job starts, nodes reporting); the load of each node
  (in use, reserved, offered, with its jobs and alarms; a click opens the node); *Needs
  attention* (silent nodes, classes without GitHub, jobs that wait long, failed jobs, a
  coordinator out of reach); the installation in three lines; and the list of all jobs, waiting
  and running first, each with its node and why: what the coordinator decided, or why the node
  holds it back.
- **Job flow**: what is handed out, why, and what it does to the nodes. Above it a choice of
  nodes (all, one or several; it stays in the browser), and everything below counts only those:
  the key numbers, the load added up, and every job as a line over the range: how long it sat in
  GitHub's queue, waited for room and ran, and where it went and why. Below, what the
  coordinator did with classes and nodes (sessions with GitHub, refused classes, silent nodes).
  The reasons come from the coordinator's journal (`GET /api/v1/journal`); a node that takes
  its jobs from GitHub itself shows them as its own. A node has no page of its own: its link in
  the side bar opens the job flow with only that node chosen, which then adds its state and
  version (with its Update button), its classes with what runs, waits and why, its runners, what
  its scheduler decided, and what the coordinator did with it.
- **Settings**: *Installation* (every part with its version, its state and how it updates, an
  Update button per part and *Update all*: the overview and the coordinator first, the nodes once
  the overview runs the new build), *Nodes*, *Shared classes*, *Overrides* and *Add a node*.
  With the configuration in the coordinator, *Nodes* has a form per node: what stays free, what
  it offers, its lifetime, updates, whether its jobs come from the coordinator, the shared
  classes it offers and each of its own classes (repository, labels, image, CPU, memory,
  priority, maximum, hardening, and more behind a fold). The page checks a class before it
  saves; the coordinator checks the whole configuration again. The JSON and the earlier versions
  are behind a fold. What stays on the node itself, in its `host.json`: its name, the overview's
  address and its token, and whether classes may reach into the node (`coordinator.hostAccess`:
  volumes, devices, extra `docker run` arguments).

Graphs show the load over the last 1, 6 or 24 hours: CPU and memory with what the runners use
(line), what they reserve (area) and what the node offers (dashed). The range and the colours
stay in the browser. The graphs come from the overview's history, which it keeps in memory: they
start anew when the overview restarts.

**Waiting.** Every class with waiting jobs, how long the oldest waits, and the reason: the
budget is full (with what is free and what is needed), room is reserved for a more urgent
class, an exclusive class has jobs, the class runs its maximum, an override pauses it, or its
runners fail to start. A class whose connection to GitHub is down is shown with the reason.

**Decisions.** The job flow with one node chosen lists what its scheduler decided, newest first: runners started,
jobs started and finished, holds, overrides taking effect.

**Versions.** The footer shows the version of the page and of nodes that run another one. A
node row turns amber with "update" only when the node's *scheduler* differs from the
page's, not when only the page or the docs are newer. For that the build must know both
versions; from a Git checkout:

```bash
env $(scripts/versions.sh) docker compose -f compose.view.yml up -d --build
```

`VERSION` is the release tag or the commit, `SCHEDULER_VERSION` the last commit that changed the
scheduler itself. A build without them shows the commit from the Go build information, or `dev`.

## What it keeps

The page keeps everything in memory: the last report of every node, and one averaged sample
per node and minute for a day for the graphs. After a restart the nodes are back with
their next report, within seconds, and the graphs start empty. Nothing needs a backup.

## Alerts

With `alert` in `view.json`, the page posts a message to [ntfy](https://ntfy.sh) or any other
webhook when something needs you, and one more when it is over:

| Kind | Message when | Over when |
|---|---|---|
| `node` | a node turns to "no report" | it reports again |
| `wait` | the oldest waiting job of a class on a node has waited `waitMinutes` (default 30); the message says why it waits | no job of the class waits that long |
| `offline` | a class has not reached GitHub for `offlineMinutes` (default 10), with the reason | it reaches GitHub again |
| `start` | `startFailures` runner starts of a class failed in a row (default 3) | a runner of the class started |
| `oom` | the kernel killed a process in a runner because the runner ran out of memory, with the job | (a single event) |

```json
"alert": {
  "url": "https://ntfy.sh/<your-topic>",
  "tokenEnv": "RUNNER_SCHEDULER_ALERT_TOKEN",
  "waitMinutes": 30,
  "offlineMinutes": 10,
  "startFailures": 3,
  "mute": ["wait"]
}
```

Only `url` is needed. `tokenEnv` names an optional variable with a Bearer token for the URL.
`mute` switches the kinds you do not want off. The body is plain text with `Title`, `Priority`
and `Tags` headers, so ntfy shows it as a push notification with an icon, and any other webhook
gets the text.

**It does not spam you.** A problem gives one message when it starts and one when it is over,
nothing in between. Out-of-memory kills of one class on one node give at most one message per
15 minutes; the next one says how many more there were. All kinds together give at most 10
messages a minute, and what is over goes out as one message that lists the titles.

What it cannot see:

- A node that is already silent when the page starts raises no alert, and a temporary node
  that is merely off never does.
- `wait` counts the jobs a node holds. A job that no node took yet waits at GitHub, and the
  page does not see how long; the node with room kept for it does hold it.
- The node notices an out-of-memory kill at its next measurement of the runner, every 15
  seconds, from the `oom_kill` counter of the runner's cgroup (`memory.events`, cgroup v2). When
  the kernel kills the runner process itself, the container is gone before that: the job fails
  without an alert. Kills inside the job's own containers of `runner.docker` are not counted.
  Every kill also shows in the node's decision log as "Memory".

The same rules for Prometheus, if you run it: `examples/deploy/monitoring/alerts.yml`.

## Login

**The page itself has no login,** and it should not be reachable without one: whoever reaches it
sees the names of your repositories, workflows and jobs, with `"updates": true` can press
Update, with `"pageOverrides": true` can change priorities, and with `"pageConfig": true` can
change what runs on the nodes. Protect the whole page, not only
what changes something.

The compose file brings an optional login that needs nothing else: [Caddy](https://caddyserver.com)
in front of the page, with HTTPS and one user name and password. Programs that bring a token of
their own (the schedulers, API clients) get past it.

```bash
# the password as a bcrypt hash; single quotes keep the $ signs literal in .env
docker run --rm caddy:2 caddy hash-password --plaintext 'a long password'
cat >> .env <<'END'
LOGIN_SITE=runners.example.org
LOGIN_USER=admin
LOGIN_PASSWORD_HASH='$2a$14$...'
END
docker compose -f compose.view.yml --profile login up -d --build
```

`LOGIN_SITE` decides the certificate. A public name whose DNS points at this node, with ports
80 and 443 reachable from the internet, gets one from Let's Encrypt. A name only your network
knows (`runners.home.arpa`, `runners.internal`) or an IP address gets one from Caddy's own CA,
which your browsers then have to trust or warn about. `LOGIN_HTTP_PORT` and `LOGIN_HTTPS_PORT`
move the ports. The schedulers report to `https://<LOGIN_SITE>/api/report`.

[`login/Caddyfile`](../login/Caddyfile) is short and commented. It is also where to switch to a
single sign-on you already run: replace `basic_auth` with the `forward_auth` block of your
OIDC service (Authelia, Authentik, oauth2-proxy and others document one for Caddy), and add a
route for the [MCP server](../examples/mcp/README.md) if it runs next to the overview.

Leave the profile out if a reverse proxy with a login already runs on the node, and give that
proxy the rules below.

## Behind a reverse proxy

For your own reverse proxy (Traefik, nginx, Caddy, with Authelia, oauth2-proxy or a password):
put it in front of port 8080, serve the page over HTTPS, and keep everything behind its login
except a few paths that programs call with their own token:

| Path | Who calls it | At the proxy |
|---|---|---|
| `/`, `/app.js`, `/app.css`, `/fonts/*.woff2`, `/manifest.webmanifest` and its icons (`/icon.svg`, `/icon-*.png`, `/apple-touch-icon.png`), `/api/hosts`, `/api/history`, `/api/journal`, `/api/events`, `POST /api/hosts/{name}/update`, `/api/overrides`, `/api/overrides/{id}`, `/api/config/…` | the page in a browser | Behind the login. These carry no token check of their own, and they are not an API: they change with the page. |
| `POST /api/report` | the schedulers, with their report tokens | Past the login, from the networks your nodes are in. |
| `GET`, `POST /api/host/config` | the schedulers, with their report tokens, when the coordinator keeps their configuration (`coordinator` in `view.json`, [coordinator.md](coordinator.md#configure-in-one-place)) | Like `/api/report`. The overview forwards it to the coordinator; the proxy may send it there directly. |
| `POST /api/host/token` | the schedulers, with their report tokens, when they sign in to GitHub through the coordinator (`githubApp` in `view.json`, [configuration.md](configuration.md#sign-in-through-the-overview)) | Like `/api/report`, and like `/api/host/config` forwarded. |
| `POST /api/host/dispatch`, `/api/host/runner`, `/api/host/release` | coordinated schedulers, with their report tokens: their room and jobs, and the registration of their runners (`"coordinated": true`, [coordinator.md](coordinator.md#one-coordinator-for-all-nodes)). `/api/host/dispatch` is a long poll of up to 20 seconds | Like `/api/host/config`. A proxy timeout below 30 seconds breaks the long poll. |
| `/api/v1`, `/api/v1/…` | API clients, with API tokens | Past the login only when clients outside the proxy's login need it ([api.md](api.md#behind-a-reverse-proxy)). |
| `/healthz` | health checks | As you like; it says `ok` and nothing else. |

Make every exception for the exact path, not for `/api`: the page's own endpoints must stay
behind the login. Send `/api/config/…` to the overview, never straight to the coordinator: the
overview adds the key without which the coordinator refuses the page's settings.

**Live.** The page keeps one stream open, `GET /api/events` (Server-Sent Events): the overview
says there when a node reported, a job started or ended or the coordinator's journal grew, and
the page loads what changed at once; the graphs fetch only their newest points. The top bar
then says "live". The proxy must pass the stream on without buffering it: Traefik and Caddy do
that by themselves, nginx because the answer carries `X-Accel-Buffering: no`. A quiet stream
gets a ping every 20 seconds and ends after 15 minutes; the browser opens it again, through the
login. An overview takes at most 64 streams at once. Without the stream (a proxy that cuts it)
the page asks every 10 seconds as before and says so in the top bar.

**As an app.** The page brings a web app manifest and icons, so Chrome and Edge offer to install
it (the install icon in the address bar, or "Cast, save and share" → "Install page as app") and
open it in a window of its own. This needs HTTPS, as above. The page asks for the manifest with its
cookies, so the manifest and the icons stay behind the login like the page; no exception at the
proxy is needed. There is no service worker: the page shows live data and has nothing to offer
offline.

What the server does on its side: every answer forbids inline script and every other origin
(Content-Security-Policy), framing and content sniffing; the page builds its DOM without HTML
strings, so a job name cannot become markup; the Update request is accepted only from the page
itself; a report is limited to 2 MB and the number of nodes to `maxHosts`; the report token
is compared in constant time.

## Try the demo

```bash
go run . -view examples/view.json -demo
```

shows made-up nodes that move with the clock, and touches nothing real. With
`examples/view-api.json` the demo also serves the REST API over the same nodes and keeps
overrides in memory, so a script or the [MCP server](../examples/mcp/README.md) can be tried
against it ([api.md](api.md#switch-it-on)). In a container: `VIEW_ARGS=-demo docker compose -f
compose.view.yml up -d --build`.
