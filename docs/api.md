# REST API of the overview

The overview page shows people what the runner hosts do. The REST API gives the same to programs:
the state of every host that reports to the overview, the time-limited
[priority overrides](overrides.md) and, where the overview allows them, requests
to update a host. A dashboard, a chat bot, a release script or an AI assistant talks to this API;
the [MCP server in `examples/mcp`](../examples/mcp/README.md) is one such client and shows how.

The API lives under `/api/v1` on the overview. Its full description is an OpenAPI 3.1 document,
[`internal/api/openapi.json`](../internal/api/openapi.json), which every overview also serves at
`GET /api/v1/openapi.json`. Tests keep that document and the server in step, so it is the reference;
this page is the guided tour.

To read the document as a page, or to generate a client from it, use any OpenAPI tool on the
file; the overview serves no viewer of its own. For example, as one HTML file:

```bash
npx @redocly/cli build-docs internal/api/openapi.json -o api.html
```

A viewer in the browser can show the document but not send requests to the overview: the API
refuses requests from web pages of another origin (see [What to rely on](#what-to-rely-on)). Try
requests with curl, as in the tour below.

| Operation | Token level | What it does |
| --- | --- | --- |
| `GET /api/v1` | read | Who the server is, who the caller is, what the server offers |
| `GET /api/v1/openapi.json` | none | The OpenAPI description |
| `GET /api/v1/hosts` | read | All hosts with budget, classes, waiting jobs and runners |
| `GET /api/v1/hosts/{name}` | read | One host |
| `POST /api/v1/hosts/{name}/update` | write | Ask a host to update to the overview's version |
| `GET /api/v1/services` | read | The overview's own services: versions of overview and coordinator, and with an updater the newest version and the last update |
| `POST /api/v1/services/update` | write | Ask the updater to update overview, coordinator and MCP server to the newest version |
| `GET /api/v1/history?hours=6` | read | Load of all hosts over the last 1 to 24 hours |
| `GET /api/v1/journal?after=0` | read | What the coordinator did with each job and why: taken from GitHub, handed to a node, waiting (with the reason), moved, started, ended; ask again with the last `seq` for what is new |
| `GET /api/v1/metrics` | read | The same state for Prometheus ([Metrics](#metrics)) |
| `GET /api/v1/overrides` | read | The overrides in force |
| `GET /api/v1/overrides/{id}` | read | One override |
| `PUT /api/v1/overrides/{id}` | write | Set or replace an override |
| `DELETE /api/v1/overrides/{id}` | write | End an override now |
| `GET /api/v1/config/hosts` | admin | The nodes whose configuration the coordinator keeps (`coordinator` in `view.json`; the overview forwards `/api/v1/config/…` to it) |
| `GET`, `PUT /api/v1/config/hosts/{name}` | admin | Read or change a node's configuration |
| `GET /api/v1/config/hosts/{name}/history` | admin | Its last 20 states, to go back to one |
| `POST /api/v1/config/hosts/{name}/token` | admin | The report token of a new node |
| `GET`, `PUT /api/v1/config/classes` | admin | Read or change the classes all nodes share |
| `GET /api/v1/config/classes/history` | admin | Their last 20 states |

## Switch it on

The API is off until `view.json` has an `api` section ([`examples/view-api.json`](../examples/view-api.json)):

```json
{
  "listen": ":8080",
  "updates": true,
  "api": {
    "overrides": { "repo": "example-org/runner-config", "tokenEnv": "RUNNER_SCHEDULER_API_GITHUB_TOKEN" },
    "revoked": [],
    "requestsPerMinute": 120
  }
}
```

| Key | Meaning |
| --- | --- |
| `api` | `{}` is enough to serve the hosts and the history. |
| `api.overrides.repo` | The repository with the override file, the same one the hosts read (`overrides` in their `host.json`). Without it the coordinator keeps the overrides, when `view.json` has `coordinator` ([overrides.md](overrides.md)); with neither, every `/overrides` operation answers 501. |
| `api.overrides.branch`, `.path` | Default `priority` and `priority.json`. |
| `api.overrides.tokenEnv` | The environment variable with a GitHub token for that repository (fine-grained, **Contents: Read and write**, only this repository). Without a token the API can list the overrides of a public repository and change nothing. |
| `api.revoked` | Client names whose tokens are no longer accepted. |
| `api.requestsPerMinute` | Requests one client may send per minute (default 120). |
| `api.pageConfig` | `true` gives the overview page its settings: the nodes' configuration, the shared classes, their earlier versions, and a form that adds a node and shows its token and `host.json`. Like an admin token, for a page behind a login. Needs `coordinator`. |
| `api.pageOverrides` | `true` gives the overview page a form to set and end overrides, with the same rules as `PUT` and `DELETE /overrides/{id}`. The page has no token, so this is for a page behind a login ([overview.md](overview.md#login)). Needs `api.overrides` or `coordinator`. |
| `updates` | Outside `api`, because it also puts the Update button on the page: with it, `POST /hosts/{name}/update` works. |

With overrides at GitHub, keep the override file in a repository that holds configuration only, not code, and give the
overview a token for that repository alone. Then a leaked token of the overview can reorder the
queue for at most a week and nothing else. [SECURITY.md](../SECURITY.md) has the whole picture.

**To try the API without nodes,** start the demo. It serves made-up hosts and keeps the
overrides in memory, so every operation on this page works and nothing real is touched (only
update requests answer 501):

```bash
export RUNNER_SCHEDULER_REPORT_TOKEN=demo                  # the overview's secret; anything will do here
go run . -view examples/view-api.json -demo &              # page and API on http://localhost:8080
go run . -view examples/view-api.json -api-token me -api-level write    # prints a token for the tour below
```

## Tokens

Every client gets its own token. The overview derives it from its secret and the client's name, so
there is no list of tokens to keep, and the log names the client with every change:

```bash
# level read: every GET
docker compose -f compose.view.yml run --rm view -view /etc/arsch/view.json -api-token dashboard
# level write: also set and end overrides, ask hosts to update
docker compose -f compose.view.yml run --rm view -view /etc/arsch/view.json -api-token release-bot -api-level write
# level admin: also read and change the nodes' configuration, issue node tokens
docker compose -f compose.view.yml run --rm view -view /etc/arsch/view.json -api-token ops -api-level admin
```

Level `admin` decides what runs on the nodes: give it to as few clients as you would give a
login to the nodes.

A client name is lower-case letters, digits and dashes. The token has the form `<client>.<hex>` and
goes into every request as `Authorization: Bearer <token>`. The same name gives the same token
again, so a lost token is printed anew rather than replaced.

To take a token away, add the client's name to `api.revoked` and restart the overview. Changing the
overview's secret (`RUNNER_SCHEDULER_REPORT_TOKEN`) invalidates all API tokens at once, and also
the report tokens of all hosts.

The report token of a host does not open the API, and an API token cannot report as a host.

## A tour with curl

```bash
export API=https://runners.example.org/api/v1
export TOKEN=release-bot.3f1c…   # from -api-token
auth() { curl -sS -H "Authorization: Bearer $TOKEN" "$@"; }
```

**Does my token work, and what may I do?**

```bash
auth $API
```

```json
{
  "name": "arsch",
  "version": "v1.2.0",
  "time": "2026-11-09T12:00:00Z",
  "client": { "name": "release-bot", "level": "write" },
  "overrides": { "enabled": true, "writable": true, "store": "github", "repo": "example-org/runner-config",
                 "branch": "priority", "path": "priority.json", "maxDurationSeconds": 604800 },
  "updates": { "enabled": true }
}
```

**What are the hosts doing?** Each host comes with its last report: budget and what is used,
every class with its running and waiting jobs, why waiting jobs wait (`hold`), every runner with
its job and measured CPU and memory, and the overrides the host applies.

```bash
auth $API/hosts
auth "$API/hosts/build-1?events=true"   # with the host's decision log
```

A few fields that answer the usual questions:

| Question | Where to look |
| --- | --- |
| Is the host alive? | `status`: `ok`, `left` (stopped on purpose), `off` (temporary host, idle and silent), `lost` (silent although it should not be) |
| Why does my job wait? | `state.classes[].hold.reason`: `budget`, `reserved`, `exclusive`, `max`, `paused`, `backoff`, with `blocker` naming the class in the way |
| Is a class cut off from GitHub? | `state.classes[].offline` with `since` and `reason` |
| Which runner works on what? | `state.classes[].runnerList[]` with `job` and `usage` |
| Is the host on the current version? | `state.schedulerVersion` against `schedulerVersion` of `GET /api/v1` |

**Give the release the node for three hours:**

```bash
auth -X PUT $API/overrides/release -H 'Content-Type: application/json' -d '{
  "classes": ["release-build"], "priority": 1, "exclusive": true,
  "duration": "3h", "by": "release manager", "why": "release 2.4 goes out today"
}'
```

An override selects classes with `classes`, `repos` and `hosts` (at least one) and changes them
with `priority`, `exclusive` and `pause` (at least one). It always ends: after `duration`, or at
`until` (RFC 3339), at most seven days ahead. `why` is required, `by` defaults to the client's name.
The answer is the override as stored, `201` for a new one and `200` when it replaced one with the
same id. The hosts apply it within a minute, coordinated hosts within seconds. At GitHub the overview writes each change as one
commit to the override file, so the history of that file says who changed what; the coordinator
keeps the last 20 versions with who changed them. `overrides.store` of `GET /api/v1` says which.

**Pause a host before maintenance, then end the override early:**

```bash
auth -X PUT $API/overrides/gpu-1-maintenance -H 'Content-Type: application/json' \
  -d '{"hosts": ["gpu-1"], "pause": true, "duration": "2h", "why": "driver update"}'
auth $API/overrides
auth -X DELETE $API/overrides/gpu-1-maintenance
```

A pause starts no new runner there. Jobs that run finish; nothing in this project ever stops a
running job.

**Update a host** to the version of the overview (needs `updates` in `view.json` and `update` in
the host's `host.json`):

```bash
auth -X POST $API/hosts/build-1/update
auth $API/hosts/build-1 | jq .state.update
```

## Metrics

`GET /api/v1/metrics` gives the state of all hosts in the text format that Prometheus reads, for
graphs that outlast a restart of the overview and for alerts. It needs a token of level read, like
every other GET:

```yaml
scrape_configs:
  - job_name: runner-scheduler
    metrics_path: /api/v1/metrics
    scheme: https
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/api-token   # the output of -api-token prometheus
    static_configs:
      - targets: ["runners.example.org"]
```

[`examples/deploy/monitoring`](../examples/deploy/monitoring) has the whole setup: Prometheus
next to the overview, a Grafana dashboard of all nodes and classes, and alert rules. Every value
is a gauge; labels are `host`, `class` and `repo`.

| Metric | Meaning |
| --- | --- |
| `runner_scheduler_info{version, scheduler_version}` | The overview's build (always 1) |
| `runner_scheduler_host_up` | 1 while the host reports, 0 when it signed off or fell silent |
| `runner_scheduler_host_status{status}` | 1 for the host's `status` (`ok`, `left`, `off`, `lost`), 0 for the others |
| `runner_scheduler_host_last_report_timestamp_seconds` | When the host last reported |
| `runner_scheduler_host_update_requested` | 1 while an update waits for the host |
| `runner_scheduler_host_info{version, scheduler_version, lifetime}` | The host's build (always 1) |
| `runner_scheduler_host_accepting` | 1 while the host's schedule lets it take jobs |
| `runner_scheduler_host_capacity_cpus`, `_capacity_memory_bytes` | The machine |
| `runner_scheduler_host_speed` | Measured speed of one core (MB/s of a fixed compression), once the host measured it |
| `runner_scheduler_host_budget_cpus`, `_budget_memory_bytes` | What the runners may reserve together |
| `runner_scheduler_host_reserved_cpus`, `_reserved_memory_bytes` | What they reserve now |
| `runner_scheduler_host_external_cpus`, `_external_memory_bytes` | Load outside the runners, where the host counts it |
| `runner_scheduler_host_overrides` | Overrides in force on the host |
| `runner_scheduler_actions_cache_up` | 1 while the host's [Actions cache](actions-cache.md) works, 0 when its runners fall back to GitHub's |
| `runner_scheduler_actions_cache_max_bytes`, `_used_bytes`, `_disk_free_bytes`, `_entries` | Its limit, what it holds, the free space on its disk, its archives |
| `runner_scheduler_actions_cache_hits`, `_misses`, `_saves`, `_evictions`, `_refused` | Since the scheduler started: restores that found an archive or not, archives saved, removed, and refused for want of room |
| `runner_scheduler_image_cache_up` | 1 while the host's [image cache](configuration.md#image-cache) works, 0 when the jobs' Docker daemons pull from Docker Hub |
| `runner_scheduler_image_cache_max_bytes`, `_used_bytes`, `_disk_free_bytes`, `_items` | Its limit, what it holds, the free space on its disk, its layers and manifests |
| `runner_scheduler_image_cache_hits`, `_misses`, `_served_bytes`, `_evictions`, `_refused` | Since the scheduler started: pulls it served or fetched, the bytes the jobs got from the node, layers removed, and passed on without keeping for want of room |
| `runner_scheduler_disk_free_bytes`, `_total_bytes` | Free space and size of the disk of the host's Docker data, as its [disk guard](disk-guard.md) measures it |
| `runner_scheduler_disk_min_free_bytes`, `_target_free_bytes` | Below the first the guard cleans up, until the second is free |
| `runner_scheduler_disk_cleanups`, `_freed_bytes` | Since the scheduler started: cleanups, and what they freed |
| `runner_scheduler_class_priority`, `_weight` | Priority in force (1 is the highest) and CPUs per runner |
| `runner_scheduler_class_paused`, `_exclusive` | 1 while an override pauses the class, or it runs alone |
| `runner_scheduler_class_runners`, `_busy_runners` | Runners, and those that run a job |
| `runner_scheduler_class_waiting_jobs` | Jobs that wait for a runner |
| `runner_scheduler_class_oldest_wait_seconds` | How long the longest waiting job has waited |
| `runner_scheduler_class_held{reason}` | 1 while waiting jobs get no runner, with the reason as in `hold.reason` |
| `runner_scheduler_class_start_failures` | Failed runner starts in a row |
| `runner_scheduler_class_offline` | 1 while the class does not reach GitHub |
| `runner_scheduler_class_cpu_used_cores`, `_memory_used_bytes` | What its runners use now |
| `runner_scheduler_class_memory_throttled_runners` | Runners that work at their memory limit now |

A host whose status is not `ok` gives only its status and the time of its last report, so a host
that fell silent shows no runners it may no longer have. Each scrape counts against the client's
request limit; one every 15 seconds or more is far below it. The same rule as for the rest of
the API holds: metrics and labels are added, never renamed.

## Errors

Every answer that is not a success has the same body:

```json
{ "error": { "code": "read_only", "message": "the token of dashboard has level read; this needs level write" } }
```

`code` is for programs and stays as it is; `message` is for people.

| Status | `code` | Meaning |
| --- | --- | --- |
| 400 | `invalid` | The body is not JSON of the expected shape, or a query parameter is out of range |
| 401 | `unauthorized` | No token, or not a token of this overview; the message says which |
| 403 | `token_revoked`, `read_only`, `forbidden_origin` | The token may not do this |
| 404 | `not_found` | No such host, override or endpoint |
| 405 | `method_not_allowed` | The endpoint does not take this method (see `Allow`) |
| 409 | `conflict` | The override file changed at the same moment: nothing was written, send the request again |
| 409 | `no_update` | The host does not update from the overview |
| 413 | `too_large` | The body is larger than 64 KiB |
| 422 | `invalid` | The override breaks a rule; the message names every one |
| 429 | `rate_limited` | Too many requests of this client; `Retry-After` says when to try again |
| 501 | `not_enabled` | The overview is not configured for this |
| 502 | `upstream` | GitHub, which keeps the override file, did not answer as needed |
| 502 | `central_unreachable` | The coordinator, which answers `/api/v1/config/…`, did not answer the overview |

## What to rely on

- `/api/v1` only grows: new operations, new optional fields, new values in open lists such as
  event kinds and hold reasons. Ignore what you do not know. A breaking change would get a new
  prefix beside this one.
- Times are RFC 3339 in UTC. The answers that hold times to compare (`GET /api/v1`, `/hosts`,
  `/overrides`) carry the server's clock as `time`: compare with that, not with your own clock.
- The state of a host is its last report, a few seconds old for a host that is `ok`. Overrides are
  read from GitHub on every request; a host applies them up to a minute later.
- The history is kept in memory and starts anew when the overview restarts. So is the overview's
  copy of the coordinator's journal (the last 5000 entries); it survives a restart of the
  coordinator, whose own journal (the last 2000 entries) does not.
- The API is for programs: no CORS headers, and requests with the `Origin` of another web page are
  refused, so a page in a browser cannot use a token against it.

## Behind a reverse proxy

The overview page itself has no login; it is meant to sit behind a reverse proxy that has one
([overview.md](overview.md#behind-a-reverse-proxy)). The API brings its own authentication, so
programs that cannot log in at the proxy need a way past it, **for `/api/v1` only**:

| Path | Who calls it | At the proxy |
| --- | --- | --- |
| `/`, `/api/hosts`, `/api/history`, `/api/journal`, `/api/events`, `POST /api/hosts/{name}/update`, `POST /api/services/update` | The page in a browser | Behind the login. These endpoints carry no token check of their own and are not part of the API: they may change with the page. |
| `/api/report` | The schedulers, with their report tokens | Past the login. |
| `/api/services/report` | The overview's updater, with its token | Not at all: the updater reaches the overview on the compose network. |
| `/api/v1`, `/api/v1/…` | API clients, with API tokens | Past the login, when clients outside the proxy's login need it. |
| `/healthz` | Health checks | As you like; it says `ok` and nothing else. |

Make the exception for the exact prefix `/api/v1` and not for `/api`: the page's own endpoints
must stay behind the login. Serve the API over HTTPS only; the token is all a caller needs.

If the only client is a service next to the overview, such as the MCP server from `examples/mcp`
on the same Docker network, let it reach the overview directly and keep `/api/v1` closed at the
proxy.
