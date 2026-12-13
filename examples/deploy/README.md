# Example setups

Compose files for the layouts in [docs/deployment.md](../../docs/deployment.md), which explains
the steps, and [docs/threat-model.md](../../docs/threat-model.md), which explains the choices.
Copy a directory to the node, fill in the `*.example*` files without the `.example`, and start
it. Nothing filled in belongs in Git (`.gitignore` here keeps it out).

| Directory | Runs | Access |
|---|---|---|
| [`single-host`](single-host) | overview, coordinator and scheduler on one node | `compose.yml` alone: the page on `127.0.0.1:8080`; `+ with-nginx-proxy.yml` or `+ with-traefik.yml`: HTTPS and a login |
| [`multi-host/overview`](multi-host/overview) | the overview (page and REST API) | the same three choices; the nodes' paths pass the login with their own tokens |
| [`multi-host/coordinator`](multi-host/coordinator) | the coordinator on a node of its own | port on one interface for a VPN, or a proxy file with HTTPS that admits the overview's address only |
| [`multi-host/node`](multi-host/node) | the scheduler of one node that runs jobs, once per node | no port to the outside |
| [`multi-host/view.example.json`](multi-host/view.example.json) | the `view.json` of the overview and the coordinator | — |
| [`proxies/nginx-proxy`](proxies/nginx-proxy), [`proxies/traefik`](proxies/traefik) | a minimal reverse proxy with Let's Encrypt, if you run none yet | ports 80 and 443 |
| [`monitoring`](monitoring) | Prometheus and Grafana for the overview's metrics: a dashboard of all nodes and alert rules | Grafana on `127.0.0.1:3000`; Prometheus not published |
| [`maintenance`](maintenance) | `daemon.json` with log and build cache limits, a daily cleanup script, `runner-firewall.sh` that keeps runners out of the LAN | — |

A proxy file is added to the compose file of the same directory:

```bash
docker compose -f compose.yml -f with-traefik.yml up -d
```

The overview's compose files also hold the [MCP server](../mcp/README.md) for AI assistants,
which starts only with the profile `mcp`. Alone it listens on `127.0.0.1:8082` (`MCP_PORT`); with a
proxy file it is at `https://<SITE>/mcp`, past the login, as it asks for an API token itself:

```bash
docker compose -f compose.yml -f with-traefik.yml --profile mcp up -d
```

The images are `ghcr.io/coolcow/actions-runner-scheduler` (the scheduler) and
`ghcr.io/coolcow/actions-runner-scheduler-view` (overview and coordinator) and
`ghcr.io/coolcow/actions-runner-scheduler-mcp` (the MCP server). `TAG` in
`.env` picks the version: pin a release rather than following `main`.
