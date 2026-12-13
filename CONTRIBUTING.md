# Contributing

Issues and pull requests are welcome. For anything larger than a fix, an issue first saves both
sides work: the project stays small on purpose.

## What a change needs

- **Go only.** The scheduler uses the standard library plus `github.com/actions/scaleset`; the
  MCP example (`examples/mcp`, a module of its own) uses the standard library alone. Please
  discuss a new dependency in an issue first.
- **The planner stays a pure function.** `internal/plan` turns a machine's state into the
  runners to start, without GitHub, Docker or a clock of its own. A change to a scheduling rule
  comes with a test there and keeps the simulated days (`sim_test.go`) green.
- **Never stop a running job.** Shutdown, restart, update, overrides and planning leave busy
  runners alone.
- **Secrets stay out of argument lists and out of Git.** Tokens and the just-in-time runner
  configuration reach a process through its environment or standard input.
- **The REST API only grows.** `internal/api/openapi.json` is the contract: a new operation or
  field goes into the document and the code together, and the tests fail when they disagree.
  The answers recorded for the MCP example are rewritten with `go test ./internal/api -update`;
  the tests in `examples/mcp` then show what the example must follow.
- **No internal details.** Examples use `example-org/…` and neutral machine names such as
  `build-1`; no names of real machines, networks, people or private projects, in code, tests,
  docs or commit messages.
- **English everywhere,** and commit messages follow
  [Conventional Commits](https://www.conventionalcommits.org/). A change that users must react
  to gets a line in [CHANGELOG.md](CHANGELOG.md).

## Before a pull request

```bash
scripts/check.sh                            # gofmt, go mod tidy, go vet, staticcheck, go test -race, example configs
git config core.hooksPath .githooks         # once per clone: the same before every commit
```

CI runs the same command, plus govulncheck (`scripts/check.sh vuln`) and a build of the three
images with a test that the overview's demo, its REST API and the MCP
server answer each other. To look at a change of the page: `go run . -view examples/view.json
-demo`.

## How a change goes

An issue first for anything larger than a fix; `.out-of-scope/` lists what was decided against,
with the reasons. Use the words of [GLOSSARY.md](GLOSSARY.md), and read the decisions in
[docs/adr/](docs/adr/) of the area you touch. A pull request follows the template, keeps to one
change and is squash-merged with a Conventional Commit title once CI is green. Working with an AI
assistant: [CLAUDE.md](CLAUDE.md) holds the same rules and the agent skills this repository is
set up for.

## Security

Please do not open an issue for a vulnerability: [SECURITY.md](SECURITY.md) says how to report
one.
