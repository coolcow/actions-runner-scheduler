# A webhook mode (`workflow_job` events)

Jobs do not reach the scheduler through webhooks, and there will be no webhook mode beside the scale set session.

## Why this is out of scope

The scale set session is a long poll that already delivers a job within about a second, and it is the only way GitHub hands a job to exactly one node: the node acquires the job there and reports, with every poll, how many jobs it can take. A webhook only says that a job exists. Every node that received the event would start a runner for it, and the endpoint would need to be reachable from GitHub past any login, with a signature secret (docs/adr/0003-scale-sets-with-long-poll.md).

## Prior requests

None yet.
