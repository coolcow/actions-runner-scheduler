# Go with the standard library and one dependency

The scheduler, the overview and the coordinator use the Go standard library and `github.com/actions/scaleset`, and nothing else. They run with root-equivalent rights on the nodes (the Docker socket), so every dependency would be part of what an attacker could replace. A small binary is also easy to check and to update. Login, metrics, YAML and a Docker client are therefore done without libraries, or left to other tools (ADR 0008).
