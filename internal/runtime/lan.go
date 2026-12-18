package runtime

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/coolcow/arsch/internal/config"
)

// A runner of a class without LAN ("lan": false in runner.hardening, docs/configuration.md#internet-only)
// lives in a network namespace that a holder container keeps: the scheduler's own image, idle,
// without capabilities. A one-shot helper with NET_ADMIN sets routes there that refuse the LAN
// (internal/lanblock) and checks them, then the runner and its Docker daemon start in that
// namespace without NET_ADMIN, so no job can lift the block. The routes last as long as the
// namespace: every runner gets them anew, nothing on the node has to be restored after a restart.

// InternetNetwork is the network of the holders of classes without LAN that use no cache of the
// node: user-defined, so Docker's DNS answers there from the node (a resolver in the LAN works).
const InternetNetwork = "arsch-internet"

// HolderName is the name of the container that holds a runner's network namespace.
func HolderName(runner string) string { return runner + "-net" }

// holderNetwork is the Docker network a runner of the class without LAN is on, and the name of
// the scheduler there when it serves a cache on it (empty otherwise).
func (d Docker) holderNetwork(class config.Class) (network, scheduler string) {
	switch {
	case d.usesCache(class):
		return d.Cache.Network, d.Cache.Network
	case class.Runner.Docker != nil && d.Mirror != nil:
		return d.Mirror.Network, d.Mirror.Network
	}
	return InternetNetwork, ""
}

// HolderArgs are the `docker run` arguments of the holder of a runner's network namespace. It
// carries DaemonLabel, so it goes with the runner like its Docker daemon (RemoveOrphanDaemons,
// RemoveLeftovers) and counts with its class. IPv6 is switched off where the kernel has it, for
// the interfaces there are and any made later: the routes cover IPv4 (the helper refuses a
// namespace with an IPv6 address left, link-local fe80:: included).
func HolderArgs(image, network, runner string, ipv6 bool) []string {
	args := []string{"run", "-d", "--rm", "--name", HolderName(runner),
		"--label", DaemonLabel + "=" + runner,
		"--network", network}
	if ipv6 {
		args = append(args, "--sysctl", "net.ipv6.conf.all.disable_ipv6=1",
			"--sysctl", "net.ipv6.conf.default.disable_ipv6=1")
	}
	return append(args, "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only",
		"--pids-limit", "32", "--memory", "64m", "--memory-swap", "64m",
		"--entrypoint", Binary, image, "-hold")
}

// KernelIPv6 says whether the kernel has IPv6 (a node booted with ipv6.disable=1 has not, and
// Docker then refuses the sysctl that switches it off). Tests change it.
var KernelIPv6 = func() bool {
	_, err := os.Stat("/proc/sys/net/ipv6")
	return err == nil
}

// BlockArgs are the `docker run` arguments of the helper that keeps the holder's namespace out of
// the LAN: NET_ADMIN only, only in that namespace, gone when it is done.
func BlockArgs(image, runner string, allow []string) []string {
	args := []string{"run", "--rm", "--network", "container:" + HolderName(runner),
		"--cap-drop", "ALL", "--cap-add", "NET_ADMIN", "--security-opt", "no-new-privileges", "--read-only",
		"--entrypoint", Binary, image, "-block-lan"}
	if len(allow) > 0 {
		args = append(args, "-lan-allow", strings.Join(allow, ","))
	}
	return args
}

// selfImage is the image of the scheduler's own container, which brings the holder's and the
// helper's binary.
func (d Docker) selfImage(ctx context.Context) (string, error) {
	if d.SelfImage != "" {
		return d.SelfImage, nil
	}
	s, err := d.FindSelf(ctx)
	if err != nil {
		return "", fmt.Errorf("a class without LAN needs the scheduler in a container: %w", err)
	}
	return s.Image, nil
}

// ensureNetwork creates a Docker network of the scheduler's when it is missing.
func (d Docker) ensureNetwork(ctx context.Context, name string) error {
	if _, err := d.output(ctx, listTimeout, "network", "inspect", name); err == nil {
		return nil
	}
	cmd, cancel := d.command(ctx, listTimeout, "network", "create", "--label", "arsch.network="+name, name)
	defer cancel()
	if out, err := cmd.CombinedOutput(); err != nil && !strings.Contains(string(out), "already exists") {
		return fmt.Errorf("docker network create %s: %w: %s", name, err, lastLines(out, 2))
	}
	return nil
}

// startHolder starts the holder of a runner's namespace and keeps that namespace out of the LAN.
// It fails closed: without the routes in place and checked, the runner does not start.
func (d Docker) startHolder(ctx context.Context, class config.Class, runner string) error {
	image, err := d.selfImage(ctx)
	if err != nil {
		return err
	}
	network, scheduler := d.holderNetwork(class)
	if scheduler == "" {
		if err := d.ensureNetwork(ctx, network); err != nil {
			return err
		}
	}
	cmd, cancel := d.command(ctx, 0, HolderArgs(image, network, runner, KernelIPv6())...)
	out, err := cmd.CombinedOutput()
	cancel()
	if err != nil {
		return fmt.Errorf("docker run %s: %w: %s", HolderName(runner), err, lastLines(out, 4))
	}
	var allow []string
	if scheduler != "" {
		allow = append(allow, scheduler)
	}
	if class.Runner.Hardening != nil {
		allow = append(allow, class.Runner.Hardening.LANAllow...)
	}
	cmd, cancel = d.command(ctx, removeTimeout, BlockArgs(image, runner, allow)...)
	out, err = cmd.CombinedOutput()
	cancel()
	if err != nil {
		return fmt.Errorf("keeping %s out of the LAN: %w: %s", runner, err, lastLines(out, 4))
	}
	return nil
}
