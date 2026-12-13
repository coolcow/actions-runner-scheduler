# The coordinator is a process of its own

The coordinator holds the App key, every node configuration and the job dispatch. It runs as its own process and container beside the overview, usually on the same host. The overview, which every browser talks to, holds neither the key nor the configurations; it forwards the nodes' and the settings' requests. A flaw in the page then does not hand out the key, and the coordinator can be restarted, moved or left out on its own.
