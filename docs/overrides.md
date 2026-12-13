# Priority overrides

Sometimes priorities should change for a while without editing every `host.json`: "the release
is exclusive until 15:00", "defer the docs repository until 18:00". An override selects classes
(by name, on every node) or repositories (`owner/repo`), optionally only on some `hosts`, and
sets another `priority`, makes them `exclusive`, or `pause`s them. A paused class starts no new
runner: its running jobs finish, its scale set offers GitHub no further jobs, so another node
with the same class takes them, and jobs it already holds wait until the pause ends. `hosts`
alone pauses a whole node ("free the laptop until 18:00"). Every override has an end (at most
7 days), says who set it and why. Running jobs are never stopped.

Overrides live in one JSON file on a dedicated branch of a repository (default branch `priority`,
file `priority.json`). Changing it triggers no CI, the commit history records who changed what,
and anyone who may write there can set them: a person, a workflow, or an AI agent that cannot
reach your network. Use a repository that holds nothing else, so a token for it can do nothing
else. Every node with `overrides` in its `host.json` reads the file once a minute. If GitHub
is unreachable, the last overrides stay in force until they end. An invalid entry is skipped and
logged; the others apply.

There are four ways to set one. They write the same file and follow the same rules.

**With the command line** of the scheduler binary and a GitHub token for the override repository:

```bash
export RUNNER_SCHEDULER_PRIORITY_REPO=example-org/runner-config
export GITHUB_TOKEN=github_pat_…    # Contents: read and write on that repository
actions-runner-scheduler prio list
actions-runner-scheduler prio set -id release -classes release,web-e2e -exclusive -for 3h \
  -by "release workflow" -why "v2.4.0"
actions-runner-scheduler prio set -id docs-later -repos example-org/docs -priority 9 \
  -until 2026-11-09T18:00:00+01:00 -by alice -why "feature freeze"
actions-runner-scheduler prio set -id laptop-off -hosts laptop -pause -for 2h \
  -by alice -why "needs the laptop"
actions-runner-scheduler prio clear -id release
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
`view.json` has `"pageOverrides": true` in its `api` section, because whoever reaches the page
can then change priorities: keep the page behind a login ([Overview page](coordinator.md#the-overview)).

**By hand** or through the GitHub API, in the file itself:

```json
{"overrides": [{"id": "release", "classes": ["release"], "priority": 1, "exclusive": true,
  "until": "2026-11-09T15:00:00+01:00", "by": "release workflow", "why": "v2.4.0"}]}
```

Later entries win; `prio` and the API drop ended entries on their next write.
