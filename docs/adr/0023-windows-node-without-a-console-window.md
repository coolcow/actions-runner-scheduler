# A Windows node without a console window

A Windows node ran in a console window of its own: its log scrolled by there, and closing the window, easy to do by accident, stopped the node. A node started from Explorer, its Startup file or an update now starts itself again without a console and shows an icon in the notification area (tooltip with what it does, menu to open the status page or the log file, and Quit after a question), writes its log to a file of at most 10 MB, and serves a small status page on the machine itself (`127.0.0.1:8095` without `statusAddr`). Started from a terminal it logs there as before. The icon uses the Win32 API through the standard library's `syscall`, as the job objects do (ADR 0020), so no dependency is added (ADR 0005); an icon needs no signed program. The page lives in the node, not in the overview, so it works without one and shows the log, which the overview never sees.

## Considered Options

- **Keep the console window and grey out its close button:** with Windows Terminal as the console host, a program cannot reach the window, and the log stays hard to read.
- **A separate tray program as a client of the REST API:** a second program to install and update, and it would need a token of its own.
- **A GUI build (`-H windowsgui`):** `install`, `uninstall` and `-check` would lose their console.
