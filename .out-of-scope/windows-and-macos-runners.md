# Windows and macOS runners

The scheduler runs Linux runners in Docker containers only.

## Why this is out of scope

Every rule depends on starting an isolated, limited runner per job: `docker run` with `--cpus`, `--memory` and a process limit, which the scheduler counts against the node's budget and removes afterwards. Windows and macOS have no equivalent that works the same on ordinary hosts. A Windows machine can still be a node through WSL2, with Linux runners (see `examples/laptop-host.json`).

## Prior requests

None yet.
