package config

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Docker gives every runner of a class a Docker daemon of its own: a second container next to
// the runner that lives and dies with it (docs/configuration.md "Docker in a job"). Jobs build
// and run images there instead of through the node's Docker socket, so they neither see the
// node's containers nor each other's, and everything they pull or build is gone with the job.
type Docker struct {
	// Mode is rootless (the default) or privileged. rootless runs the daemon without root and
	// without --privileged: a job that breaks out of its containers is an ordinary user on the
	// node. privileged runs it as root in a privileged container, for jobs that need privileged
	// containers themselves (kind, k3d); that is root on the node, so it is host access.
	Mode string `json:"mode,omitempty"`
	// Image is the daemon's image; default docker:dind-rootless (rootless) or docker:dind
	// (privileged). Any image but Docker's official one is host access: the daemon's container
	// runs with fewer guards than a runner (runtime.DaemonArgs).
	Image string `json:"image,omitempty"`
	// MemoryMB is the daemon's share of the class's memoryMB, which covers runner and daemon
	// together; default half of it. The runner container gets the rest.
	MemoryMB int `json:"memoryMB,omitempty"`
	// CPUs is the daemon's share of the class's CPU (runner.cpus, or the weight), which covers
	// runner and daemon together; default half of it. The runner container gets the rest.
	CPUs float64 `json:"cpus,omitempty"`
}

// The modes of Docker.
const (
	DockerRootless   = "rootless"
	DockerPrivileged = "privileged"
)

// officialDocker is Docker's official image on Docker Hub, with any tag or digest.
var officialDocker = regexp.MustCompile(`^(docker\.io/)?(library/)?docker(:[A-Za-z0-9._-]+)?(@sha256:[a-f0-9]{64})?$`)

func (d *Docker) defaults(classMemoryMB int, classCPUs float64) {
	if d == nil {
		return
	}
	if d.CPUs == 0 {
		d.CPUs = classCPUs / 2
	}
	if d.Mode == "" {
		d.Mode = DockerRootless
	}
	if d.Image == "" {
		d.Image = "docker:dind-rootless"
		if d.Mode == DockerPrivileged {
			d.Image = "docker:dind"
		}
	}
	if d.MemoryMB == 0 {
		d.MemoryMB = classMemoryMB / 2
	}
}

// CPUs is the CPU quota of the class's runners in cores: runner.cpus, or the weight. With
// runner.docker it covers runner and daemon together.
func (c Class) CPUs() float64 {
	if c.Runner.CPUs > 0 {
		return c.Runner.CPUs
	}
	return float64(c.Weight)
}

// networkFlags are docker run flags that a runner sharing its daemon's network cannot have.
var networkFlags = []string{"--network", "--net", "-p", "--publish", "-P", "--publish-all", "-h", "--hostname",
	"--dns", "--dns-search", "--dns-option", "--add-host", "--mac-address", "--expose", "--ip", "--ip6"}

func (r Runner) validateDocker(at string, classMemoryMB int, classCPUs float64) []error {
	d := r.Docker
	if d == nil {
		return nil
	}
	var errs []error
	if d.Mode != DockerRootless && d.Mode != DockerPrivileged {
		errs = append(errs, fmt.Errorf("%s: runner.docker.mode must be rootless or privileged", at))
	}
	if d.MemoryMB <= 0 || d.MemoryMB >= classMemoryMB {
		errs = append(errs, fmt.Errorf("%s: runner.docker.memoryMB is the daemon's share of memoryMB (%d): more than 0 and less", at, classMemoryMB))
	}
	if d.CPUs <= 0 || d.CPUs >= classCPUs {
		errs = append(errs, fmt.Errorf("%s: runner.docker.cpus is the daemon's share of the class's CPU (%g): more than 0 and less", at, classCPUs))
	}
	if r.Memory != "" {
		errs = append(errs, fmt.Errorf("%s: with runner.docker, memoryMB covers runner and daemon: leave runner.memory out", at))
	}
	if strings.TrimSpace(d.Image) == "" || strings.ContainsAny(d.Image, " \t") {
		errs = append(errs, fmt.Errorf("%s: runner.docker.image %q is no image", at, d.Image))
	}
	for _, a := range r.ExtraArgs {
		flag, _, _ := strings.Cut(a, "=")
		if slices.Contains(networkFlags, flag) {
			errs = append(errs, fmt.Errorf("%s: runner.docker: the runner shares its daemon's network, so extraArgs cannot have %s", at, flag))
		}
	}
	return errs
}

// dockerHostAccess says whether the class's Docker daemon reaches into the node: in privileged
// mode, or with an image other than Docker's official one.
func (r Runner) dockerHostAccess() bool {
	d := r.Docker
	return d != nil && (d.Mode == DockerPrivileged || !officialDocker.MatchString(d.Image))
}

// DockerSummary is the mode of the class's own Docker daemon, for the page and the API; empty
// without one.
func (r Runner) DockerSummary() string {
	if r.Docker == nil {
		return ""
	}
	return r.Docker.Mode
}
