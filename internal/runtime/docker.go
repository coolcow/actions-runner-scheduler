// Package runtime starts and removes runner containers with the Docker CLI of the host, the same
// way a person would (no Docker SDK, no extra dependency).
package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coolcow/arsch/internal/config"
)

// Label marks every container the scheduler starts; the value is the class name.
const Label = "arsch.class"

// legacyLabels marked the containers of versions before the renames; they are still adopted, so
// an upgrade leaves their busy runners alone.
var legacyLabels = []string{"actions-runner-scheduler.class", "self-hosted-runner-scheduler.class", "runner-manager.class"}

// DaemonLabel marks the Docker daemon container of a runner of a class with runner.docker, and
// the holder of the network namespace of a runner without LAN (lan.go); the value is the runner's
// name. Such a container is no runner: Running leaves it out, and it goes with its runner.
const DaemonLabel = "arsch.docker-of"

// DockerHost is where a job finds its own Docker daemon: the runner shares the daemon container's
// network, and the daemon listens there on the loopback address only.
const DockerHost = "tcp://127.0.0.1:2375"

// DaemonReady is how long a start waits for the Docker daemon of a runner to answer.
var DaemonReady = 90 * time.Second

// labels are all labels a container of the scheduler can carry, the current one first.
func labels() []string { return append([]string{Label}, legacyLabels...) }

// PidsLimit is the default limit of processes and threads in a runner container, so a job that
// forks without end cannot take the whole host with it. A class changes it with
// `"extraArgs": ["--pids-limit", "N"]` (-1 = no limit): the last flag wins.
const PidsLimit = 8192

// Time limits of the Docker CLI calls: a Docker daemon that hangs must not hang the scheduler.
// Starting a runner has no limit of its own (it may pull an image); the caller's context bounds it.
const (
	listTimeout   = 30 * time.Second
	removeTimeout = time.Minute
	statsTimeout  = 30 * time.Second
	execTimeout   = 10 * time.Second
)

// Docker runs the docker CLI. Binary defaults to "docker"; tests point it at a fake.
type Docker struct {
	Binary string
	// Cache, when set, is the node's Actions cache, which the runners of classes with
	// actionsCache use (WithCache).
	Cache *Cache
	// Mirror, when set, is the node's image cache, which the Docker daemons of classes with
	// runner.docker pull Docker Hub's images through (WithMirror).
	Mirror *Mirror
	// SelfImage is the scheduler's own image, for the holder of the network namespace of a
	// runner without LAN (lan.go); empty: the image of the container the scheduler runs in.
	SelfImage string
}

func (d Docker) bin() string {
	if d.Binary == "" {
		return "docker"
	}
	return d.Binary
}

// command prepares a docker call that ends after limit at the latest (0 = only ctx bounds it).
// The returned function releases the timer; call it when the command is done.
func (d Docker) command(ctx context.Context, limit time.Duration, args ...string) (*exec.Cmd, context.CancelFunc) {
	cancel := context.CancelFunc(func() {})
	if limit > 0 {
		ctx, cancel = context.WithTimeout(ctx, limit)
	}
	cmd := exec.CommandContext(ctx, d.bin(), args...)
	// A killed CLI whose child still holds the output pipe would block Wait forever.
	cmd.WaitDelay = 5 * time.Second
	return cmd, cancel
}

// output runs a docker call with a time limit and returns its standard output.
func (d Docker) output(ctx context.Context, limit time.Duration, args ...string) ([]byte, error) {
	cmd, cancel := d.command(ctx, limit, args...)
	defer cancel()
	return cmd.Output()
}

// RunArgs builds the `docker run` arguments of one runner container. The JIT configuration goes
// in through the environment of the docker process (`-e NAME` without a value), never into the
// argument list, where `ps` would show it.
func RunArgs(class config.Class, name string) []string {
	return append([]string{"run", "-d"}, containerArgs(class, name)...)
}

// cpuLimit is the CPU limit of a runner of the class: its quota in cores and the docker flags.
// With runner.docker the daemon has its share of it (daemon true for the daemon's limit).
func cpuLimit(class config.Class, daemon bool) (float64, []string) {
	r := class.Runner
	cpus := class.CPUs()
	if d := r.Docker; d != nil {
		if daemon {
			cpus = d.CPUs
		} else {
			cpus -= d.CPUs
		}
	}
	if r.Burst {
		// Shares, not a quota: idle cores are free to use, under load the weight decides.
		return cpus, []string{"--cpu-shares", strconv.Itoa(int(cpus*1024 + 0.5))}
	}
	return cpus, []string{"--cpus", strconv.FormatFloat(cpus, 'f', -1, 64)}
}

// containerArgs are the arguments of the runner container after `docker run -d` or
// `docker create`.
func containerArgs(class config.Class, name string) []string {
	r := class.Runner
	cpus, limit := cpuLimit(class, false)
	args := []string{"--rm", "--name", name,
		"--label", Label + "=" + class.Name,
		"--pids-limit", strconv.Itoa(PidsLimit)}
	args = append(args, limit...)
	args = append(args,
		"-e", "ACTIONS_RUNNER_INPUT_JITCONFIG",
		// Tells jobs how many cores they really have: test runners that size their worker pools
		// from the host's core count overload a container with a CPU quota and time out.
		"-e", "RUNNER_CPUS="+strconv.Itoa(int(cpus+0.5)),
	)
	mem := r.Memory
	if mem == "" && class.MemoryMB > 0 {
		mb := class.MemoryMB
		if r.Docker != nil {
			// memoryMB covers runner and daemon; the daemon has its share.
			mb -= r.Docker.MemoryMB
		}
		mem = strconv.Itoa(mb) + "m"
	}
	if mem != "" {
		// No swap beyond the limit: a job that needs more fails visibly instead of slowing the host.
		args = append(args, "--memory", mem, "--memory-swap", mem)
	}
	if r.User != "" {
		args = append(args, "--user", r.User)
	}
	keys := make([]string, 0, len(r.Env))
	for k := range r.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-e", k+"="+r.Env[k])
	}
	for _, v := range r.Volumes {
		args = append(args, "-v", v)
	}
	// The work directory and externals that the jobs' own containers mount through the daemon.
	args = append(args, sharedMounts(class, name)...)
	for _, dev := range r.Devices {
		args = append(args, "--device", dev)
	}
	if r.GPUs != "" {
		args = append(args, "--gpus", r.GPUs)
	}
	switch {
	case r.BlocksLAN():
		// The namespace without LAN; a Docker daemon of the runner is there too (DaemonArgs).
		args = append(args, "--network", "container:"+HolderName(name))
	case r.Docker != nil:
		args = append(args, "--network", "container:"+DaemonName(name))
	}
	if r.Docker != nil {
		args = append(args, "-e", "DOCKER_HOST="+DockerHost)
	}
	// Before extraArgs, so that a class with host access can still decide otherwise.
	args = append(args, r.HardeningArgs()...)
	args = append(args, r.ExtraArgs...)
	args = append(args, "--entrypoint", r.Command[0], r.Image)
	return append(args, r.Command[1:]...)
}

// Start starts one runner container with the given JIT configuration. ctx bounds the start,
// which may have to pull the image first.
//
// A class with runner.docker gets its daemon first: the runner container is created (which
// pulls its image), then the daemon is started and asked until it answers, then the runner is
// started in the daemon's network. Created before the daemon, the runner always exists while its
// daemon does, so RemoveOrphanDaemons never takes the daemon of a start under way.
//
// A class without LAN gets the holder of its network namespace the same way, before the daemon
// (lan.go): created runner, holder with the routes in place, daemon, runner.
func (d Docker) Start(ctx context.Context, class config.Class, name, jitConfig string) error {
	lan := class.Runner.BlocksLAN()
	if class.Runner.Docker == nil && !lan {
		return d.runWithJIT(ctx, name, jitConfig, d.withCache(RunArgs(class, name), class))
	}
	if err := d.runWithJIT(ctx, name, jitConfig, d.withCache(append([]string{"create"}, containerArgs(class, name)...), class)); err != nil {
		return err
	}
	var err error
	if lan {
		err = d.startHolder(ctx, class, name)
	}
	if err == nil && class.Runner.Docker != nil {
		err = d.startDaemon(ctx, class, name)
	}
	if err == nil {
		cmd, cancel := d.command(ctx, 0, "start", name)
		out, serr := cmd.CombinedOutput()
		cancel()
		if serr != nil {
			err = fmt.Errorf("docker start %s: %w: %s", name, serr, lastLines(out, 4))
		}
	}
	if err != nil {
		// Neither ever ran a job.
		_ = d.Remove(context.WithoutCancel(ctx), name)
		return err
	}
	return nil
}

// runWithJIT runs a docker command with the JIT configuration in its environment.
func (d Docker) runWithJIT(ctx context.Context, name, jitConfig string, args []string) error {
	cmd, cancel := d.command(ctx, 0, args...)
	defer cancel()
	cmd.Env = append(cmd.Environ(), "ACTIONS_RUNNER_INPUT_JITCONFIG="+jitConfig)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker %s %s: %w: %s", args[0], name, err, lastLines(out, 4))
	}
	return nil
}

// DaemonName is the name of the Docker daemon container of a runner.
func DaemonName(runner string) string { return runner + "-docker" }

// DaemonArgs are the arguments of `docker run` for the Docker daemon of one runner of a class
// with runner.docker. owner is the runner's user (runnerOwner): a rootless daemon maps its ids
// into the job's containers (workdir.go).
//
// The daemon listens only on 127.0.0.1 of its network, which the runner joins, without TLS: the
// runner reaches it, other jobs and the node's other containers do not. Ports that jobs publish
// bind to 127.0.0.1 as well (--ip).
//
// rootless turns a few guards off on the daemon's own container (seccomp, AppArmor and the
// masked /proc paths, which keep rootlesskit from setting up its namespaces) and passes
// /dev/net/tun for its network. It runs as the image's unprivileged user, so none of that is
// root on the node, and the job's containers get Docker's guards again from the daemon inside.
// The CPU limit is the daemon's share of the class's (config.Docker.CPUs), and so is its memory.
func DaemonArgs(class config.Class, runner string, owner Owner) []string {
	dk := class.Runner.Docker
	_, limit := cpuLimit(class, true)
	args := []string{"run", "-d", "--rm", "--name", DaemonName(runner),
		"--label", DaemonLabel + "=" + runner,
		"--pids-limit", strconv.Itoa(PidsLimit)}
	args = append(args, limit...)
	if dk.MemoryMB > 0 {
		mem := strconv.Itoa(dk.MemoryMB) + "m"
		args = append(args, "--memory", mem, "--memory-swap", mem)
	}
	args = append(args, "-e", "DOCKER_TLS_CERTDIR=")
	if dk.Mode == config.DockerPrivileged {
		args = append(args, "--privileged")
	} else {
		user := []string{"--user", "rootless"}
		if du := daemonUser(owner.UID); owner.UID > 0 && du != rootlessUID {
			// Another unprivileged user, prepared in the container before it starts
			// (prepareDaemonUser): the runner has the image's own.
			user = []string{"--user", strconv.Itoa(du) + ":" + strconv.Itoa(du), "-e", "HOME=/" + daemonHome}
		}
		// Never root, whatever the image's tag: an image without this user does not start.
		args = append(args, user...)
		args = append(args,
			"--security-opt", "seccomp=unconfined",
			"--security-opt", "apparmor=unconfined",
			"--security-opt", "systempaths=unconfined",
			"--device", "/dev/net/tun",
			// rootlesskit forwards the address of the outer network into the daemon's own.
			"-e", "DOCKERD_ROOTLESS_ROOTLESSKIT_FLAGS=-p 127.0.0.1:2375:2375/tcp")
	}
	args = append(args, sharedMounts(class, runner)...)
	return append(args, dk.Image, "dockerd", "--host="+DockerHost, "--tls=false", "--ip=127.0.0.1")
}

// startDaemon starts the Docker daemon of a runner and waits until it answers. A daemon that
// does not come up is removed, and the error carries the last lines of its log.
func (d Docker) startDaemon(ctx context.Context, class config.Class, runner string) error {
	daemon := DaemonName(runner)
	var owner Owner
	if sharesWork(class) {
		owner = d.runnerOwner(ctx, runner)
		if owner.UID > 0 {
			if err := d.giveWork(ctx, class, runner, owner); err != nil {
				return err
			}
		}
	}
	args := DaemonArgs(class, runner, owner)
	// A rootless daemon gets the ranges of ids for the runner's user before it starts.
	prepare := class.Runner.Docker.Mode != config.DockerPrivileged && owner.UID > 0
	if prepare {
		args = append([]string{"create"}, args[2:]...)
	}
	// The runner shares the daemon's network, so that is where the caches must be reachable:
	// the Actions cache's network, where the image cache answers too, or the image cache's own.
	network := ""
	switch {
	case class.Runner.BlocksLAN():
		// In the holder's namespace, which is on the cache's network if there is one.
		network, _ = d.holderNetwork(class)
		args = slices.Insert(args, 2, "--network", "container:"+HolderName(runner))
	case d.usesCache(class):
		network = d.Cache.Network
	case d.Mirror != nil:
		network = d.Mirror.Network
	}
	if network != "" && !class.Runner.BlocksLAN() {
		args = slices.Insert(args, 2, "--network", network)
	}
	if d.Mirror != nil {
		args = WithMirror(args, network)
	}
	cmd, cancel := d.command(ctx, 0, args...)
	out, err := cmd.CombinedOutput()
	cancel()
	if err != nil {
		return fmt.Errorf("docker %s %s: %w: %s", args[0], daemon, err, lastLines(out, 4))
	}
	if prepare {
		if err := d.prepareDaemonUser(ctx, daemon, owner); err != nil {
			_ = d.removeDaemon(context.WithoutCancel(ctx), runner)
			return err
		}
		cmd, cancel := d.command(ctx, 0, "start", daemon)
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			_ = d.removeDaemon(context.WithoutCancel(ctx), runner)
			return fmt.Errorf("docker start %s: %w: %s", daemon, err, lastLines(out, 4))
		}
	}
	wait, stop := context.WithTimeout(ctx, DaemonReady)
	defer stop()
	for {
		if _, err := d.output(wait, execTimeout, "exec", daemon, "docker", "-H", DockerHost, "version", "--format", "{{.Server.Version}}"); err == nil {
			return nil
		}
		select {
		case <-wait.Done():
			logs, _ := d.output(context.WithoutCancel(ctx), execTimeout, "logs", "--tail", "4", daemon)
			_ = d.removeDaemon(context.WithoutCancel(ctx), runner)
			if ctx.Err() != nil {
				return fmt.Errorf("start of %s ended while its Docker daemon came up: %w", runner, ctx.Err())
			}
			return fmt.Errorf("the Docker daemon of %s did not answer within %s (docs/troubleshooting.md): %s", runner, DaemonReady, lastLines(logs, 4))
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// Remove force-removes a runner container and, if it has them, its Docker daemon with everything
// the job pulled and built there and the holder of its namespace without LAN; a container that is
// already gone is no error.
func (d Docker) Remove(ctx context.Context, name string) error {
	// -v: anonymous volumes of the runner image go too (named ones stay, such as caches).
	if err := d.remove(ctx, "rm", "-f", "-v", name); err != nil {
		return err
	}
	if err := d.removeDaemon(ctx, name); err != nil {
		return err
	}
	if err := d.remove(ctx, "rm", "-f", HolderName(name)); err != nil {
		return err
	}
	// The work directory and externals it shared with its daemon (workdir.go).
	return d.removeVolumes(ctx, name)
}

// removeDaemon removes the Docker daemon of a runner with its volumes (-v: what the job pulled
// and built). A runner without one is no error.
func (d Docker) removeDaemon(ctx context.Context, runner string) error {
	return d.remove(ctx, "rm", "-f", "-v", DaemonName(runner))
}

func (d Docker) remove(ctx context.Context, args ...string) error {
	cmd, cancel := d.command(ctx, removeTimeout, args...)
	defer cancel()
	out, err := cmd.CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No such container") {
		return fmt.Errorf("docker rm %s: %w: %s", args[len(args)-1], err, lastLines(out, 4))
	}
	return nil
}

// RemoveOrphanDaemons removes the Docker daemons whose runner container no longer exists, with
// their volumes: a runner that crashed or ended while the scheduler was down. A daemon whose
// runner exists, running or only created, stays. It returns the names it removed.
func (d Docker) RemoveOrphanDaemons(ctx context.Context) ([]string, error) {
	labelled := func(args ...string) (map[string]string, error) {
		out, err := d.output(ctx, listTimeout, append(args, "--filter", "label="+DaemonLabel,
			"--format", `{{.Name}} {{.Label "`+DaemonLabel+`"}}`)...)
		if err != nil {
			return nil, fmt.Errorf("docker %s: %w", args[0], err)
		}
		m := map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if f := strings.Fields(line); len(f) == 2 {
				m[f[0]] = f[1]
			}
		}
		return m, nil
	}
	// The volumes a runner shares with its daemon (workdir.go), with the daemons.
	vols, err := labelled("volume", "ls")
	if err != nil {
		return nil, err
	}
	out, err := d.output(ctx, listTimeout, "ps", "-a", "--filter", "label="+DaemonLabel,
		"--format", `{{.Names}} {{.Label "`+DaemonLabel+`"}}`)
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w", err)
	}
	daemons := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			daemons[f[0]] = f[1]
		}
	}
	if len(daemons) == 0 && len(vols) == 0 {
		return nil, nil
	}
	// Listed after the daemons: a runner is created before its daemon, so every daemon listed
	// above whose runner is missing here has none.
	all, err := d.output(ctx, listTimeout, "ps", "-a", "--format", "{{.Names}}")
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w", err)
	}
	exists := map[string]bool{}
	for _, n := range strings.Fields(string(all)) {
		exists[n] = true
	}
	var removed []string
	var errs []error
	for daemon, runner := range daemons {
		if exists[runner] {
			continue
		}
		if err := d.remove(ctx, "rm", "-f", "-v", daemon); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, daemon)
	}
	if err := d.orphanVolumes(ctx, vols, exists); err != nil {
		errs = append(errs, err)
	}
	sort.Strings(removed)
	return removed, errors.Join(errs...)
}

// Running lists the names of the scheduler's running containers per class.
func (d Docker) Running(ctx context.Context) (map[string][]string, error) {
	byClass := map[string][]string{}
	for _, label := range labels() {
		out, err := d.output(ctx, listTimeout, "ps", "--filter", "label="+label,
			"--format", `{{.Names}} {{.Label "`+label+`"}}`)
		if err != nil {
			return nil, fmt.Errorf("docker ps: %w", err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if f := strings.Fields(line); len(f) == 2 {
				byClass[f[1]] = append(byClass[f[1]], f[0])
			}
		}
	}
	return byClass, nil
}

// RemoveCreated removes the scheduler's containers that were created and never started: what a
// `docker run` leaves behind when it is cut off between the two steps. Such a container never
// ran a job, and `docker rm` without -f refuses a container that runs after all. It returns the
// names it removed.
func (d Docker) RemoveCreated(ctx context.Context) ([]string, error) {
	var names []string
	for _, label := range labels() {
		out, err := d.output(ctx, listTimeout, "ps", "-a", "--filter", "status=created", "--filter", "label="+label,
			"--format", "{{.Names}}")
		if err != nil {
			return nil, fmt.Errorf("docker ps: %w", err)
		}
		names = append(names, strings.Fields(string(out))...)
	}
	if len(names) == 0 {
		return nil, nil
	}
	cmd, cancel := d.command(ctx, removeTimeout, append([]string{"rm"}, names...)...)
	defer cancel()
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("docker rm %s: %w: %s", strings.Join(names, " "), err, lastLines(out, 4))
	}
	return names, nil
}

// lastLines returns the last n lines of a command's output on one line, for an error message.
func lastLines(out []byte, n int) string {
	lines := strings.Split(string(bytes.TrimSpace(out)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}

// External sums what the running containers outside the scheduler's runners use right now: CPU
// in percent of one core and memory in MB (`docker stats --no-stream`). Containers for which
// ignore returns true are left out.
func (d Docker) External(ctx context.Context, ignore func(name string) bool) (cpuPercent float64, memoryMB int, err error) {
	running, err := d.Running(ctx)
	if err != nil {
		return 0, 0, err
	}
	mine := map[string]bool{}
	for _, names := range running {
		for _, n := range names {
			mine[n] = true
		}
	}
	// The Docker daemons of runners count with their class, like the runners.
	daemons, err := d.output(ctx, listTimeout, "ps", "--filter", "label="+DaemonLabel, "--format", "{{.Names}}")
	if err != nil {
		return 0, 0, fmt.Errorf("docker ps: %w", err)
	}
	for _, n := range strings.Fields(string(daemons)) {
		mine[n] = true
	}
	out, err := d.output(ctx, statsTimeout, "stats", "--no-stream",
		"--format", "{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}")
	if err != nil {
		return 0, 0, fmt.Errorf("docker stats: %w", err)
	}
	cpu, mem := ParseStats(string(out), func(n string) bool { return mine[n] || (ignore != nil && ignore(n)) })
	return cpu, mem, nil
}

// ParseStats sums the lines of `docker stats` ("name\t12.5%\t1.2GiB / 31GiB") of the containers
// for which skip returns false.
func ParseStats(out string, skip func(name string) bool) (cpuPercent float64, memoryMB int) {
	var mb float64
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 || skip(f[0]) {
			continue
		}
		if c, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(f[1]), "%"), 64); err == nil {
			cpuPercent += c
		}
		used, _, _ := strings.Cut(f[2], "/")
		mb += sizeMB(strings.TrimSpace(used))
	}
	return cpuPercent, int(mb + 0.5)
}

func sizeMB(s string) float64 {
	units := []struct {
		suffix string
		mb     float64
	}{{"TiB", 1 << 20}, {"GiB", 1 << 10}, {"MiB", 1}, {"KiB", 1.0 / 1024},
		{"TB", 1e6 / (1 << 20)}, {"GB", 1e9 / (1 << 20)}, {"MB", 1e6 / (1 << 20)}, {"kB", 1e3 / (1 << 20)}, {"B", 1.0 / (1 << 20)}}
	for _, u := range units {
		if v, ok := strings.CutSuffix(s, u.suffix); ok {
			n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				return 0
			}
			return n * u.mb
		}
	}
	return 0
}

// Usage is what one runner container uses right now. MemoryMaxEvents is the cgroup counter of
// how often the container hit its memory limit and was slowed down by reclaim ("max" in
// memory.events); -1 when it could not be read. OOMKills is the counter of processes the kernel
// killed in the container because it ran out of memory ("oom_kill"); -1 when unknown.
type Usage struct {
	CPUPercent      float64
	MemoryMB        int
	MemoryLimitMB   int
	MemoryMaxEvents int64
	OOMKills        int64
	// CPUs is the container's CPU quota in cores from cpu.max (0 = unknown or unlimited).
	CPUs float64
}

// Usage measures the given containers with `docker stats --no-stream` and reads the "max"
// counter of their memory.events (cgroup v2, inside the container).
func (d Docker) Usage(ctx context.Context, names []string) (map[string]Usage, error) {
	if len(names) == 0 {
		return map[string]Usage{}, nil
	}
	args := append([]string{"stats", "--no-stream", "--format", "{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}"}, names...)
	out, err := d.output(ctx, statsTimeout, args...)
	if err != nil && len(out) == 0 {
		return nil, fmt.Errorf("docker stats: %w", err)
	}
	usage := ParseUsage(string(out))
	for name, u := range usage {
		u.MemoryMaxEvents, u.OOMKills = -1, -1
		ev, err := d.output(ctx, execTimeout, "exec", name, "cat", "/sys/fs/cgroup/memory.events")
		if err == nil {
			u.MemoryMaxEvents = ParseMaxEvents(string(ev))
			u.OOMKills = ParseOOMKills(string(ev))
		}
		if q, err := d.output(ctx, execTimeout, "exec", name, "cat", "/sys/fs/cgroup/cpu.max"); err == nil {
			u.CPUs = ParseCPUMax(string(q))
		}
		usage[name] = u
	}
	return usage, nil
}

// ParseUsage reads the lines of `docker stats` ("name\t12.5%\t1.2GiB / 3GiB") per container.
func ParseUsage(out string) map[string]Usage {
	usage := map[string]Usage{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		var u Usage
		u.CPUPercent, _ = strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(f[1]), "%"), 64)
		used, limit, _ := strings.Cut(f[2], "/")
		u.MemoryMB = int(sizeMB(strings.TrimSpace(used)) + 0.5)
		u.MemoryLimitMB = int(sizeMB(strings.TrimSpace(limit)) + 0.5)
		usage[strings.TrimSpace(f[0])] = u
	}
	return usage
}

// ParseCPUMax returns the quota of a cgroup v2 cpu.max file ("300000 100000") in cores, 0 when
// unlimited ("max 100000") or unreadable.
func ParseCPUMax(s string) float64 {
	quota, period, ok := strings.Cut(strings.TrimSpace(s), " ")
	q, err1 := strconv.ParseFloat(quota, 64)
	p, err2 := strconv.ParseFloat(strings.TrimSpace(period), 64)
	if !ok || err1 != nil || err2 != nil || p <= 0 {
		return 0
	}
	return q / p
}

// ParseMaxEvents returns the "max" counter of a cgroup v2 memory.events file, -1 without one.
func ParseMaxEvents(events string) int64 { return memoryEvent(events, "max") }

// ParseOOMKills returns the "oom_kill" counter of a cgroup v2 memory.events file: how many
// processes the kernel killed because the cgroup ran out of memory; -1 without one.
func ParseOOMKills(events string) int64 { return memoryEvent(events, "oom_kill") }

func memoryEvent(events, key string) int64 {
	for _, line := range strings.Split(events, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), key+" "); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return n
			}
		}
	}
	return -1
}
