package runtime

import (
	"context"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"

	"github.com/coolcow/arsch/internal/config"
)

// Cache is how the runners of classes with actionsCache reach the node's Actions cache
// (docs/actions-cache.md): a Docker network of their own, on which the scheduler answers at URL.
type Cache struct {
	Network string
	URL     string
}

// CacheNetwork is the Docker network of the cache, and the scheduler's name on it.
const CacheNetwork = "arsch-cache"

// CachePort is where the scheduler answers the runners on that network.
const CachePort = 8096

// DefaultCache is the network and address the scheduler sets up.
var DefaultCache = Cache{Network: CacheNetwork, URL: fmt.Sprintf("http://%s:%d/", CacheNetwork, CachePort)}

// resultsURLPatch is the runner patch that keeps ACTIONS_RESULTS_URL: the runner sets that
// variable from the job on every job, which would send the cache back to GitHub. The patch
// renames the variable the runner writes to ACTIONS_RESULTS_ORL (same length, UTF-16 in the
// binary), so the address the scheduler gives the container stays. The same patch as in
// falcondev-oss/github-actions-cache-server (MIT).
func resultsURLPatch() string {
	utf16 := func(s string) string {
		var b strings.Builder
		for _, c := range []byte(s) {
			fmt.Fprintf(&b, `\x%02X\x00`, c)
		}
		return b.String()
	}
	return "s/" + utf16("ACTIONS_RESULTS_URL") + "/" + utf16("ACTIONS_RESULTS_ORL") + "/g"
}

// cacheScript patches the runner next to the command ($0) and starts it. A runner it cannot
// patch still runs: its job then uses GitHub's cache, and the container log says why.
func cacheScript() string {
	return `f="$(dirname "$0")/bin/Runner.Worker.dll"; ` +
		`if [ -w "$f" ] && sed -i '` + resultsURLPatch() + `' "$f"; then :; ` +
		`else echo "arsch: $f not patched, this job uses GitHub's Actions cache" >&2; fi; ` +
		`exec "$0" "$@"`
}

// hasNetwork says whether the class picks its own network.
func hasNetwork(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		return a == "--network" || a == "--net" || strings.HasPrefix(a, "--network=") || strings.HasPrefix(a, "--net=")
	})
}

// WithCache turns the `docker run` arguments of a runner (RunArgs) into those of a runner that
// uses the node's Actions cache: on the cache's network, with ACTIONS_RESULTS_URL pointing
// there, and started through the patch. A class that picks its own network could not reach the
// cache, so it stays as it is and uses GitHub's. A class with its own Docker daemon (runner.docker)
// shares the daemon's network, so the daemon joins the cache's network instead (DaemonArgs).
func WithCache(args []string, class config.Class, c Cache) []string {
	cmd := class.Runner.Command
	tail := 3 + len(cmd) - 1 // --entrypoint cmd[0] image cmd[1:]...
	if len(cmd) == 0 || len(args) < tail || args[len(args)-tail] != "--entrypoint" || hasNetwork(class.Runner.ExtraArgs) {
		return args
	}
	out := slices.Clone(args[:len(args)-tail])
	if class.Runner.Docker == nil && !class.Runner.BlocksLAN() {
		// A runner without LAN is on the cache's network through its namespace's holder.
		out = append(out, "--network", c.Network)
	}
	out = append(out, "-e", "ACTIONS_RESULTS_URL="+c.URL,
		"--entrypoint", "/bin/sh", class.Runner.Image, "-c", cacheScript())
	return append(out, cmd...)
}

// withCache applies WithCache when the node has a cache and the class asks for it.
func (d Docker) withCache(args []string, class config.Class) []string {
	if d.Cache == nil || !class.ActionsCache {
		return args
	}
	return WithCache(args, class, *d.Cache)
}

// usesCache says whether a runner of the class is started on the cache's network.
func (d Docker) usesCache(class config.Class) bool {
	return d.Cache != nil && class.ActionsCache && !hasNetwork(class.Runner.ExtraArgs)
}

// CacheNet is where the scheduler answers the runners on the cache's network.
type CacheNet struct {
	// IP is the scheduler's own address there, the only one the cache listens on.
	IP string
	// Subnet holds the runners; Gateway is the node itself, the way Docker brings a published
	// port in. Both empty when Docker does not say.
	Subnet  *net.IPNet
	Gateway net.IP
}

// FromRunner says whether a call came from a container on the cache's network, not from the
// node through a published port.
func (n CacheNet) FromRunner(remote net.IP) bool {
	if n.Subnet == nil || n.Gateway == nil {
		return true
	}
	return n.Subnet.Contains(remote) && !remote.Equal(n.Gateway)
}

// SetUpCache creates the cache's network when it is missing and puts the scheduler's own
// container on it under the network's name, so the runners on it reach the scheduler. It
// returns the scheduler's address on that network, the only one the cache listens on, and the
// network's subnet and gateway.
func (d Docker) SetUpCache(ctx context.Context, c Cache) (CacheNet, error) {
	if _, err := d.output(ctx, listTimeout, "network", "inspect", c.Network); err != nil {
		cmd, cancel := d.command(ctx, listTimeout, "network", "create", "--label", "arsch.cache=network", c.Network)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil && !strings.Contains(string(out), "already exists") {
			return CacheNet{}, fmt.Errorf("docker network create %s: %w: %s", c.Network, err, lastLines(out, 2))
		}
	}
	self, err := os.Hostname()
	if err != nil {
		return CacheNet{}, err
	}
	cmd, cancel := d.command(ctx, listTimeout, "network", "connect", "--alias", c.Network, c.Network, self)
	out, err := cmd.CombinedOutput()
	cancel()
	if err != nil && !strings.Contains(string(out), "already exists") {
		return CacheNet{}, fmt.Errorf("docker network connect %s (is the scheduler running in a container?): %w: %s", c.Network, err, lastLines(out, 2))
	}
	ip, err := d.output(ctx, listTimeout, "inspect", "--type", "container", "--format",
		`{{with index .NetworkSettings.Networks "`+c.Network+`"}}{{.IPAddress}}{{end}}`, self)
	if err != nil {
		return CacheNet{}, fmt.Errorf("docker inspect %s: %w", self, err)
	}
	addr := strings.TrimSpace(string(ip))
	if net.ParseIP(addr) == nil {
		return CacheNet{}, fmt.Errorf("no address of this container on %s (%q)", c.Network, addr)
	}
	n := CacheNet{IP: addr}
	// The first subnet that holds the address, with its gateway.
	cfg, err := d.output(ctx, listTimeout, "network", "inspect", "--format",
		`{{range .IPAM.Config}}{{.Subnet}} {{.Gateway}};{{end}}`, c.Network)
	if err != nil {
		return CacheNet{}, fmt.Errorf("docker network inspect %s: %w", c.Network, err)
	}
	for _, line := range strings.Split(string(cfg), ";") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		_, sub, err := net.ParseCIDR(f[0])
		gw := net.ParseIP(f[1])
		if err == nil && gw != nil && sub.Contains(net.ParseIP(addr)) {
			n.Subnet, n.Gateway = sub, gw
			break
		}
	}
	return n, nil
}
