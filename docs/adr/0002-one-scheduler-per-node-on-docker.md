# One scheduler per node, on plain Docker

Each node runs its own scheduler, which starts runners through the Docker CLI. There is no cluster, no Kubernetes and no inbound connection. The target is one to a handful of nodes that also do other work, sit behind NAT or come and go, like a workstation at night, so a cluster would cost more than the problem. A node keeps working when everything else is away.

Later, ADR 0013 moved the choice of jobs to the coordinator for nodes that use it; such a node still starts the runners and keeps its budget, but no longer decides which jobs it takes.

## Considered Options

- **Actions Runner Controller on Kubernetes:** it needs a cluster, and it scales each scale set on its own, without priorities between them.
- **The Docker Engine API through a client library:** that would be a dependency (ADR 0005). The CLI is on every Docker host.
