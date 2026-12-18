# Overview and coordinator

The overview shows all nodes; the coordinator beside it keeps their configuration and, if you want, hands out their jobs.

## The overview

One page for all nodes: budget and use, running and waiting jobs with the reason for every
wait, the overrides in force, the latest decisions, and graphs of the load over the last day.
The same binary runs it with `-view view.json`: no runners, no Docker access, and no GitHub token
unless its API may change an override file at GitHub. Nodes register themselves by reporting to it every ten
seconds; there is no list of nodes to keep.

```bash
cp examples/view.json view.json
echo "RUNNER_SCHEDULER_REPORT_TOKEN=$(openssl rand -hex 32)" > .env && chmod 600 .env   # the overview's secret
docker compose -f compose.view.yml up -d --build
# One token per node, for the .env of that node (RUNNER_SCHEDULER_REPORT_TOKEN):
docker compose -f compose.view.yml exec view /arsch \
  -view /etc/arsch/view.json -token build-1
```

The page has no login of its own. `--profile login` adds one, Caddy with HTTPS and a password,
which you can switch to your single sign-on (OIDC) or leave out for a reverse proxy you already
run. [docs/overview.md](overview.md) explains the page, its configuration, the tokens, the
login, alerts (a node falls silent, jobs wait long, out of memory), and what a proxy must let through.

## Configure in one place

The coordinator keeps the configuration of the nodes, so that a node's `host.json`
holds only what belongs to the node: its name, its overview, how it signs in, and whether the
coordinator may give it classes with access to the node. It is a process of its own
(`-coordinator`, the container `coordinator` of `compose.view.yml`), beside the overview and usually on
the same host. It reads the same `view.json` and checks tokens with the same secret; the overview
holds no key and no configuration and forwards the nodes' and the settings' requests to it,
so the nodes need only the overview's address. In `view.json`:

```json
"coordinator": { "dir": "/var/lib/arsch" }
```

and start it with the overview:

```bash
docker compose -f compose.view.yml --profile coordinator up -d
```

(It keeps that directory in the volume `coordinator`. `coordinator.url`, default `http://coordinator:8081`,
is where the overview reaches it, `coordinator.listen` where it listens. The login of
`compose.view.yml` sends the nodes' requests straight to it.) On each node, `host.json`
becomes:

```json
{
  "name": "build-1",
  "report": { "url": "https://runners.example.org/api/report" },
  "githubApp": { "viaOverview": true },
  "coordinator": { "hostAccess": false }
}
```

Everything else (budget, reserve, schedule, overrides, updates, classes) the node reads from
the coordinator at `/api/host/config` with its report token, and restarts its
scheduling with a changed configuration; running jobs keep running. A coordinated node hears of
a change at once: each of its polls for jobs tells the coordinator the versions of its
configuration and of the overrides, and the answer comes at once when they differ or when
they change. After a disruption the first poll catches up. It reads them on its own only every
ten minutes then, in case a notice got lost; a node that is not coordinated reads them every
minute. It keeps the last configuration in
the volume `state`, so it starts even while the coordinator is down. A node whose `host.json`
still has its classes hands it to the coordinator on its first contact, which keeps it from
then on: add `coordinator` to a working `host.json` and nothing else changes. Nodes without
`coordinator` keep their own `host.json`, so you can move them one at a time. The coordinator keeps
`hosts/<name>.json` (a `host.json` without the node's own settings) and `classes.json` (the
classes shared by all, used with `"catalog": {"classes": [...]}` without `repo`), each with its
last 20 versions.

**Change it on the page or through the API.** With `"pageConfig": true` in the `api` section of
`view.json`, the page gets **Settings**: each node's reserve, offer and classes, the shared
classes, the last versions to go back to, and **Add a node**, which keeps a configuration for
the new name and shows its token and `host.json`. Programs use `/api/v1/config/…` with a token of
level `admin` ([docs/api.md](api.md)). Both decide what runs on the nodes: keep the page
behind a login and admin tokens few.

**Host access stays the node's decision.** A class with `volumes` (such as the Docker
socket), `devices` or `extraArgs` reaches into the node; whoever may change the overview's
configuration could otherwise get root on every node. The node skips such classes, and
says so on the page, unless its own `host.json` has `"hostAccess": true`.

**The priority overrides live here too,** unless `api.overrides` in `view.json` names a file at
GitHub. Every node that reports to the overview and has no `overrides` of its own reads them
once a minute; you set them on the page, through the API or with the MCP server
([overrides.md](overrides.md)).

## One coordinator for all nodes

Without it, every node registers its own scale set per class and GitHub picks the node: it
offers a job to any node that reports room, and a job that waits on a full node stays there
for about five minutes before GitHub takes it back. Priorities only count within one node.

With the coordinator, the coordinator registers **one scale set per class** (named like the
class) and holds its session with GitHub. It needs `githubApp` in `view.json`, signs in with that
key, and serves the nodes whose configuration has `"coordinated": true`:

- each such node tells it, about every 20 seconds and right after every change, how many jobs of
  each class it would start now (`/api/host/dispatch`, a long poll with the report token);
- the coordinator takes every job GitHub has for a class, also while every node is full, and
  gives it to a node with room, the most urgent class first and the oldest job first within a
  class; a node that would start it at once wins over one that would only let it wait, and among
  those the faster one with more free room (below, [Faster nodes first](#faster-nodes-first));
- when no node would start a job at once, it waits on a node it fits once runners finish, and
  that node keeps the room that frees up for it (the reservation), even beside runners as urgent
  as it is: a job needing four cores is not overtaken forever by smaller jobs of the same
  priority, which a node without the coordinator lets happen so that another node may start it;
- a job a node holds back (its planner keeps it waiting) moves at once to another node that
  would start it, instead of after five minutes;
- the node registers its runners through the coordinator (`/api/host/runner`), so it needs no
  GitHub token for these classes; its planner still keeps it within its own budget, so a wrong
  decision of the coordinator can only make a job wait, never overload a node.

What it costs: the coordinator becomes a part every coordinated job depends on. While it is
down or unreachable, running jobs finish and their runners leave as usual, but no new runner starts
on a coordinated node; jobs wait at GitHub and start when it is back. After a restart it picks
up the jobs its scale sets already hold (GitHub's statistics count them) and hands them out again.
It keeps nothing on disk.

Switching is per node, and back again: set `"coordinated": true` in its configuration (on the
page or in `host.json`), and it stops listening to GitHub for its classes at the next start of its
scheduling (a changed configuration restarts it; running jobs keep running). Remove it to go back.
`"coordinated": false` on a class keeps that one class with its own listener. Coordinated and
other nodes with the same labels work side by side: GitHub offers each job to the coordinator's
scale set or to a node's own one, whichever reports room. All nodes that offer a class to
the coordinator must give it the same labels and runner group; one that differs is refused for that
class, and the page shows why. A node whose configuration just changed may still offer a class
the new one no longer has, for the few seconds until it starts anew with it: for two minutes the
coordinator neither takes nor refuses such a class, and the node starts no warm runner of a class
the coordinator has not taken, so a change raises no attention on the page. A node that stays
behind longer is refused as usual. A node's old scale set stays registered at GitHub without a
listener and gets no jobs; `-prune` removes it once you stay with the coordinator.

### Faster nodes first

Nodes are rarely alike. Each node measures the **speed** of one core by itself: it compresses a
fixed text for about a second, three times, whenever it is quiet (no runner runs a job and the
load is below a quarter of its cores), at the start and then every hour. It keeps the best value
of the last week in `/var/lib/arsch/speed.json`, so a restart in a busy moment still knows it.
The page shows it beside the node's cores as a factor of the mean of all nodes
(`speed 1.3×`), and the CPU's name and clock in its tooltip; those two are for information only,
as virtual machines often show a generic model and the clock says little across generations.

Among the nodes that would start a job **at once**, the coordinator picks the highest
*weight × free starts*, where a node's weight is its speed divided by the mean speed of the nodes
that offer the class, times its **preference** (default 1). So a fast idle node gets the job
before a slow idle one, but a fast node with one free place left loses to a slow one with four:
a full fast node is not faster than an idle slow one. A node that has not measured its speed yet
counts as average. The journal says when the weights decided, for example
`build-1 starts it at once (priority 3; weight 1.4 × 2 free = 2.8); build-2 scores lower (1 × 2 = 2)`.

The preference adjusts what the measurement cannot see. On the page it is the card
"Preference" in the node's settings (a factor for the node and one per class); in the node's
configuration it reads:

```json
"preference": { "factor": 0.5, "classes": { "e2e": 2 } }
```

- above 1 for a class whose jobs run better on this node than its CPU says (fast disks, much
  memory, a warm cache);
- below 1 to use the node a little less when there is a choice; to keep room for other work on
  the node, `reserveCpus` and `offerCpus` are the right tools, as a preference only decides among
  nodes that all have room;
- `0` for a reserve: the node gets a job only when no other node would start it at once.

A node with a [warm runner](how-it-works.md#warm-runners) idle for the class goes before all
others, whatever its weight: the job starts there without a runner to start first. A reserve
(preference 0) is the exception: it still gets a job only when no other node would start it. The journal
then says `build-2 has a warm runner for it`.

What does not change: the order of the jobs (priority, aging), the reservation on each node, and
that a node that would start a job at once wins over one that would only let it wait. No job
waits longer because of the preference. Without the coordinator GitHub picks the node, and speed
and preference have no effect.
