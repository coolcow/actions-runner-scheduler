# Pull requests opened by the Claude app

A pull request from an agent is opened by the Claude GitHub app (`claude[bot]`), not by the
owner's account, so the owner can review and approve it. The workflow is
`.github/workflows/claude.yml`: it starts only on a comment of the repository owner that mentions
`@claude`, and it may run `gh pr create` and `gh pr view`.

1. Push the change to a branch of this repository (never a fork), with `scripts/check.sh` green.
2. As the owner, comment on the issue "Claude: open pull requests" (or on the change's issue):

   ```text
   @claude open a pull request from branch `<branch>` into `main`. Title: `<conventional title>`.
   Use exactly this body, nothing added:

   <body, following .github/pull_request_template.md>
   ```

3. The app answers in a comment with the link. Check that the pull request's head is
   `<branch>`, that its diff is only your change and that CI is green; then the owner approves
   and squash merges it.

Claude changes no code in this run: if it pushes commits or opens a pull request from another
branch, close that pull request and ask again.
