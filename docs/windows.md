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
   starts `bin\Runner.Listener.exe run` there. The JIT configuration is in the process's
   environment, never in its arguments. `TEMP` and `TMP` point into the runner's directory.
3. The runner runs in a **job object**: `memoryMB` caps the memory of the runner and all its
   child processes, and the class's CPUs (`runner.cpus`, default `weight`) cap its share of the
   machine's cores unless `runner.burst` is set.
4. When the runner ends, its directory goes with the checkout, the tools the job set up and its
   temporary files. Removing an idle runner stops the runner with every process of its job
   object.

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
  nothing a job must not see.

## Disk

Each runner's directory goes when the runner ends, so checkouts and `_tool` do not pile up. What
a job writes outside it stays: caches in the user's profile (`npm`, `pip`, `ms-playwright`, NuGet),
installed programs. Point such caches into the runner's directory with the class's `env` (for
example `npm_config_cache`), or clean them up yourself. The [disk guard](disk-guard.md) and the
node's [Actions cache](actions-cache.md) are Docker parts and stay off on Windows.

## Setting it up

Windows builds are not signed yet, so Windows asks before it runs one.

1. Build `arsch.exe` (`GOOS=windows go build -o arsch.exe .`) or take it from a release.
2. Write `C:\arsch\host.json` (see [`examples/host-windows.json`](../examples/host-windows.json)),
   as for any node, and set the tokens it names as environment variables of the node's user.
3. `arsch.exe -config C:\arsch\host.json -check` lists what the node would offer.
4. Start `arsch.exe -config C:\arsch\host.json`. It runs in its own window and logs there;
   closing the window stops the node, while runners with a job finish their job.

Not yet on Windows: updates from the overview (replace `arsch.exe` and start it again), the
Actions cache, the disk guard, `externalLoad`, Docker in a job, an installer and a service.
