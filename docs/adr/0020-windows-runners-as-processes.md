# Windows runners as processes in job objects

Some jobs need Windows: tests in Edge, a Windows build. A Windows node starts the official runner as a process in a fresh copy per job, in a job object that caps memory and CPU and holds the job's processes, and deletes the copy when the runner ends. A job then has the rights of the node's user and sees the machine, so such a class counts as host access (ADR 0012) and never runs a public repository's jobs (ADR 0015), not even with `allowPublicRepository`. The Docker parts of a node (Actions cache, disk guard, external load) stay off there for now; updates replace `arsch.exe` from the release instead of an image (docs/updates.md "Windows nodes"). The job objects and the measurements use the Windows API through the standard library's `syscall`, so no dependency is added (ADR 0005).

## Considered Options

- **Windows containers:** images of several gigabytes, the host's Windows version must match the image's, and many actions do not run in them.
- **A throw-away VM per job (Hyper-V):** real isolation, but minutes per start and an image to keep up to date. It can come later behind the same runtime interface.
- **The runner installed by hand as a service:** no code, but no priorities or budget, not ephemeral, and what jobs leave stays.
