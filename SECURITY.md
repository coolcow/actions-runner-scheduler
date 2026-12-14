# Security

## Reporting a vulnerability

Please report security problems privately through GitHub's
[private vulnerability reporting](https://docs.github.com/en/code-security/security-advisories/guidance-on-reporting-and-writing-information-about-vulnerabilities/privately-reporting-a-security-vulnerability)
("Report a vulnerability" on the Security tab) or by mail to mail@coolcow.org, not in a public
issue. You will get an answer
within a week. Fixes go into the latest version; there are no maintained older branches.

## How the code is checked

Every pull request, every push to `main` and a weekly run check the project on GitHub-hosted
runners: `govulncheck` for known vulnerabilities in what the Go code calls (CI), CodeQL for
weaknesses in the Go code and the workflows, and Trivy for known vulnerabilities with a fix in the
four images (workflow `security.yml`). Dependabot reports vulnerable dependencies and opens a pull
request with the fix; Renovate keeps dependencies, actions and tools current. Findings appear under
the repository's Security tab and are fixed through ordinary pull requests.

## The short version

1. **A runner runs the code of its repository on your node.** The containers and their limits
   keep jobs out of each other's way. They are not a wall against hostile code. Offer classes
   only for repositories whose contributors you trust.
2. **The scheduler is root on its node.** It holds the Docker socket. Whatever decides which
   code runs as the scheduler, or which containers it starts, decides about the node: the
   image you run, `host.json`, the class catalog, and the update chain.
3. **The overview page has no login of its own.** It belongs behind one: the optional login of
   `compose.view.yml` or a reverse proxy of yours. Its REST API and the report endpoint check
   tokens themselves.
4. **Tokens are per node and per client, never shared, never in Git.**
5. **The coordinator belongs to the overview alone.** It takes the page's settings only with a
   key the overview adds from the shared secret, and hands a node GitHub tokens and jobs only
   for what that node's configuration names. Still, publish no port for it, or admit the
   overview's address alone.

[docs/threat-model.md](docs/threat-model.md) goes through the attacks one by one, and
[docs/deployment.md](docs/deployment.md) turns them into a setup, example files and a checklist.

## Who holds what

| Part | Holds | If it falls into the wrong hands |
|---|---|---|
| Scheduler, one per node | The Docker socket. The private key of the GitHub App (**Administration** read and write, **Contents** read on the repositories it is installed on), or instead a GitHub token with **Actions** and **Administration** (read and write) on the repositories of its classes. Its own report token. | The node. The key or token registers runners, and Administration also reaches the settings of those repositories: install the app on those repositories only (or give the token only those). The key is the same on every node that uses the app; replace it at GitHub if one node is lost. |
| Runner container, one per job | What GitHub hands the job (its secrets, a `GITHUB_TOKEN`), and what the class mounts. | Whatever the job could do anyway. A class with the Docker socket in `volumes`, `--privileged` or host devices in `extraArgs`, or a privileged Docker daemon of its own, gives its jobs root on the node. A rootless daemon of its own (`runner.docker`) does not. |
| Configuration kept by the coordinator (`coordinator` in `view.json`) | No secret, but the classes of every node that reads it. | What the class catalog gives, on every such node, except classes with volumes, devices or `extraArgs`: those run only where the node's own `host.json` says `"hostAccess": true`. |
| Class definitions (`host.json`, class catalog) | No secret, but they name the image, volumes, devices and `docker run` flags of every runner. | Root on every node that reads them: a class can mount the Docker socket. |
| Override file | No secret. Priorities, exclusive and pause, each with an end at most 7 days ahead. | The queue can be reordered or paused for up to a week. No code runs, no job is stopped. |
| Overview | Its secret, from which every report token and every API token is derived. Optionally a GitHub token with **Contents** (read and write) on the override repository. | Reports can be forged and API tokens minted. With the GitHub token: whatever that token may write. With `"updates": true`: hosts can be asked to update, but only to a version that passes the checks below. |
| Coordinator (`-coordinator`, beside the overview) | The same secret, to check tokens. The nodes' configuration. Optionally the GitHub App's private key, when the nodes sign in through it. | What the overview's secret gives, and what runs on every node it configures (within its `hostAccess`). With the key: the runners and settings of every repository the app is installed on, and which node runs which job: it registers the runners of coordinated nodes and hands each its one-time runner configuration. It has no port of its own outside the compose network: keep it so, or admit the overview's address alone. The page's settings (`/api/config/…`) carry no token; the coordinator takes them only with the key the overview derives from the shared secret and adds when it forwards them. |
| Report token of a node | Itself. | False reports for that one node. It does not open the REST API and cannot report under another name. When the coordinator holds the GitHub App's key: also tokens of the app for an hour at a time (Administration, Contents read) on the repositories its configuration names; revoke the node (`revoked` in `view.json`) and they end within the hour. With `"coordinated": true`: also register runners under its own name in the coordinator's scale sets of the classes it offers, and so take jobs of those classes, with their secrets. The coordinator hands it tokens and jobs only for the repositories and classes its configuration there names. A node with its own `host.json` gets neither, unless `coordinator.ownConfigNodes` is on in `view.json`: then any repository and class of the app is within its reach. |
| API token, level read | Itself. | The names of your repositories, workflows and jobs, and the state of your nodes. |
| API token, level write | Itself. | Also: pause every class and node for up to 7 days, and ask nodes to update. |
| API token, level admin (and the page with `"pageConfig": true`) | Itself. | Also: change the configuration of every node the coordinator configures, so what runs there (within what each node's `hostAccess` allows), and issue report tokens. |
| Updater (`-updater`, beside the overview, only with `selfUpdate`) | The Docker socket of the overview's machine. Its own token (made like a node's, name `selfUpdate.updater`). Optionally a registry token. | That machine, and so the overview's secret and the coordinator's key. Its token gives no more than a node token: report the services, take update requests, and a GitHub token from the coordinator that may only read the source repository. |
| MCP server (`examples/mcp`) | Nothing. It passes the caller's API token on. | Nothing beyond the tokens that pass through it while it is compromised. |

What follows from the table:

- **Prefer the GitHub App to a personal token:** it acts as no person, its tokens last an hour,
  and its rights are those of the app, not yours. With several nodes, let the overview keep
  the key (`viaOverview`): then it is on one node instead of on all, and a lost node is
  revoked in `view.json` instead of by a new key on every node.
- **Give the scheduler's GitHub token only the repositories of its classes.** A fine-grained
  token cannot do less than Administration on a repository and still register runners, so the
  choice of repositories is the limit you control.
- **Keep the class catalog where changes are reviewed,** for example in a repository where
  `main` only changes through approved pull requests, and not on the branch of the override
  file. The override branch is meant to be written by workflows, people and assistants; the
  catalog is root configuration. The defaults put both on a branch called `priority`, and the
  scheduler warns at start when a node reads both from the same branch.
- **Keep the overrides at the coordinator, or the override file in a repository that holds
  nothing else,** and give the overview a token for that repository alone. A fine-grained token cannot be limited to a branch, so
  everything else in that repository is within its reach.
- **Give API tokens level read unless a client must change something,** one token per client, so
  that a client can be locked out alone (`api.revoked` in `view.json`) and the log tells them
  apart. An AI assistant with a write token will pause your nodes when a prompt asks for it;
  let its client ask before a tool that changes something runs.

## The update chain

A node with `update` in its `host.json` replaces its scheduler, which is root there, with an
image from a registry. It does so when the overview names another version and someone asks for
the update (or by itself, with `"auto": true`). Before it installs anything it checks:

1. that GitHub knows the version as a commit of the source repository (`update.repo`) and that
   this commit is ahead of the one it runs: no going back, no unrelated history;
2. that the image it pulled says it was built from exactly that commit (its label
   `org.opencontainers.image.revision`);
3. after the start, that the new scheduler stays up, and otherwise goes back to the previous
   image.

These checks catch mistakes: a wrong tag, an image from another commit, a build that cannot
start. The node does **not** verify a signature. The published images do carry a signed build
provenance, so a person can check by hand that an image was built by this repository's workflow
from a given commit: `gh attestation verify oci://ghcr.io/<owner>/<image>:<tag> --repo <owner>/<repo>`. The chain is as trustworthy as the three parties in
it: the overview that names the version, the GitHub repository that confirms the commit, and
the registry that delivers the image. So:

- **Whoever can push to the branch the images are built from can run code as root on every
  node that updates.** Protect `main` (changes through reviewed pull requests only) and the
  release tags, and keep the right to publish the package with the workflow alone.
- Dependency updates are part of that: nothing is merged automatically, base images and
  actions are pinned by digest, and the CI checks for known vulnerabilities every week.
- Prefer `"auto": false` and the Update button, node by node, unless you want every
  node to follow the overview at once.
- If you run your own fork, set `update.repo` and `update.image` to it. The defaults point to
  this project.

A Windows node replaces its `arsch.exe` instead, from the release the overview names: it checks
the version at GitHub as in 1., keeps the program only if its SHA-256 is the one in the release's
`SHA256SUMS` and the program says it is that version, and goes back to the previous program when
the new one does not stay up (as in 3.). Like the images, the program and its checksums come from
the same GitHub release; whoever can publish a release there can run code on such a node with
the rights of its user. The provenance is checked by hand: `gh attestation verify
arsch-windows-amd64.exe --repo <owner>/<repo>`.

The overview's updater (`selfUpdate` in `view.json`) runs the same checks for the overview, the
coordinator, the MCP server and itself: it takes the version from GitHub (the latest release, or
with `"follow": "main"` the newest commit on `main` whose checks all passed), never one older
than what runs, installs images only of that commit, and puts all of them back when one does
not stay up. With `"auto": true` a push to what it follows reaches the overview and, with
`"nodes": true`, every node that updates from it, within the updater's interval. Follow
releases unless the people who can push to `main` are the people you trust with every node.

## Self-hosted runners and public repositories

**This project is meant for private repositories. Do not use it for public ones.**
[GitHub advises the same](https://docs.github.com/en/actions/security-guides/security-hardening-for-github-actions#hardening-for-self-hosted-runners)
for every self-hosted runner.

Why the risk is high: anyone can open a pull request on a public repository, and a pull request
from a fork can change the workflow files it runs with, so no condition inside a workflow
protects a node. Its code then runs on your node:

- **inside your network:** it can reach other machines, routers, admin pages, cloud metadata
  and anything else the node reaches;
- **with root on the node** if its class mounts the Docker socket, a host directory or a
  device, or runs `--privileged` (also as a privileged Docker daemon of its own);
- **with lasting effect** through caches and volumes the class shares between jobs, even though
  every runner container is removed after its job.

It gets no repository secrets (GitHub withholds them from fork pull requests), and the
hardening preset and the firewall example make an attack harder, but none of that makes running
strangers' code safe.

The scheduler refuses a class of a public repository: it asks GitHub, without a token, whether
the repository is public, once an hour, and registers no scale set and no runner for one unless
the class says `"allowPublicRepository": true`. Without a clear answer from GitHub it refuses too.

If you set it anyway, at your own risk, do all of this:

- Settings → Actions → General → "Fork pull request workflows from outside collaborators":
  **Require approval for all outside collaborators**, and read every change before you approve,
  `.github/` first.
- A node of its own for the public repository's classes, with nothing on it you care about, in
  a network segment that reaches the internet only
  ([`runner-firewall.sh`](examples/deploy/maintenance/runner-firewall.sh) at least).
- Hardening preset `strict`, no `volumes`, `devices` or `extraArgs`, `"hostAccess": false`.
- No caches shared with the classes of other repositories.
- Never `pull_request_target` with a checkout of the pull request's code.

This repository's own workflows run on GitHub-hosted runners only, and `scripts/check.sh lint`
fails if one asks for anything else.

## Keeping secrets and private data out of this repository

`scripts/private-check.sh` refuses tokens, private keys and a private list of words (real
names, private addresses, host names) in files, commit messages, authors and committers. The
list itself never enters the repository: it comes from a file outside it or from the
repository secret `PRIVATE_PATTERNS`. It runs before every commit and push
(`git config core.hooksPath .githooks`) and in CI on every push and pull request, where it
prints where it found something, never what.

## What the software does on its side

- The just-in-time runner configuration and all tokens travel through the environment or
  standard input of a process, never through an argument list, where `ps` would show them.
- Tokens are derived with HMAC-SHA256 from the overview's secret and compared in constant time.
  Report tokens and API tokens of both levels are derived differently, so one never works as
  another, and a client cannot raise its own level.
- Runner containers get a CPU quota, a memory limit without extra swap and a limit of 8192
  processes by default.
- A running job is never stopped: not by planning, an override, a shutdown, a restart or an
  update.
- The overview and the MCP server are single static binaries in images from scratch. They run
  as an unprivileged user with a read-only file system and without capabilities.
- The overview's page forbids inline script, other origins and framing, and builds its DOM
  without HTML strings, so text from a workflow cannot become markup.
- The REST API and the MCP server send no CORS headers and refuse requests that carry the
  origin of another web page. Every client has its own request rate, bodies are limited in
  size, and every change is logged with the client's name and is one commit in the override
  file's history.
- Every HTTP server has timeouts, and every call of the Docker CLI has a time limit. The
  node's Actions cache limits header time and idle connections, not the length of an upload.
- The node's Actions cache takes the repository and the branches of a call only from the job's
  runtime token, after checking GitHub's signature, and answers only on a Docker network of
  its own ([threat model T4](docs/threat-model.md#t4-poisoned-caches-and-shared-volumes)).
- The node's image cache serves only pulls, signs in to Docker Hub anonymously and never passes
  on a job's credentials, so it holds only public images. It keeps content under its digest and
  checks it, and it resolves tags at Docker Hub on every pull.
- The MCP server never follows a redirect with a token and never repeats the URL of the
  overview or the cause of a network error to its callers.

## Before you expose anything

The full list, with the reasons, is in [docs/deployment.md](docs/deployment.md#checklist-before-anyone-else-can-reach-it).


- [ ] The overview is behind a login with HTTPS (`--profile login` or your own proxy); only
      `/api/report`, and `/api/v1` if needed, get past it ([docs/overview.md](docs/overview.md#login)).
- [ ] `/mcp` of the MCP server is reachable from your own network only.
- [ ] The coordinator publishes no port, or admits only the overview's address.
- [ ] `.env` and `host.json` are readable by their owner only and are not in Git.
- [ ] The GitHub App is installed on the repositories of the classes and the override file and
      no others (or the token of each node covers those and no others); its key file is
      readable by its owner only.
- [ ] The class catalog and the override file are in different places, and the catalog is
      reviewed.
- [ ] No class mounts the Docker socket where a rootless Docker daemon of its own
      (`"docker": {}`) would do; those that must exist only for repositories you trust like the
      node itself.
- [ ] `"updates": true` and `"auto": true` are on only if the source branch is protected.
- [ ] `"pageOverrides": true` is on only while the page is behind a login: it lets whoever
      reaches the page change priorities.
- [ ] `"pageConfig": true` is on only while the page is behind a login, and admin tokens are
      few: both change what runs on the nodes.
- [ ] `"hostAccess": true` is set only on nodes whose classes need the Docker socket or
      devices, and only where the overview is trusted like the node itself.
