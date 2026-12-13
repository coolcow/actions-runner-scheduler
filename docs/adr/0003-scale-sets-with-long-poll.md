# Jobs arrive through runner scale sets, not webhooks

A node, or the coordinator, holds one runner scale set per class, keeps a long-poll session with GitHub for each, and tells GitHub with every poll how many jobs it can take right now. A job reaches the node within about a second, and nothing needs an open port. A webhook would only say that a job exists. It cannot hand a job to exactly one node, and it needs a reachable, signed endpoint.

## Consequences

The scheduler depends on `github.com/actions/scaleset`, a public preview whose interfaces may still change.
