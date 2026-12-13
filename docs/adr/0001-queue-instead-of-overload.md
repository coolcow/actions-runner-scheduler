# Jobs wait at GitHub instead of overloading a node

A node starts a runner only when its CPU weight and memory fit into the node's budget, and lets every other job wait in GitHub's queue. A job that waits there does not count against its `timeout-minutes`, while a job that starves next to others on an overloaded node does, and then fails in ways nobody can explain. So the scheduler never oversubscribes, even though a full node then sometimes leaves some CPU idle.

## Considered Options

- **A fixed number of runners per repository:** it either overbooks the node or leaves it idle while another queue grows.
- **CPU shares and pause scripts per runner:** they cannot see the jobs of other repositories.
