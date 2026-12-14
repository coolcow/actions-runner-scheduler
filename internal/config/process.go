package config

import (
	"fmt"
	"regexp"
)

// Runner kinds (Runner.Kind).
const (
	// KindContainer starts the runner as a Docker container (the default).
	KindContainer = "container"
	// KindProcess starts the official runner as a process on the node itself, in a fresh
	// directory per job. Only a Windows node offers such a class (docs/windows.md); the job sees
	// the whole machine, so a process class counts as access to the machine (HostAccess) and can
	// never run jobs of a public repository.
	KindProcess = "process"
)

// runnerVersionPattern is an actions/runner version such as 2.330.0.
var runnerVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// IsProcess says whether the runner runs as a process on the node instead of in a container.
func (r Runner) IsProcess() bool { return r.Kind == KindProcess }

// RunnerVersion is the actions/runner version a process class asks for: "latest" or x.y.z.
func (r Runner) RunnerVersion() string {
	if r.Version == "" {
		return "latest"
	}
	return r.Version
}

// validateKind checks the runner of a class for its kind.
func (c Class) validateKind(at string) []error {
	r := c.Runner
	switch r.Kind {
	case "", KindContainer:
		var errs []error
		if r.Image == "" || len(r.Command) == 0 {
			errs = append(errs, fmt.Errorf("%s: runner.image and runner.command are required", at))
		}
		if r.Version != "" {
			errs = append(errs, fmt.Errorf("%s: runner.version is for runner.kind %q; a container takes its runner from runner.image", at, KindProcess))
		}
		return errs
	case KindProcess:
	default:
		return []error{fmt.Errorf("%s: runner.kind %q: %q or %q", at, r.Kind, KindContainer, KindProcess)}
	}
	var errs []error
	if r.Image != "" || len(r.Command) > 0 || r.User != "" || len(r.Volumes) > 0 || len(r.Devices) > 0 ||
		r.GPUs != "" || r.Memory != "" || len(r.ExtraArgs) > 0 || r.Hardening != nil || r.Docker != nil {
		errs = append(errs, fmt.Errorf("%s: runner.kind %q takes only version, env, cpus and burst: image, command, user, volumes, devices, gpus, memory, extraArgs, hardening and docker are for containers", at, KindProcess))
	}
	if r.Version != "" && r.Version != "latest" && !runnerVersionPattern.MatchString(r.Version) {
		errs = append(errs, fmt.Errorf("%s: runner.version %q: \"latest\" or a version such as 2.330.0", at, r.Version))
	}
	if c.AllowPublicRepository {
		// A job of a process class runs with the rights of the node's user and sees the
		// machine and its network: there is no container between a pull request and the node.
		errs = append(errs, fmt.Errorf("%s: runner.kind %q never runs jobs of a public repository: allowPublicRepository is not allowed", at, KindProcess))
	}
	if c.ActionsCache {
		errs = append(errs, fmt.Errorf("%s: the node's Actions cache serves containers only; runner.kind %q uses GitHub's cache", at, KindProcess))
	}
	return errs
}

// offeredOn says why a node of the given operating system (runtime.GOOS) cannot run the class,
// or "" when it can: a Windows node runs process classes only, every other node containers only.
func (c Class) offeredOn(goos string) string {
	switch {
	case c.Runner.IsProcess() && goos != "windows":
		return fmt.Sprintf("runner.kind %q runs on Windows nodes only", KindProcess)
	case !c.Runner.IsProcess() && goos == "windows":
		return fmt.Sprintf("a Windows node starts no containers; use runner.kind %q", KindProcess)
	}
	return ""
}
