## What and why

<!-- The change in a few sentences, and the issue it closes (Closes #…). -->

## How it was checked

<!-- `scripts/check.sh` is green. What else: a test of the rule you changed, the demo page
(`go run . -view examples/view.json -demo`), a run on a real node. -->

## Risk

<!-- What breaks if this is wrong, and can it be undone with the next version? Does a node or
the overview need a new configuration (then a line in CHANGELOG.md)? -->

- [ ] `scripts/check.sh` is green
- [ ] Tests for a changed rule; the simulation (`sim_test.go`) is still green
- [ ] `CHANGELOG.md` has a line if users have to act
- [ ] No internal details (real machine names, networks, URLs, people) and no secrets
