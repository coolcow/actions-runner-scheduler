# MCP server: the REST API at work

`actions-runner-scheduler-mcp` gives an AI assistant such as Claude Code four tools for your self-hosted
runners: it can say what the machines are doing and why a job waits, and it can set and end the
time-limited [priority overrides](../../docs/overrides.md).

It is also this project's worked example of a client of the overview's
[REST API](../../docs/api.md). Everything it knows it asks there. It is a Go module of its own
that imports nothing from the scheduler and nothing outside the standard library, so you can read
it in one sitting, copy it, or write the same thing in another language.

| Tool | Does | API call | Token level |
| --- | --- | --- | --- |
| `status` | budget and use of every host, running and waiting jobs with the reason for the wait, every runner with its job and its CPU and memory use, overrides in force | `GET /hosts` | read |
| `prio_list` | the overrides in force | `GET /overrides` | read |
| `prio_set` | add or replace an override: priority, exclusive or pause, for classes, repositories or hosts, until a time | `PUT /overrides/{id}` | write |
| `prio_clear` | end an override now | `DELETE /overrides/{id}` | write |
| `versions` | the version of the overview, the coordinator, every service the updater runs and every host; the newest version the updater found and what is behind | `GET /services`, `GET /hosts` | read |
| `update` | ask for an update: `what=overview` (overview, coordinator and MCP server together), `what=<host>`, or `what=all` (the overview first if it is behind, otherwise every host that is behind) | `POST /services/update`, `POST /hosts/{name}/update` | write |

A session only sees the tools its token can use: with level read, `prio_set`, `prio_clear` and
`update` are not offered. The override tools need an overview with an override file, `update` one
with `"updates": true` in its `view.json`.

## How it fits together

```
 assistant ── MCP ──▶ actions-runner-scheduler-mcp ── REST, /api/v1 ──▶ overview ◀── reports ── schedulers
 (its API token)      no secret, no state      (the same token)    │                    on the hosts
                                                                   └──▶ override file at GitHub
                                                                        (the hosts read it)
```

The server acts for whoever calls it, with the caller's own API token and nothing else. It has no
token of its own, no configuration file and no state, so it cannot do more for anyone than the
API allows them, and the overview's log names the real client with every change.

## Try it without machines

The overview's demo is a sandbox: made-up hosts, and overrides that live in memory. From the root
of the project:

```bash
export RUNNER_SCHEDULER_REPORT_TOKEN=demo            # the overview's secret; anything will do here
go run . -view examples/view-api.json -demo &        # page and API on http://localhost:8080
export RUNNER_SCHEDULER_API_URL=http://localhost:8080
export RUNNER_SCHEDULER_API_TOKEN=$(go run . -view examples/view-api.json -api-token me -api-level write)

cd examples/mcp
go build -o actions-runner-scheduler-mcp .
echo '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"status"}}' | ./actions-runner-scheduler-mcp
```

That prints the answer of the `status` tool as one line of JSON. To let an assistant use it, add
the program to your MCP client. For Claude Code:

```bash
claude mcp add runner-scheduler \
  -e RUNNER_SCHEDULER_API_URL=$RUNNER_SCHEDULER_API_URL -e RUNNER_SCHEDULER_API_TOKEN=$RUNNER_SCHEDULER_API_TOKEN \
  -- "$PWD/actions-runner-scheduler-mcp"
```

Then ask it "what are the runners doing?" or "pause build-2 for an hour, I need the machine", and
watch the page at <http://localhost:8080> follow.

## Run it

There are two ways. Both need the URL of an overview whose `view.json` has an `api` section, and
an API token that the overview printed
([docs/api.md, "Tokens"](../../docs/api.md#tokens)).

### As a service for all sessions (HTTP)

One server next to the overview, for every session in your network. Each session sends its own
API token with every request.

```bash
docker compose -f compose.view.yml up -d --build            # the overview, if it does not run yet
docker compose -f examples/mcp/compose.yml up -d --build    # the MCP server, on 127.0.0.1:8081
```

With the compose files of [`examples/deploy`](../deploy/README.md) it is part of the overview's
stack instead: `docker compose --profile mcp up -d` there starts the published image, and their
proxy files serve it at `/mcp`.

[`compose.yml`](compose.yml) joins the network of the overview's compose project and talks to it
directly as `http://view:8080`. For an overview somewhere else, set `RUNNER_SCHEDULER_API_URL`
to its URL and remove the network, as the file says. The container is a single static binary:
read-only, no capabilities, 64 MB.

Put it behind the reverse proxy that already serves the overview:

| Path | Goes to | At the proxy |
| --- | --- | --- |
| `/mcp` | the MCP server, port 8081 | Past the login: an MCP client cannot log in, and the server asks for an API token itself. Open it only to the network your sessions are in. |
| `/api/v1` | the overview | Can stay closed when the MCP server is the only API client: it does not go through the proxy. |
| everything else | the overview | Behind the login, as before. |

Print a token for each client on the overview and connect the client:

```bash
docker compose -f compose.view.yml run --rm view -view /etc/actions-runner-scheduler/view.json \
  -api-token laptop -api-level write
claude mcp add --transport http runner-scheduler https://runners.example.org/mcp \
  --header "Authorization: Bearer <token>"
```

`GET /healthz` answers `ok` without a token, for health checks.

### For one session on one machine (stdio)

The MCP client starts the program itself, and the token comes from the environment:

```bash
claude mcp add runner-scheduler \
  -e RUNNER_SCHEDULER_API_URL=https://runners.example.org -e RUNNER_SCHEDULER_API_TOKEN=<token> \
  -- /usr/local/bin/actions-runner-scheduler-mcp
```

This way the program calls `/api/v1` from the machine of the session, so the proxy must let that
path through ([docs/api.md, "Behind a reverse proxy"](../../docs/api.md#behind-a-reverse-proxy)).
The log goes to standard error, where the client shows it.

```
actions-runner-scheduler-mcp -api URL [-listen ADDR]
  -api URL      the overview (default: RUNNER_SCHEDULER_API_URL)
  -listen ADDR  serve MCP over HTTP at POST /mcp; without it: MCP over stdio,
                with the API token from RUNNER_SCHEDULER_API_TOKEN
  -probe URL    GET the URL and exit 0 when it answers 200 (health check of the container)
  -version      print the version
```

## What to watch out for

- **A write token is a real permission.** An assistant that holds one can pause every class and
  every host for up to seven days, and it will do so when a prompt asks for it. It cannot stop a
  running job, change a machine or run code. Give level write only to sessions that need it, keep
  the default level read for the rest, and let your MCP client ask before a tool that changes
  something runs. Every change is logged by the overview with the client's name and is one commit
  in the history of the override file.
- **One token per client.** Then a session can be locked out alone (`api.revoked` in `view.json`),
  and the log tells them apart.
- **The token is all a caller needs.** Serve `/mcp` over HTTPS only and only inside your own
  network: not on the internet, and not for sessions that run in someone else's cloud.
- **Tool results quote other people's text.** Job names, repository names and the reasons of
  overrides come from whoever wrote them. An assistant reads them as part of the answer, so they
  are one more reason to keep changes behind a confirmation.
- **Browsers are refused on purpose.** The server sends no CORS headers and rejects a request with
  another origin, so a web page cannot use a token against it. MCP clients that run inside a
  browser page will not work.
- **The rate limit is the API's.** The overview counts the requests of each client (120 a minute
  by default). A tool call is one request; when the limit is reached, the tool says when to try
  again.

## The protocol

The server speaks the current, stateless revision of MCP, **2026-07-28**: every request carries its
protocol version and the client's capabilities, `server/discover` describes the server, and over
HTTP the `MCP-Protocol-Version`, `Mcp-Method` and `Mcp-Name` headers must agree with the body. For
clients that are older it also answers the `initialize` handshake of the revisions **2025-11-25**
and **2025-06-18**, on the same endpoint and the same standard input. It keeps nothing between
two requests in either case.

What it leaves out, because four tools do not need it: sessions, server-sent event streams (`GET`
on `/mcp` answers 405), batches of messages, resources, prompts, and OAuth. Authentication is the
bearer token of the API.

## The code

| File | What is in it |
| --- | --- |
| [`api.go`](api.go) | The REST client: five calls, the error format, and the types for the parts of the answers that are used. Unknown fields are ignored, as the API asks. |
| [`tools.go`](tools.go) | The tools. Each is one API call and a function that turns the answer into text. |
| [`mcp.go`](mcp.go) | The protocol: one JSON-RPC message in, its answer out, for both eras of MCP. |
| [`http.go`](http.go), [`main.go`](main.go) | The two transports and the command line. |
| [`testdata/api`](testdata/api) | Answers recorded from the real API. The project's own tests write them (`go test ./internal/api -update`) and fail when one is out of date, so the tests here run against the API as it is, without starting it. |

If you write your own client, in any language, four habits from this one are worth copying:

1. Ask `GET /api/v1` first. It says who the token belongs to and what the server offers, so the
   client can leave out what will not work instead of failing later.
2. Compare times with the `time` field of the answer, not with your own clock.
3. Show the `message` of an error to the person or the model, and decide on its `code`.
4. Do not follow redirects with the token. A redirect on `/api/v1` is a login page.

The full description of the API for code generators is its OpenAPI document,
[`internal/api/openapi.json`](../../internal/api/openapi.json), which every overview serves at
`GET /api/v1/openapi.json`.

```bash
go test -race ./...     # in this directory
```
