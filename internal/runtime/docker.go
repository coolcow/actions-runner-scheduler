// Package runtime starts and removes runner containers with the Docker CLI of the host, the same
// way a person would (no Docker SDK, no extra dependency).
package runtime

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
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
	r := class.Runner
	cpus := r.CPUs
	if cpus == 0 {
		cpus = float64(class.Weight)
	}
	limit := []string{"--cpus", strconv.FormatFloat(cpus, 'f', -1, 64)}
	if r.Burst {
		// Shares, not a quota: idle cores are free to use, under load the weight decides.
		limit = []string{"--cpu-shares", strconv.Itoa(int(cpus*1024 + 0.5))}
	}
	args := []string{"run", "-d", "--rm", "--name", name,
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
		mem = strconv.Itoa(class.MemoryMB) + "m"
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
	for _, dev := range r.Devices {
		args = append(args, "--device", dev)
	}
	if r.GPUs != "" {
		args = append(args, "--gpus", r.GPUs)
	}
	// Before extraArgs, so that a class with host access can still decide otherwise.
	args = append(args, r.HardeningArgs()...)
	args = append(args, r.ExtraArgs...)
	args = append(args, "--entrypoint", r.Command[0], r.Image)
	return append(args, r.Command[1:]...)
}

// Start starts one runner container with the given JIT configuration. ctx bounds the start,
// which may have to pull the image first.
func (d Docker) Start(ctx context.Context, class config.Class, name, jitConfig string) error {
	args := RunArgs(class, name)
	if d.Cache != nil && class.ActionsCache {
		args = WithCache(args, class, *d.Cache)
	}
	cmd, cancel := d.command(ctx, 0, args...)
	defer cancel()
	cmd.Env = append(cmd.Environ(), "ACTIONS_RUNNER_INPUT_JITCONFIG="+jitConfig)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker run %s: %w: %s", name, err, lastLines(out, 4))
	}
	return nil
}

// Remove force-removes a container; a container that is already gone is no error.
func (d Docker) Remove(ctx context.Context, name string) error {
	cmd, cancel := d.command(ctx, removeTimeout, "rm", "-f", name)
	defer cancel()
	out, err := cmd.CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No such container") {
		return fmt.Errorf("docker rm %s: %w: %s", name, err, lastLines(out, 4))
	}
	return nil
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
// memory.events); -1 when it could not be read.
type Usage struct {
	CPUPercent      float64
	MemoryMB        int
	MemoryLimitMB   int
	MemoryMaxEvents int64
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
		u.MemoryMaxEvents = -1
		ev, err := d.output(ctx, execTimeout, "exec", name, "cat", "/sys/fs/cgroup/memory.events")
		if err == nil {
			u.MemoryMaxEvents = ParseMaxEvents(string(ev))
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
func ParseMaxEvents(events string) int64 {
	for _, line := range strings.Split(events, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "max "); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return n
			}
		}
	}
	return -1
}
