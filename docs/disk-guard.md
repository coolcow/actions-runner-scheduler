# Disk guard

Jobs leave things on a node's disk: images they pulled or built, build cache, stopped
containers. A full disk stops the node: Docker can no longer start runners, and everything else
on that disk fails too ([T19](threat-model.md#t19-a-full-disk)).

Every node watches its disk. Once a minute the scheduler reads the free space of the disk that
holds Docker's data. When less than `minFree` is free, it cleans up in steps and stops as soon
as `targetFree` is free again. It is on by default; a node needs no cron job for it.

## The steps

| Step | What goes |
|---|---|
| 1. Leftovers | stopped containers of runners and of their Docker daemons (older than an hour), dangling images, build cache nobody used for a day |
| 2. Build cache | all build cache that no running build uses |
| 3. Unused images | images no container uses, running or stopped, the oldest first, one at a time |
| 4. Caches | the node's [image cache](configuration.md#image-cache), the layers pulled longest ago first (Docker Hub still has them), then its [Actions cache](actions-cache.md), the archives restored longest ago first |

After every step, and after every image, the guard measures again. It goes no further than it
must: a disk that is back above `targetFree` after the leftovers keeps its images and its cache.

Never touched:

- running jobs and their containers, and every container the scheduler did not start;
- volumes;
- an image that a container uses (Docker refuses it, the guard does not force it);
- the images of the node's classes (`runner.image`, and the image of `runner.docker`), so an
  image built on the node (`my-runner:local`) is never lost;
- the images in `keepImages`. Images you build on the node and never push cannot be pulled
  again: keep them with a pattern such as `"*:local"` if no class names them.

Removing an image costs at most a download: the next job that needs it pulls it again.

When a cleanup cannot reach `targetFree`, something else fills the disk (logs, volumes, files
outside Docker). The guard says so in its log and on the page and tries again after ten
minutes, or at once when the disk fills further.

## Settings

Nothing to set for the defaults. To change them, in the node's `host.json`:

```json
{
  "name": "build-1",
  "diskGuard": { "minFree": "30GB", "targetFree": "60GB", "keepImages": ["ghcr.io/example-org/big-toolchain"] },
  "classes": [ ... ]
}
```

| Field of `diskGuard` | Meaning |
|---|---|
| `minFree` | a cleanup starts when less is free: a size (`"30GB"`, `"500MB"`, `"1TB"`) or a share of the disk (`"10%"`); default `"10%"` |
| `targetFree` | a cleanup stops when this is free, at least `minFree`; default `"20%"` |
| `keepImages` | images the guard never removes, on top of the classes' images: a repository without tag (`"ghcr.io/example-org/big-toolchain"`), or a pattern on repository:tag where `*` stands for any text (`"*:local"` keeps every image tagged `local`, such as images you build on the node yourself) |
| `path` | where the free space is measured, in the scheduler's container; default `/var/lib/arsch` |
| `off` | `true` switches the guard off |

`diskGuard` belongs to the node: with the coordinator it stays in the node's own `host.json`.
`-check` prints the thresholds and the free space now.

### Where it measures

The scheduler cannot see the node's disks, only its own container. `/var/lib/arsch` is the
`state` volume of `compose.yml`, and Docker keeps its volumes with its other data, so the free
space there is the free space of Docker's disk. Even without that volume the path lies in the
container's own layer, which is on the same disk.

Point `path` elsewhere only when Docker keeps volumes on another disk than images and
containers (`data-root` differs from where the volumes live): mount a directory of the disk of
`data-root` into the scheduler's container, read-only, and name it in `path`.

## Switched off

With `"diskGuard": { "off": true }` the node cleans up nothing by itself and says so in its log
at every start. Then use the daily cleanup script
[`docker-cleanup.sh`](../examples/deploy/maintenance/docker-cleanup.sh) from cron, as before.

## What you see

- **Page:** a node card warns "Disk low" while less than `minFree` is free, and the dashboard's
  "Needs attention" lists it. The node's page has a card with the free space, the cleanups since
  the start and the steps of the last one.
- **REST API:** `disk` in the node's state, with `lastCleanup` and its steps
  ([api.md](api.md)).
- **Metrics:** `runner_scheduler_disk_free_bytes`, `_total_bytes`, `_min_free_bytes`,
  `_target_free_bytes`, `_cleanups`, `_freed_bytes`. The example alert
  `RunnerSchedulerDiskLow` fires when a disk stays below `minFree` for 15 minutes.
