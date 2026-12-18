# Glossary: Actions Runner Scheduler (ARSch)

Decides which waiting GitHub Actions job gets room on a self-hosted node, and when to start its
runner, so that several repositories share a few nodes in priority order without overloading
them.

## Language

### The project's name

**Actions Runner Scheduler**:
The project's name in running text; "the tool" when repeated. Where a short name is used in
text, it is written **ARSch**. Lowercase `arsch` only where it is a technical name: the
repository, commands, images, the domain.
_Avoid_: lowercase arsch in prose, ARSCH, "Actions Runner SCHeduler"

### Nodes and their runners

**Node**:
A computer with Docker that runs the **Scheduler** and its **Runners**. The REST API calls it a host.
_Avoid_: machine, satellite, agent, worker

**Scheduler**:
The service on each **Node** that starts **Runners** in priority order within the node's **Budget**.
_Avoid_: manager, controller, autoscaler

**Runner**:
An ephemeral container that runs exactly one job of one **Class**, then removes itself.
_Avoid_: agent, worker

**Class**:
One kind of job: a repository, the labels a workflow asks for, a **Weight**, memory and a runner image.
_Avoid_: job type, pool, queue

**Scale set**:
What GitHub hands jobs of one **Class** through; a **Node** registers one per class, the **Coordinator** one for all **Coordinated nodes**.
_Avoid_: runner group, pool

### Room on a node

**Budget**:
The CPU units and memory a **Node** gives to **Runners**: what it has, minus its **Reserve**, at most its **Offer**.
_Avoid_: capacity, quota, limit

**Reserve**:
What a **Node** keeps for its other work and never gives to **Runners**.

**Offer**:
The most a **Node** gives to **Runners**, however much is free.

**External load**:
What containers outside the **Runners** use on a **Node**, counted against its **Budget** on top of the **Reserve**.

**Weight**:
The CPU units one **Runner** of a **Class** counts against the **Budget**.
_Avoid_: cost, size, cores

**Burst**:
A **Class** whose **Runners** may use idle cores beyond their **Weight**, while still counting only their weight.

**Warm runner**:
An idle **Runner** a **Class** keeps started ahead of its jobs, so the next job starts at once. It takes only room no waiting job needs.
_Avoid_: pool, standby runner, min runners

**Hardening**:
How much a job may do inside its **Runner**, chosen per **Class** by a preset (`standard`, `strict`, `off`).

**Internet only**:
A **Class** whose **Runners** reach the internet and the node's caches but not the LAN (`"lan": false`); a holder container keeps each such runner's network namespace, with routes that refuse private addresses.
_Avoid_: LAN firewall, egress filter

**Host access**:
What a **Class** has when it reaches into its **Node** (volumes, devices, extra `docker run` flags, a privileged **Job daemon**); such a class runs only where the node itself allows it.

**Job daemon**:
The Docker daemon a **Runner** of a **Class** with `runner.docker` gets for itself, in a container beside it that goes when the job ends. Rootless by default, which is no **Host access**.
_Avoid_: sidecar, DinD container

**Process class**:
A **Class** with `runner.kind` `process`: a Windows **Node** starts its **Runner** as a process in a directory of its own instead of a container. Always **Host access**.
_Avoid_: native runner, bare-metal runner

**Public repository class**:
A **Class** whose repository anyone can see. A **Node** runs it only when the class opts in, because a stranger's pull request would run on the node.

### Order of jobs

**Priority**:
The rank of a **Class**; the smaller number starts first.

**Reservation**:
The rule that nothing less urgent starts while the most urgent waiting **Class** does not fit, so a big job is not overtaken forever.
_Avoid_: blocking, holding

**Aging**:
The rule that a waiting **Class** moves up one **Priority** level per interval, so nothing starves.

**Exclusive class**:
A **Class** that, while it has jobs, lets nothing else start.

**Override**:
A change of **Priority**, exclusivity or a pause for some **Classes** or repositories, for a limited time, on all **Nodes** at once.
_Avoid_: rule, exception

**Backoff**:
The growing wait of a **Class** after **Runners** that failed to start.

### Around the nodes

**Overview**:
The page and REST API that show every **Node** from the **Reports** it receives.
_Avoid_: dashboard (the overview has a dashboard view), view, UI

**Report**:
The state a **Node** sends to the **Overview** every few seconds, outbound.

**Coordinator**:
The process beside the **Overview** that keeps every **Node configuration** and the GitHub App's key, and hands **Coordinated nodes** their jobs.
_Avoid_: central service, central unit, controller

**Node configuration**:
Everything about a **Node** except what only the node may decide (its name, how it signs in, **Host access**), kept by the **Coordinator**.
_Avoid_: host.json (the node's own file)

**Coordinated node**:
A **Node** that takes its jobs from the **Coordinator** instead of from its own **Scale sets**.

**Speed**:
How fast one core of a **Node** compresses a fixed text, measured by the node itself while it is quiet. The **Coordinator** compares it between nodes.
_Avoid_: performance, benchmark score

**Preference**:
A factor on a **Node**, or on one **Class** of it, that multiplies its **Speed** when the **Coordinator** picks among the nodes that would start a job at once. 0 makes the node a reserve.
_Avoid_: node weight, node priority (**Weight** and **Priority** mean other things)

**Actions cache**:
A **Node**'s own store for `actions/cache` and the setup actions' caches, used by the **Classes** that ask for it; it keeps repositories and branches apart as GitHub does and has a fixed size.
_Avoid_: local cache, cache server, runner cache (a named volume is something else)

**Image cache**:
A **Node**'s own registry mirror for Docker Hub, which the Docker daemons of its jobs (`runner.docker`) pull through; it keeps only public images, by digest, and has a fixed size.
_Avoid_: registry, pull-through cache (in prose), image store

**Job statistics**:
What a **Node** keeps of its finished jobs (wait, duration, CPU and memory of the **Runner**) and sums up per **Class**, with a **Suggested reservation**.
_Avoid_: metrics (those are the Prometheus metrics), history (the load graphs)

**Suggested reservation**:
A **Weight** and memory for a **Class** that its measured jobs point to. Only a person changes the class.
_Avoid_: rightsizing, recommendation
**Disk guard**:
The part of a **Node** that measures the free space of Docker's disk every minute and, below a threshold, cleans up in steps (leftovers, build cache, unused images, the **Actions cache**) until a target is free again.
_Avoid_: cleanup job, garbage collector (Docker's `builder.gc` is something else)

**Shared class**:
A **Class** defined once for all **Nodes**, in the **Coordinator** or in a catalog file.

**Update**:
A **Node** or the **Overview** stack moving to the version the **Overview** runs, which the node pulls itself.

**Updater**:
The small service that performs the **Update** of the **Overview** stack.

### Access

**Overview secret**:
The one secret from which every **Node token** and **API token** is derived.

**Node token**:
The token a **Node** reports, signs in and fetches its configuration with; valid for that node's name only.
_Avoid_: report token (its environment variable is still called that), host token

**API token**:
The token of one REST API client, with a level: read, write or admin.
