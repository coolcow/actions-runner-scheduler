# Monitoring with Prometheus and Grafana

Optional: the scheduler needs none of it. The overview already draws the last hours; this keeps
weeks, and tells you when something is wrong.

![The Grafana dashboard with the demo's made-up nodes](dashboard.png)

| File | What it is |
| --- | --- |
| [`compose.yml`](compose.yml) | Prometheus (30 days, at most 2 GB, not published) and Grafana on `127.0.0.1:3000`; the comment at the top has the steps |
| [`prometheus.yml`](prometheus.yml) | Reads `GET /api/v1/metrics` of the overview every 30 seconds with a read token |
| [`alerts.yml`](alerts.yml) | A node lost, jobs waiting longer than 30 minutes, a class cut off from GitHub, runner starts that fail, metrics missing |
| [`grafana/`](grafana) | The data source and the dashboard, provisioned: they are there at the first start |

Prometheus evaluates the alert rules and shows them at its own page; to be told, add an
Alertmanager or build the same queries into Grafana's alerting. What every metric means:
[docs/api.md, "Metrics"](../../../docs/api.md#metrics).

To try it without nodes, run the overview's demo (`go run . -view examples/view-api.json -demo`
in the root of the project), point `prometheus.yml` at it and print a token with
`-api-token prometheus`.
