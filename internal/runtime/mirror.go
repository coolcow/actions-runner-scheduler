package runtime

import "fmt"

// Mirror is how the Docker daemons of the jobs (runner.docker) reach the node's image cache: on
// the cache's Docker network (CacheNetwork), where the scheduler answers at URL.
type Mirror struct {
	Network string
	URL     string
}

// MirrorPort is where the scheduler answers the daemons as a registry mirror.
const MirrorPort = 8097

// DefaultMirror is the network and address the scheduler sets up. The address is the
// scheduler's name on that network, which no job can take over, not its address there, which
// may go to another container when the scheduler restarts.
var DefaultMirror = Mirror{Network: CacheNetwork, URL: fmt.Sprintf("http://%s:%d", CacheNetwork, MirrorPort)}

// WithMirror turns the `docker run` arguments of a job's Docker daemon (DaemonArgs) into those
// of a daemon that pulls Docker Hub's images through the node's image cache. A pull the mirror
// cannot serve goes to Docker Hub, so the job never depends on it.
func WithMirror(args []string, m Mirror) []string {
	return append(args, "--registry-mirror="+m.URL)
}
