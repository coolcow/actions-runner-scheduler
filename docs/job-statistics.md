# Job statistics and suggested reservations

Every node keeps the jobs its runners ran: how long each waited, how long it ran, and what its
runner used. From them the page shows, per class and node, what the jobs need, and suggests a
`weight` and `memoryMB` for the class. Nothing changes by itself: you decide, and set the class
where you always do (on the page under Settings › Shared classes, or in `host.json`).

## Where to find it

- **Job flow**, card "Jobs and reservations": one line per class and node with the jobs of the
  last 30 days. With one node chosen, only that node's classes.
- **Settings › Shared classes**: beside CPU and RAM of a class, a small mark with the measured
  value where it differs. Over several nodes it is the larger of their suggestions, as the class
  has to fit on each of them.
- **REST API**: `jobStats` on every class of `GET /api/v1/hosts` ([api.md](api.md)).

## What is measured

The node measures its runner containers every 15 seconds, as it does for the runners shown on
the page. While a runner runs a job, each measurement also goes to the job:

| Value | What it is |
|---|---|
| Waited | From the job entering GitHub's queue to the runner taking it |
| Ran | From the runner taking the job to its end |
| CPU | The job's mean in cores, and its highest measurement |
| RAM | The job's highest memory, without the page cache the kernel can drop (as `docker stats` counts it) |
| Ran out of memory | The kernel killed a process of the job for lack of memory (`oom_kill` in the container's `memory.events`) |

A class with `runner.docker` counts the job's Docker daemon with the runner, as its `memoryMB`
covers both. A job shorter than 15 seconds has no measurement; it counts for wait and duration
only.

The page shows two numbers for each: the median and the 90th percentile (RAM: the 95th
percentile and the highest).

## How the suggestion is made

A class gets a suggestion once 10 of its jobs were measured on the node.

**Memory:** the 95th percentile with a quarter on top, but at least the highest job seen,
rounded up to 256 MB. After a job ran out of memory, at least a quarter more than now. A change
smaller than 256 MB or a tenth stays out: the value then reads "fits as reserved".

**Weight:** the weight decides how many runners share the node, not how fast a job runs.

- With `burst`, a runner may use idle cores beyond its weight, so the weight follows what the
  jobs use on the mean (the 90th percentile of their means).
- Without `burst`, the weight is also the runner's CPU limit, so it follows the jobs' peaks.
- A class whose runners already run at their CPU limit keeps its weight: the jobs might want
  more. `burst` lets them use idle cores.

Lower values let more jobs run at the same time; a value that is too low lets jobs slow each
other down. Look at the jobs that ran out of memory first, and lower memory in steps.

## What the node keeps

The jobs are kept in `/var/lib/arsch/jobs.jsonl` (the node's state volume): at most 2000 jobs
and none older than 30 days, below a megabyte. A node without that directory keeps them in
memory until it restarts. Each line holds the class, repository, job name and run, times,
result and the measured values; nothing else of the job.
