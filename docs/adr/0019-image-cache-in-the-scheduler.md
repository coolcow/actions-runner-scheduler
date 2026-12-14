# The image cache is a pull-only Docker Hub mirror in the scheduler

Every job with `runner.docker` starts with an empty Docker daemon (ADR 0016), so it pulls every
image again: slow, and anonymous pulls soon hit Docker Hub's limit for the node. The scheduler
now answers the registry API for pulls on a Docker network of its own, `arsch-images`, and on
`arsch-cache`, where it already answers the Actions cache (ADR 0017), and starts each job's
daemon on one of them with `--registry-mirror` pointing there by the scheduler's name. Classes
without `actionsCache` get `arsch-images`, so the image cache does not bring them to the Actions
cache. It mirrors Docker Hub only, because a daemon's mirror
covers nothing else. It pulls anonymously and never forwards a job's credentials, so it holds
only public images and one job cannot read another's private image through it. Content is kept
as plain files named by digest, with a JSON index, a fixed size, a free-space floor and an age
limit, as the Actions cache. Tags are resolved with `HEAD` on every pull: Docker Hub does not
count those, a moved tag is seen at once, and only new content counts as a pull. A pull the
mirror cannot serve goes to Docker Hub, so the cache never breaks a job.

## Considered Options

- **Docker's `registry` image in proxy mode** next to each node: dropped. One more container with
  its own configuration, it has no size limit (only a TTL), and it pulls with one configured
  account, which would share that account's private images with every job.
- **Forwarding the job's credentials** to cache private images too: dropped. A layer kept for one
  job would be served to any other job that knows its digest.
- **Mirroring other registries** (`ghcr.io`, `quay.io`): not possible through `registry-mirrors`,
  which covers Docker Hub only; it would need each job to name the mirror in its image names.
- **A shared image store** mounted into every daemon: dropped. Docker's storage is not safe to
  share between daemons, and a job could change what the next one runs.
- **The address of the scheduler** on the network instead of its name: dropped. After a restart
  of the scheduler the address may go to a job's container, which could then answer as the
  mirror; the name stays with the scheduler.
