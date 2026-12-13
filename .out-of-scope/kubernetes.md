# Kubernetes and cloud autoscaling

The scheduler does not run on Kubernetes and does not create or destroy nodes.

## Why this is out of scope

It is for the nodes you already have: one to a handful of Docker hosts, often doing other work as well, behind NAT, or only there at night. On those it decides which job gets room first. A cluster would bring a control plane to a problem that has a few machines, and creating nodes is what autoscalers such as Actions Runner Controller already do well (docs/adr/0002-one-scheduler-per-node-on-docker.md).

If you already run Kubernetes, Actions Runner Controller fits better. If you want priorities across repositories on fixed hosts, this project does.

## Prior requests

None yet.
