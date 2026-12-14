# The scheduler guards the disk of Docker's data itself

A node used to rely on a daily cron job and on Docker's `builder.gc` to keep its disk from
filling. Both act on a clock or a target, not on the disk: a few large image builds between two
runs filled it anyway. The scheduler now measures the free space every minute and, below a
threshold, cleans up in steps until a target is free (docs/disk-guard.md). It is on by default.

It measures through its own `state` volume, which lies on Docker's disk, so `compose.yml` needs
no new mount. It cleans up through the Docker CLI it already uses, never with force, and keeps
the images of the node's classes, so a locally built runner image survives.

## Considered Options

- **Keep the cron job:** dropped as the default. It removes on a schedule, even when the disk is
  nearly empty, and does nothing when the disk fills between two runs. It stays as an example
  for nodes that switch the guard off.
- **A helper container that mounts Docker's data directory** to measure it: dropped. One more
  `docker run` a minute, and it fails when the disk is full, exactly when it is needed.
- **`docker image prune -a` with an age filter:** dropped. It removes an image built on the node
  that no container uses at the moment, and the class then cannot start until someone builds it
  again. The guard lists images and removes them one by one, oldest first, and stops at the
  target.
- **Refuse new runners while the disk is low:** not now. It would be a planner rule; the
  cleanup usually frees the room within a minute.
