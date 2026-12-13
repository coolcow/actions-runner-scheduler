# The planner is a pure function

`internal/plan` gets a node's state (budget, waiting jobs, running runners, overrides, the time) and returns the runners to start and why each class waits. It calls no GitHub, no Docker and no clock of its own. Every scheduling rule (priority, reservation, aging, exclusive classes) is tested there, and a simulation of whole days guards the rules together. The rules are the riskiest part of the project, and this keeps them testable without mocks.
