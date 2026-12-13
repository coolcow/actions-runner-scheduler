package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// TokenEnv carries the registry token into the helper container (never as argument).
const TokenEnv = "RUNNER_SCHEDULER_UPDATE_TOKEN"

// RevisionLabel is the image label that names the commit an image was built from. The image
// workflow sets it, and an update installs an image only when it names the commit that GitHub
// resolved the target version to.
const RevisionLabel = "org.opencontainers.image.revision"

// How long the helper watches the new scheduler before it calls the update done, and how often
// it looks.
const (
	DefaultSettle = 30 * time.Second
	defaultPoll   = 3 * time.Second
)

// Helper is what the helper container does, in the directory of the compose project on the
// host (mounted at the same path). It updates one service (a node's scheduler: Image, Local,
// Previous and Service) or several together (Targets: the overview, the coordinator, the MCP
// server and their updater), and goes back with all of them when one does not stay up.
type Helper struct {
	Dir string
	// Image is the published image to update to (ghcr.io/…:<commit>); Local the image name the
	// compose service runs, which then points to it.
	Image, Local string
	// Revision is the full commit the image must be built from (RevisionLabel); "" skips the check.
	Revision string
	// Previous is the ID of the image the service runs now. The helper goes back to it when the
	// new scheduler does not stay up; "" leaves the new one in place whatever happens.
	Previous string
	// Targets, when set, are the services to update together, in place of Image, Local, Previous
	// and Service. Every image must be built from Revision.
	Targets []Target
	// Registry and User log in before the pull when Token is set (a private package).
	Registry, User, Token string
	// Project, Files and Service name the compose project, its files and the scheduler service.
	Project string
	Files   []string
	Service string
	// Prune removes, after a good update, the images of the same repositories that are neither
	// the new nor the previous one (Prune), so updates do not fill the disk.
	Prune bool
	Out   io.Writer
	// Docker defaults to "docker"; tests point it at a fake.
	Docker string
	// Settle is how long the new scheduler must run without a restart (DefaultSettle when 0, no
	// watching when negative); Poll how often the helper looks.
	Settle, Poll time.Duration
}

// Target is one service of an update.
type Target struct {
	// Service is the compose service; Image the published image with the tag of the version;
	// Local the image name the service runs; Previous the ID of the image it runs now.
	Service, Image, Local, Previous string
}

func (h *Helper) targets() []Target {
	if len(h.Targets) > 0 {
		return h.Targets
	}
	return []Target{{Service: h.Service, Image: h.Image, Local: h.Local, Previous: h.Previous}}
}

// PreviousTag is the tag an update with Prune gives the image a service ran before, in the
// repository of the published image: it keeps that image for the way back, and the next update
// knows which one to remove.
const PreviousTag = "previous"

// Run pulls the images, makes sure they are the build of the expected commit, gives them the
// names the compose services run and recreates the services. Compose stops the old containers
// (a scheduler signs off; its runners keep running) and starts the new ones.
//
// A failed pull or a wrong image changes nothing. When a new service does not stay up, every
// service goes back to its previous image, and Run reports that as an error.
func (h *Helper) Run(ctx context.Context) error {
	targets := h.targets()
	if h.Token != "" {
		cmd := h.cmd(ctx, "login", h.Registry, "-u", h.User, "--password-stdin")
		cmd.Stdin = strings.NewReader(h.Token)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("docker login %s: %w", h.Registry, err)
		}
	}
	pulled := map[string]bool{}
	for _, t := range targets {
		if pulled[t.Image] {
			continue
		}
		pulled[t.Image] = true
		if err := h.pull(ctx, t.Image); err != nil {
			return err
		}
	}
	var keep map[string]map[string]bool
	var stale []string
	if h.Prune {
		keep, stale = h.markPrevious(ctx, targets)
	}
	services := make([]string, len(targets))
	for i, t := range targets {
		services[i] = t.Service
		if err := h.cmd(ctx, "tag", t.Image, t.Local).Run(); err != nil {
			return fmt.Errorf("docker tag %s: %w", t.Local, err)
		}
	}
	if err := h.up(ctx, services); err != nil {
		return err
	}
	problem := h.settled(ctx, services)
	if problem == nil {
		if h.Prune {
			h.prune(ctx, keep, stale)
		}
		return nil
	}
	what := "the new " + strings.Join(services, ", ")
	var back []string
	for _, t := range targets {
		if t.Previous != "" {
			back = append(back, t.Service)
		}
	}
	if len(back) == 0 {
		return fmt.Errorf("%s does not stay up: %w", what, problem)
	}
	// Back to the images that ran before. They are still there: the helper of a node runs from
	// it, and Prune keeps them with PreviousTag.
	fmt.Fprintf(h.Out, "%s does not stay up (%v): going back to the previous image\n", what, problem)
	var err error
	for _, t := range targets {
		if t.Previous != "" && err == nil {
			err = h.cmd(ctx, "tag", t.Previous, t.Local).Run()
		}
	}
	if err == nil {
		err = h.up(ctx, back)
	}
	if err != nil {
		return fmt.Errorf("%s does not stay up (%w), and going back to the previous image failed too (%w): "+
			"run `docker compose up -d --build` in %s", what, problem, err, h.Dir)
	}
	return fmt.Errorf("%s did not stay up (%w): the host is back on the previous version", what, problem)
}

// pull fetches one image and makes sure it was built from Revision.
func (h *Helper) pull(ctx context.Context, image string) error {
	if err := h.cmd(ctx, "pull", "--quiet", image).Run(); err != nil {
		return fmt.Errorf("docker pull %s: %w", image, err)
	}
	if h.Revision == "" {
		return nil
	}
	got, err := h.output(ctx, "image", "inspect", "--format", `{{index .Config.Labels "`+RevisionLabel+`"}}`, image)
	switch {
	case err != nil:
		return fmt.Errorf("docker image inspect %s: %w", image, err)
	case got == "":
		return fmt.Errorf("%s does not say which commit it was built from (label %s): not installed", image, RevisionLabel)
	case got != h.Revision:
		return fmt.Errorf("%s was built from commit %s, not from %s: not installed", image, got, h.Revision)
	}
	return nil
}

// markPrevious tags the image each service runs now as <repository>:previous and returns, per
// repository of the published images, the IDs to keep (new and previous), and the images that
// carried that tag before and may go once the update is good.
func (h *Helper) markPrevious(ctx context.Context, targets []Target) (keep map[string]map[string]bool, stale []string) {
	keep = map[string]map[string]bool{}
	for _, t := range targets {
		repo := Repository(t.Image)
		if keep[repo] == nil {
			keep[repo] = map[string]bool{}
			if old, err := h.quiet(ctx, "image", "inspect", "--format", "{{.Id}}", repo+":"+PreviousTag); err == nil && old != "" {
				stale = append(stale, old)
			}
		}
		if id, err := h.output(ctx, "image", "inspect", "--format", "{{.Id}}", t.Image); err == nil && id != "" {
			keep[repo][id] = true
		}
		if t.Previous != "" {
			keep[repo][t.Previous] = true
			if err := h.cmd(ctx, "tag", t.Previous, repo+":"+PreviousTag).Run(); err != nil {
				fmt.Fprintf(h.Out, "could not mark the previous image of %s: %v\n", t.Service, err)
			}
		}
	}
	return keep, stale
}

// prune removes the tags of the published repositories whose image is neither the new nor the
// previous one, and the image that was previous before this update. An image a container
// still uses, or that carries another name too, stays: Docker refuses to remove it, and that
// is fine.
func (h *Helper) prune(ctx context.Context, keep map[string]map[string]bool, stale []string) {
	kept := map[string]bool{}
	for repo, ids := range keep {
		for id := range ids {
			kept[id] = true
		}
		out, err := h.output(ctx, "image", "ls", "--no-trunc", "--format", "{{.ID}} {{.Tag}}", repo)
		if err != nil {
			fmt.Fprintf(h.Out, "old images of %s not listed: %v\n", repo, err)
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			id, tag, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok || tag == "<none>" || ids[id] {
				continue
			}
			if err := h.cmd(ctx, "image", "rm", repo+":"+tag).Run(); err == nil {
				fmt.Fprintf(h.Out, "removed the old image %s:%s\n", repo, tag)
			}
		}
	}
	for _, id := range stale {
		if !kept[id] {
			if _, err := h.quiet(ctx, "image", "rm", id); err == nil {
				fmt.Fprintf(h.Out, "removed the old image %s\n", id)
			}
		}
	}
}

// Repository is an image name without its tag or digest.
func Repository(image string) string {
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		image = image[:i]
	}
	return image
}

// compose returns a `docker compose` call for the project.
func (h *Helper) compose(args ...string) []string {
	all := []string{"compose", "-p", h.Project}
	for _, f := range h.Files {
		all = append(all, "-f", f)
	}
	return append(all, args...)
}

// up recreates the services, and nothing else, from the images their names point to now.
func (h *Helper) up(ctx context.Context, services []string) error {
	args := append([]string{"up", "-d", "--no-build", "--no-deps"}, services...)
	if err := h.cmd(ctx, h.compose(args...)...).Run(); err != nil {
		return fmt.Errorf("docker compose up: %w", err)
	}
	return nil
}

// settled watches the recreated services for a while. It is nil when each container ran all
// that time without a restart and, where the compose file defines a health check, was not
// unhealthy at the end. A service that cannot work exits when it starts (a configuration it
// cannot read, a token GitHub refuses), and Docker's restart policy then starts it again and
// again: that is what this catches.
func (h *Helper) settled(ctx context.Context, services []string) error {
	settle, poll := h.Settle, h.Poll
	if settle < 0 {
		return nil
	}
	if settle == 0 {
		settle = DefaultSettle
	}
	if poll <= 0 {
		poll = defaultPoll
	}
	deadline := time.Now().Add(settle)
	for {
		last := !time.Now().Before(deadline)
		again := false
		for _, service := range services {
			switch problem := h.check(ctx, service, settle, last); {
			case errors.Is(problem, errLookAgain):
				again = true
			case problem != nil && len(services) > 1:
				return fmt.Errorf("%s: %w", service, problem)
			case problem != nil:
				return problem
			}
		}
		if !again {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// errLookAgain: Docker may be busy with the recreation for a moment.
var errLookAgain = errors.New("look again")

// check looks at one service once; last says that the time is up.
func (h *Helper) check(ctx context.Context, service string, settle time.Duration, last bool) error {
	state, err := h.state(ctx, service)
	switch {
	case err != nil && last:
		return err
	case err != nil:
		return errLookAgain
	case state.restarts > 0:
		return fmt.Errorf("it was restarted %d time(s) within %s; `docker compose logs %s` shows why", state.restarts, settle, service)
	case state.status != "running" && state.status != "created":
		return fmt.Errorf("its container is %s; `docker compose logs %s` shows why", state.status, service)
	case state.health == "unhealthy":
		return errors.New("its health check fails")
	case last && state.status != "running":
		return fmt.Errorf("its container is still %s after %s", state.status, settle)
	case !last:
		return errLookAgain
	}
	return nil
}

// containerState is what Docker says about the scheduler's container.
type containerState struct {
	status   string // created, running, restarting, exited, dead, …
	restarts int
	health   string // "" without a health check; else starting, healthy, unhealthy
}

func (h *Helper) state(ctx context.Context, service string) (containerState, error) {
	id, err := h.output(ctx, h.compose("ps", "--all", "--quiet", service)...)
	if err != nil {
		return containerState{}, fmt.Errorf("docker compose ps: %w", err)
	}
	if id == "" || strings.ContainsAny(id, " \n") {
		return containerState{}, fmt.Errorf("the service %s has %d containers, expected one", service, len(strings.Fields(id)))
	}
	out, err := h.output(ctx, "inspect", "--type", "container", "--format",
		"{{.State.Status}} {{.RestartCount}} {{if .State.Health}}{{.State.Health.Status}}{{end}}", id)
	if err != nil {
		return containerState{}, fmt.Errorf("docker inspect %s: %w", id, err)
	}
	var s containerState
	if n, _ := fmt.Sscan(out, &s.status, &s.restarts, &s.health); n < 2 {
		return containerState{}, fmt.Errorf("docker inspect %s: unexpected answer %q", id, out)
	}
	return s, nil
}

func (h *Helper) cmd(ctx context.Context, args ...string) *exec.Cmd {
	bin := h.Docker
	if bin == "" {
		bin = "docker"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = h.Dir
	// A login lands in a configuration of this helper container alone, not on the host.
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+os.TempDir()+"/docker-config")
	cmd.Stdout, cmd.Stderr = h.Out, h.Out
	return cmd
}

// output runs a docker call and returns what it printed, without the space around it. Its
// error output goes to Out like that of every other call.
func (h *Helper) output(ctx context.Context, args ...string) (string, error) {
	cmd := h.cmd(ctx, args...)
	cmd.Stdout = nil
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// quiet is output without the error output: for questions whose "no" is no problem.
func (h *Helper) quiet(ctx context.Context, args ...string) (string, error) {
	cmd := h.cmd(ctx, args...)
	cmd.Stdout, cmd.Stderr = nil, nil
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// ImageRef is the published image of one version: <image>:<version>.
func ImageRef(image, version string) string { return image + ":" + version }

// RegistryOf is the registry host of an image name ("ghcr.io" for ghcr.io/owner/name).
func RegistryOf(image string) string {
	host, _, ok := strings.Cut(image, "/")
	if !ok || !strings.ContainsAny(host, ".:") {
		return "docker.io"
	}
	return host
}
