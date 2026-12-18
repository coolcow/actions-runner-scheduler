# Windows nodes

A Windows node runs jobs that need Windows, such as tests in Edge or of a Windows build. It is
optional and young: use it only for **your own private repositories**.

## What is different

A Linux node starts each runner as a Docker container. A Windows node starts the official runner
([actions/runner](https://github.com/actions/runner)) as a **process**, for classes with
`"runner": {"kind": "process"}`:

1. The node downloads the runner release once, checks its SHA-256 and unpacks it under
   `C:\arsch\runner\<version>`. `"version": "latest"` (the default) follows GitHub's newest
   release, looked up every six hours; `"2.330.0"` pins one. A version no class asked for in a
   day is deleted.
2. For each runner it copies that release into a fresh directory `C:\arsch\jobs\<runner>` and
   starts its `run.cmd` there. The JIT configuration is in the process's environment, never in
   its arguments. Of the node's own environment the runner gets only Windows' system variables
   (`PATH`, `SystemRoot`, the profile folders and the like), not the node's tokens; `TEMP` and
   `TMP` point into the runner's directory.
3. The runner runs in a **job object**: `memoryMB` caps the memory of the runner and all its
   child processes, and the class's CPUs (`runner.cpus`, default `weight`) cap its share of the
   machine's cores unless `runner.burst` is set.
4. When the runner ends, every process its job left running is stopped, and its directory goes
   with the checkout, the tools the job set up and its temporary files. Removing an idle runner
   stops the runner with every process of its job object.

The coordinator, the planner, priorities, reservations, time windows and overrides work as on any
node. A Windows node offers only process classes and a Linux node only container classes, so one
set of classes can hold both: `-check` on each node lists what it offers.

## What a job can reach

There is **no container**. A job runs with the rights of the user that runs `arsch.exe`, sees the
machine's files and processes, and reaches its network. That is why:

- a process class is **host access** ([ADR 0012](adr/0012-host-access-needs-the-nodes-consent.md)):
  from the overview's configuration a node offers it only when its own `host.json` says
  `"coordinator": {"hostAccess": true}`;
- a process class **never runs jobs of a public repository**: `allowPublicRepository` is refused,
  and the public-repository check (ADR 0015) applies as everywhere;
- run the node as a user of its own, without administrator rights, on a machine that holds
  nothing a job must not see;
- keep the **GitHub App's key off the node**: sign in through the overview
  (`"githubApp": {"viaOverview": true}`) or let the coordinator hand out the jobs. A job runs as
  the same user as the node and could read a key file. What it can read anyway is the node's
  report token, from the node's process: with it someone could report as this node
  ([T11](threat-model.md#t11-a-stolen-node-token)), but not reach GitHub.

## Disk

Each runner's directory goes when the runner ends, so checkouts and `_tool` do not pile up. What
a job writes outside it stays: caches in the user's profile (`npm`, `pip`, `ms-playwright`, NuGet),
installed programs. Point such caches into the runner's directory with the class's `env` (for
example `npm_config_cache`), or clean them up yourself. The [disk guard](disk-guard.md) and the
node's [Actions cache](actions-cache.md) are Docker parts and stay off on Windows.

## Setting it up

Windows builds are not signed yet, so Windows asks before it runs one ("More info", "Run
anyway"). Each release has `arsch-windows-amd64.exe` and `arsch-windows-arm64.exe` with their
`SHA256SUMS` and a build provenance (`gh attestation verify arsch-windows-amd64.exe --repo
coolcow/arsch`).

1. Write a `host.json` for the node (see [`examples/host-windows.json`](../examples/host-windows.json)),
   as for any node but without a key file.
2. Check it: `arsch-windows-amd64.exe -config host.json -check` lists what the node would offer.
3. Install it: `arsch-windows-amd64.exe install -config host.json`. Run it as the user the jobs
   should run as; it needs no administrator rights. Close a node you started by hand first. It
   - copies the program to `C:\arsch\arsch.exe` and the configuration to `C:\arsch\host.json`,
   - asks for the report token (or takes it from `RUNNER_SCHEDULER_REPORT_TOKEN`; a node without an
     app also for its GitHub token) and keeps it as an environment variable of the user, never in a
     file,
   - puts `arsch.cmd` into the user's Startup folder, which starts the node at every logon,
     **without a window**, with an icon in the notification area (see below),
   - lists it under the installed apps as "Actions Runner Scheduler node",
   - and starts it (`-no-start`: only at the next logon).

To update, press **Update** on the overview, as for any node: with `"update": {}` in its
configuration the node replaces its own `arsch.exe` with the one of the overview's release and
goes back if the new one does not start ([updates.md](updates.md#windows-nodes)). By hand: quit
the node from its icon and run `install` with the new program. To pause, use the
node's time windows (`schedule`) or a pause override in the overview, or quit the node.

**Uninstall** from the installed apps or with `C:\arsch\arsch.exe uninstall` (`-keep-config` keeps
`host.json` and its tokens). It refuses while the node runs or a runner still runs a job; then it removes the
Startup entry, the app entry, the token variable and `C:\arsch` with the runner versions and the
runners' directories.

A runner started just before the node stopped is found again when it starts, by the
`arsch-runner.json` in its directory; if a node was stopped while a runner ran, what that
runner's job left behind is stopped only with the runner's process tree.

## Status page and icon

A node started from Explorer, its Startup file or an update runs without a console window, so it
cannot be closed by accident:

- **Icon in the notification area** (Windows may put it behind the arrow beside the clock; drag it
  out to keep it in sight). Its tooltip says how many jobs run and wait, or until when the node
  pauses. A click opens the status page; its menu has *Open status page*, *Open log file* and
  *Quit node…*, which asks first. Jobs that run then finish; the node takes no new ones until it
  starts again (next logon, or start `C:\arsch\arsch.exe`). Starting it while it runs only says
  so.
- **Status page** at `http://127.0.0.1:8095/` (or at `statusAddr` when `host.json` sets one; on
  another free port when 8095 is taken, which the log names): whether the node takes jobs, its
  classes with running and waiting jobs and why they wait, the budget in use and the last 300
  lines of the log, refreshed every three seconds. A node that reports to an overview has a
  button there that opens it in the overview: at its settings (*Edit in the overview*) when the
  coordinator keeps its configuration, since the status page changes nothing. Without `statusAddr` it is reachable only from
  the machine itself; the log is shown only there in any case.
- **Log file** `C:\arsch\arsch.log`: at 5 MB it becomes `arsch.log.1`, so the log never takes
  more than 10 MB.

Run by hand in a terminal (`C:\arsch\arsch.exe -config C:\arsch\host.json`), the node logs there
as before, and Ctrl+C stops it; `-tray` starts it without a window from there too. The icon
needs no signed program.

Not yet on Windows: the node's speed (the coordinator sees it as unmeasured), the Actions cache, the disk guard, `externalLoad`, Docker
in a job, a signed program and a service.
