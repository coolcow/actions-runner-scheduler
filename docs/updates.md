# Updates

How nodes, the overview and the coordinator move to a new version without stopping a job.

## Nodes

Every commit on `main` is published as `ghcr.io/<owner>/arsch:<commit>`,
every release tag also under its name (workflow `image.yml`), for `linux/amd64` and
`linux/arm64`, with a signed build provenance ([SECURITY.md](../SECURITY.md#the-update-chain)). A node with `update` in its
`host.json` updates to the version of the overview page, either when someone presses **Update**
on its card (or calls `POST /api/v1/hosts/{name}/update`) or, with `"auto": true`, by itself
whenever the page runs another scheduler:

```json
"report": {"url": "https://runners.example.org/api/report"},
"update": {"auto": false}
```

No connection goes to the node: the page names its version in the answer to every report,
together with a pending request. The node then

1. checks at GitHub (`repo`, Contents: read) that this version is a commit of the source
   repository that is newer than its own: an update never goes back or sideways;
2. starts a helper container from its own image with the Docker socket and its compose
   directory, because recreating its own container ends the process that does it;
3. the helper pulls `<image>:<version>` and installs it only if the image says that it was built
   from exactly that commit (its label `org.opencontainers.image.revision`, which the image
   workflow sets);
4. the helper gives the image the name of the compose service
   (`arsch:local`), runs `docker compose up -d --no-build --no-deps` for
   the scheduler alone, and watches the new scheduler for 30 seconds. If its container restarts,
   exits or fails its health check, the helper puts the previous image back.

**Running jobs keep running:** Compose stops only the scheduler, which leaves its runner
containers alone, and the new scheduler adopts them. A failed check, pull or start shows on the
card of the node with its reason; an automatic update tries each version once, a request tries
again. The helper container stays until the next update as the record of this one:
`docker logs <compose project>-update`. The page shows the button only to a node that is
behind it: a node whose scheduler differs from the page's compares the two commits at GitHub
(once per version of the page) and reports the result, so an overview on an older commit than
the node offers no update, and with `auto` the node does not try one. To go back by hand, `docker compose up -d --build`
builds the checkout on the node again.

`host.json`, `.env` and the compose file stay as they are, so a change to `compose.yml` itself
still needs a `git pull` and `docker compose up -d` on the node.

Things to know before you switch it on:

- The Update button is off by default, because the page is otherwise read-only and anyone who
  reaches it could press it: enable it with `"updates": true` in `view.json`, behind the reverse
  proxy with login. The page accepts the request only from itself (a header a cross-site form
  cannot send).
- Build the page from a commit on `main` or from a release tag (`env $(scripts/versions.sh)
  docker compose -f compose.view.yml up -d --build`), so that its version is a published image.
- With `"auto": true` every node follows the page at once. Update the page when you are ready
  for all of them to change, or leave `auto` off and use the button node by node.
- The image is private while the repository is: make the package public, or put a classic token
  with `read:packages` into the `.env` of each node as `RUNNER_SCHEDULER_REGISTRY_TOKEN`
  (compose.yml passes it on).
- An image of your own (`update.image`) must carry the revision label, or the nodes refuse it.
- The update trusts three things: the overview that names the version, GitHub that confirms the
  commit, and the registry that delivers the image. [SECURITY.md](../SECURITY.md) says what that
  means for who may write to `main`.

### Windows nodes

A Windows node ([windows.md](windows.md)) has no image: the same button, `POST
/api/v1/hosts/{name}/update` and `auto` replace its `arsch.exe` instead. It needs `update` in its
configuration like any node, and the page must run a **release**, because only releases carry the
Windows program. The node

1. checks at GitHub that the release is newer than its own, as above;
2. downloads `arsch-windows-<arch>.exe` of that release into `C:\arsch\update` and keeps it only
   if its SHA-256 is the one the release's `SHA256SUMS` names, and if the program says it is
   that version (`arsch.exe version`);
3. starts a copy of the program it runs as the helper (`arsch.exe update-exe`, without a window)
   and ends, as when its window is closed: runners keep running;
4. the helper keeps the old program as `arsch.exe.old`, puts the new one in place and starts it
   minimized, as at logon. If it does not run for 30 seconds, the helper puts the old one back
   (the new one stays as `arsch.exe.failed`) and starts that.

The helper's record is `C:\arsch\update.json`, its log `C:\arsch\update\helper.log`. Only a node
installed with `arsch.exe install` updates this way. A node on 0.14.0 or older is updated once more
by hand with `install`.

## The overview's own update

The overview, the coordinator and the MCP server can keep themselves up to date too, with one
more small service in their compose project: the **updater**
(`ghcr.io/<owner>/arsch-updater`, the scheduler's binary with the Docker
CLI). It updates on request (the page's Update button with `"updates": true`, or
`POST /api/v1/services/update`) and, only if you switch it on, by itself. In `view.json`:

```json
"selfUpdate": {"auto": false, "follow": "releases", "nodes": false}
```

> **Before you switch it on.** With `auto` or `nodes`, a new version reaches the overview, the
> coordinator and every node without anyone choosing the moment.
>
> - A bug that lets a service start but makes it work wrong (a scheduling mistake, a coordinator
>   that hands out no jobs) is **not** rolled back: the rollback only catches services that do
>   not start or stay up. A broken coordinator stops jobs on every coordinated node.
> - Whoever can push to what you follow runs code as root on every node that updates
>   ([SECURITY.md](../SECURITY.md#the-update-chain)). Follow `releases`, not `main`, unless the
>   people who can merge to `main` are the people you trust with every node.
> - The updater itself holds the Docker socket of the overview's machine.
>
> Running jobs are never stopped by an update. Leave `auto` off and press Update when you have
> time to look; the overview logs a warning at start while it is on.

| Key | Meaning |
|---|---|
| `auto` | Off by default. Update whenever a newer version is out. Without it, only on request: the page's button (with `"updates": true`) or `POST /api/v1/services/update`. |
| `follow` | `releases` (default): the latest release. `main`: the newest commit on `main` whose checks all passed, which includes the image workflow, so its images exist. |
| `nodes` | Off by default. Every node that updates from the overview (`update` in its configuration) follows the overview's version by itself, as with `update.auto`. |
| `repo` | Source repository, default the one of `projectUrl`. |
| `intervalMinutes` | How often the updater looks at GitHub; default 15. |
| `updater` | Name of the updater's token; default `updater`. |

Then add the service (`examples/deploy/single-host/compose.yml` has it under the profile
`updater`) with its token from `view -token updater` and start it. The updater

1. reports every 30 seconds to the overview what each service runs, the newest version at
   GitHub and how its last update went, and gets back the configuration and pending requests;
2. reads GitHub with `RUNNER_SCHEDULER_GITHUB_TOKEN` if set, else with a token of the
   coordinator's GitHub App that may only read the source repository, else without a token
   (a public repository);
3. updates the services whose image is one of the project's published images (`-updater-services`
   names others), all to the same version, with the helper container of a node: pull, check the
   revision label, recreate them together, watch them for 30 seconds, and put **all** of them
   back when one does not stay up. The updater itself goes last;
4. keeps per image only the new and the previous version (tag `previous`) and removes older
   ones, so updates do not fill the disk. A node's helper does the same.

`view.json`, `.env`, secrets and volumes are mounted, not part of an image, so an update never
changes the configuration. The page and `GET /api/v1/services` show the versions of overview
and coordinator (the overview asks the coordinator every 30 seconds), the newest version and the
state of the last update. A coordinator on another machine than the overview is not updated by
this updater.
