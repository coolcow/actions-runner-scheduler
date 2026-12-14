# Priority overrides

Sometimes priorities should change for a while without editing every `host.json`: "the release
is exclusive until 15:00", "defer the docs repository until 18:00". An override selects classes
(by name, on every node) or repositories (`owner/repo`), optionally only on some `hosts`, and
sets another `priority`, makes them `exclusive`, or `pause`s them. A paused class starts no new
runner: its running jobs finish, its scale set offers GitHub no further jobs, so another node
with the same class takes them, and jobs it already holds wait until the pause ends. `hosts`
alone pauses a whole node ("free the laptop until 18:00"). Every override has an end (at most
7 days), says who set it and why. Running jobs are never stopped.

Overrides live in one of two places:

- **At the coordinator** (the default when you run one). It keeps them in `overrides.json` in its
  directory (`/var/lib/arsch`), with the last 20 versions and who changed them. Nothing else to
  set up: no repository, no GitHub token. Every node that reports to the overview and has no
  `overrides` in its `host.json` reads them there with its report token (`/api/host/overrides`;
  a proxy with a login lets it pass like the other `/api/host/…` paths). A coordinated node
  hears of a change at once on the connection it keeps to the coordinator anyway, and reads
  them on its own only every ten minutes in case a notice got lost; any other node reads them
  once a minute.
  You set them through the REST API, the MCP server or the page.
- **In a repository at GitHub,** for nodes without a coordinator, or when someone who cannot
  reach your network (a workflow, an AI agent elsewhere) should set them. One JSON file on a
  dedicated branch (default branch `priority`, file `priority.json`); changing it triggers no CI,
  and the commit history records who changed what. Use a repository that holds nothing else, so
  a token for it can do nothing else. Nodes with `overrides` in their `host.json` read that file
  once a minute; the overview's API changes it when `view.json` names it in `api.overrides`,
  and then the coordinator keeps none.

If the overview or GitHub is unreachable, the last overrides stay in force until they end. An
invalid entry is skipped and logged; the others apply.

There are four ways to set one. They follow the same rules.

**With the command line** of the scheduler binary and a GitHub token for the override repository
(only for overrides at GitHub):

```bash
export RUNNER_SCHEDULER_PRIORITY_REPO=example-org/runner-config
export GITHUB_TOKEN=github_pat_…    # Contents: read and write on that repository
arsch prio list
arsch prio set -id release -classes release,web-e2e -exclusive -for 3h \
  -by "release workflow" -why "v2.4.0"
arsch prio set -id docs-later -repos example-org/docs -priority 9 \
  -until 2026-11-09T18:00:00+01:00 -by alice -why "feature freeze"
arsch prio set -id laptop-off -hosts laptop -pause -for 2h \
  -by alice -why "needs the laptop"
arsch prio clear -id release
```

**Through the REST API** of the overview, with an API token and no GitHub token on the caller's
side ([docs/api.md](api.md)). The MCP server for AI assistants uses the same call:

```bash
curl -X PUT https://runners.example.org/api/v1/overrides/release -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"classes": ["release"], "exclusive": true, "duration": "3h", "why": "v2.4.0"}'
```

**On the overview page,** with a form under "Priority overrides" that ticks classes and hosts,
picks the effect and the duration, and ends an override with one click. It is off until
`view.json` has `"pageOverrides": true` in its `api` section (with the coordinator or
`api.overrides`), because whoever reaches the page
can then change priorities: keep the page behind a login ([Overview page](coordinator.md#the-overview)).

**By hand** or through the GitHub API, in the file itself (at GitHub; the coordinator's file
has the same shape):

```json
{"overrides": [{"id": "release", "classes": ["release"], "priority": 1, "exclusive": true,
  "until": "2026-11-09T15:00:00+01:00", "by": "release workflow", "why": "v2.4.0"}]}
```

Later entries win; `prio` and the API drop ended entries on their next write.
