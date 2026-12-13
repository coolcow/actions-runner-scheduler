# How it works

What a node measures, how the planner decides which runner starts next, and how jobs reach a node.

```
                         GitHub (runner scale set API, long poll)
                          ▲            ▲               ▲
                          │ one scale set per class    │
┌─────────────────────────┴────────────┴───────────────┴──────────┐
│ node "build-1"                    arsch       │
│  measure CPU / memory / GPU  →  budget  →  plan  →  docker run   │
│                                                                  │
│  [web-e2e runner]  [web-check runner]  [web-check runner]  …     │
│  ephemeral containers, one job each, --cpus / --memory limits    │
└──────────────────────────────────────────────────────────────────┘
         │ optional: report state every 10 s (outbound only)
         ▼
   overview page with REST API (all nodes)
```

The words are defined in [GLOSSARY.md](../GLOSSARY.md).

1. **Measure the node.** At start it reads CPU threads, memory and GPUs (`/sys/class/drm`,
   NVIDIA also through `/proc/driver/nvidia`). The budget is what it measured minus what the
   node keeps for other work (`reserveCpus`, `reserveMemoryMB`), capped by what it offers at
   most (`offerCpus`, `offerMemoryMB`).
2. **Offer job classes.** For each class the node can run, it registers a
   [runner scale set](https://github.com/actions/scaleset). A class that needs more than the
   node has (weight, memory, `requires` such as `gpu:nvidia`) is not offered.
3. **Plan.** GitHub reports how many jobs wait per scale set. The scheduler starts one ephemeral
   runner container (just-in-time configuration) per job, but only while the CPU weights and memory
   of all runners fit into the budget:
   - a smaller `priority` starts first;
   - **reservation:** when the most urgent waiting class does not fit, nothing behind it starts,
     so a big job is not overtaken forever by a stream of small ones;
   - **aging:** every `agingMinutes` of waiting moves a class up one level, so no repository starves;
   - **exclusive:** while a class marked `exclusive` (a release, say) has jobs, nothing else starts;
   - **warm runners:** a class with `warm` keeps that many idle runners started, with room nothing
     else waits for ([below](#warm-runners));
   - **running jobs are never stopped,** not by planning, shutdown, restart or update.
4. **Limit each container.** `--cpus` is the class weight, `--memory` its memory without extra
   swap, `--pids-limit` bounds its processes, and `RUNNER_CPUS` tells the job how many cores it
   really has. A class with `"burst": true` gets CPU shares by its weight instead of the hard
   `--cpus` quota, so it may use idle cores beyond its weight (a browser test suite, say) without
   keeping others from their share.
5. **Explain.** `GET /status` and `GET /api/state` (read-only JSON) show the budget, the queue, the
   runners with their jobs, and for every waiting class *why* it waits: `budget` (with what is
   free and what is needed), `reserved` (behind which class), `exclusive`, `max`, `paused` or
   `backoff`. A class whose connection to GitHub is down says so, with the reason. The decision
   log keeps the last 500 events.

## Warm runners

Starting a runner takes a few seconds to a minute: `docker run`, perhaps an image pull, and the
runner's registration at GitHub. A class with `"warm": 2` keeps two runners started and idle on
each node that offers it. GitHub hands a new job of the class straight to one of them, and the
node starts the next warm runner behind it. They follow the rules above:

- **They count.** An idle runner takes its class's weight and memory from the budget and counts
  toward `max`, like any runner.
- **They come last.** Warm runners start only with room no job waits for: not while a class
  reserves the budget, and not while an exclusive class has jobs.
- **They give way.** When a waiting job of any class does not fit, idle runners of other classes
  leave until it does, the least urgent class first, and it starts in their room. An exclusive
  class, a pause, a closed time window and load beside the runners that shrinks the budget make
  them leave too. A runner that took a job in the same moment is not stopped: the node asks
  GitHub first, which refuses to take back a runner that has a job.
- **They cost little.** An idle runner holds a connection to GitHub and some memory for its
  process, but its weight and memory are reserved for it, so other jobs see less room. Keep the
  number small: one or two for the classes whose jobs are short and often.

With the coordinator, a node reports its idle runners, and the coordinator gives the next job of
the class to a node that has one before any other. GitHub may still hand the job to an idle
runner of another node in the same moment; the coordinator follows where it actually runs.

A restart stops no job: running containers finish and remove themselves, and the new process
counts them against the budget until then. The scale sets stay registered at GitHub, so waiting
jobs simply wait for the next start.

## How jobs reach a node: no polling interval, no webhooks

For every class it offers, the scheduler keeps one message session of the scale set API open.
That is an outbound HTTPS long poll: GitHub holds the request open for about 50 seconds and
answers the moment something happens (a job queued, started or finished); without news the
request ends empty and the next one starts at once. A queued job therefore reaches the node
within about a second, as fast as a webhook would, and there is no polling interval to set.

The scheduler deliberately has no webhook mode (`workflow_job` events):

- **It would not be faster.** The long poll already delivers a job the moment GitHub queues it.
- **It cannot replace the session.** GitHub hands a job to a scale set only through that session:
  the scheduler acquires the job there and tells GitHub with every poll how many jobs the node
  can take now, so a job that does not fit goes to another node with the same class. A webhook
  only says that a job exists. A webhook mode would have to give up scale sets for plain runners
  with labels, and with them the distribution across nodes: every node that receives the
  event would start a runner for the same job.
- **It would need inbound access.** A webhook endpoint must be reachable from GitHub, past any
  login in front of it, and guarded by a signature secret. The long poll needs no open port and
  works behind NAT, a home router or a login proxy.

The intervals that do exist are settings: `overrides.intervalSeconds` (how often the priority
overrides are read, default 60), `catalog.intervalSeconds` (the shared classes, default 60) and
`report.intervalSeconds` (how often the node reports to the overview, default 10).
