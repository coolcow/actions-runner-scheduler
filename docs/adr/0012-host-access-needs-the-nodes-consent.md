# Classes with host access need the node's own consent

A class with volumes, devices or extra `docker run` flags can get root on its node, for example through the Docker socket. The coordinator's configuration can define such classes, but a node runs them only if its local `host.json` says `"hostAccess": true`. Otherwise anyone who may change the shared configuration could take over every node, and a node owner keeps the last word over their machine.
