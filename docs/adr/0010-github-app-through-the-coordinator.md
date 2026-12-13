# Nodes sign in to GitHub as an App, through the coordinator

In the recommended setup a node holds no GitHub credential: the coordinator keeps the GitHub App's key and gives each node installation tokens that last an hour, for only the repositories and permissions the node needs, in exchange for its node token. A personal access token per node still works, but every node then holds a long-lived credential to all its repositories. The cost is that new runners need the coordinator about once an hour.
