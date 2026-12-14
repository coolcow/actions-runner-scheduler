package runtime

import "fmt"

// Mirror is how the Docker daemons of the jobs (runner.docker) reach the node's image cache.
// A daemon that joins the Actions cache's network (CacheNetwork) finds the mirror there; any
// other joins the mirror's own network, so classes without actionsCache do not reach the
// Actions cache.
type Mirror struct {
	Network string
}

// MirrorNetwork is the Docker network of the image cache, and the scheduler's name on it.
const MirrorNetwork = "arsch-images"

// MirrorPort is where the scheduler answers the daemons as a registry mirror.
const MirrorPort = 8097

// DefaultMirror is the network the scheduler sets up for the image cache.
var DefaultMirror = Mirror{Network: MirrorNetwork}

// MirrorURL is the mirror's address for a daemon on network: the scheduler's name there, which
// no job can take over, not its address, which may go to another container when the scheduler
// restarts.
func MirrorURL(network string) string { return fmt.Sprintf("http://%s:%d", network, MirrorPort) }

// WithMirror turns the `docker run` arguments of a job's Docker daemon (DaemonArgs) on network
// into those of a daemon that pulls Docker Hub's images through the node's image cache. A pull
// the mirror cannot serve goes to Docker Hub, so the job never depends on it.
func WithMirror(args []string, network string) []string {
	return append(args, "--registry-mirror="+MirrorURL(network))
}
