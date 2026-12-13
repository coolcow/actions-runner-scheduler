package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Self is the scheduler's own container, as Docker Compose created it.
type Self struct {
	ID string
	// Image is the ID of its image, which brings the helper's binary and the Docker CLI with
	// Compose; ImageName the name the compose service runs ("arsch:local").
	Image, ImageName string
	// Project, Dir, Files and Service come from the labels Docker Compose puts on the container:
	// the project name, its working directory and compose files on the host, the service name.
	Project string
	Dir     string
	Files   []string
	Service string
	// Socket is the Docker socket on the host, as mounted into this container.
	Socket string
}

// UpdateLabel marks the helper container of an update; the value is the compose project it
// updates. UpdateTargetLabel and UpdateRequestLabel say what it was started for: the version
// it goes to and the request from the overview page that asked for it.
const (
	UpdateLabel        = "arsch.update"
	UpdateTargetLabel  = UpdateLabel + ".target"
	UpdateRequestLabel = UpdateLabel + ".request"
	legacyUpdateLabel  = "self-hosted-runner-scheduler.update"
	v090UpdateLabel    = "actions-runner-scheduler.update"
)

// Binary is where the scheduler image keeps the scheduler (Dockerfile). The image also answers
// to the name before the rename, which the schedulers before it start their update helper with.
const Binary = "/usr/local/bin/arsch"

// FindSelf inspects the container this process runs in. Docker names a container's host name
// after its ID, so the host name finds it.
func (d Docker) FindSelf(ctx context.Context) (Self, error) {
	host, err := os.Hostname()
	if err != nil {
		return Self{}, err
	}
	out, err := d.output(ctx, listTimeout, "inspect", "--type", "container", host)
	if err != nil {
		return Self{}, fmt.Errorf("docker inspect %s (this container): %w", host, err)
	}
	return ParseSelf(out)
}

// ParseSelf reads the output of `docker inspect` of the scheduler's container.
func ParseSelf(out []byte) (Self, error) {
	var list []struct {
		ID     string `json:"Id"`
		Image  string `json:"Image"`
		Config struct {
			Image  string            `json:"Image"`
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
		Mounts []struct {
			Source      string `json:"Source"`
			Destination string `json:"Destination"`
		} `json:"Mounts"`
	}
	if err := json.Unmarshal(out, &list); err != nil || len(list) != 1 {
		return Self{}, fmt.Errorf("docker inspect: unexpected answer (%v)", err)
	}
	c := list[0]
	l := c.Config.Labels
	s := Self{ID: c.ID, Image: c.Image, ImageName: c.Config.Image, Project: l["com.docker.compose.project"],
		Dir: l["com.docker.compose.project.working_dir"], Service: l["com.docker.compose.service"]}
	for _, f := range strings.Split(l["com.docker.compose.project.config_files"], ",") {
		if f = strings.TrimSpace(f); f != "" {
			s.Files = append(s.Files, f)
		}
	}
	for _, m := range c.Mounts {
		if m.Destination == "/var/run/docker.sock" {
			s.Socket = m.Source
		}
	}
	switch {
	case s.Project == "" || s.Dir == "" || s.Service == "" || len(s.Files) == 0:
		return Self{}, errors.New("this container was not started by docker compose: no update from here")
	case s.ImageName == "":
		return Self{}, errors.New("docker inspect: no image name")
	case s.Socket == "":
		return Self{}, errors.New("the Docker socket is not mounted at /var/run/docker.sock")
	}
	for _, f := range s.Files {
		if !filepath.IsAbs(f) || !strings.HasPrefix(f, s.Dir+"/") {
			return Self{}, fmt.Errorf("compose file %s is outside the project directory %s", f, s.Dir)
		}
	}
	return s, nil
}

// updateName is the name of the helper container of a compose project. There is one at most.
func updateName(project string) string { return project + "-update" }

// UpdateArgs builds the `docker run` arguments of the helper container: the scheduler's own
// image with the project directory at its host path and the Docker socket. The token goes in
// through the environment (-e NAME without a value), never into the argument list.
//
// The container is not removed when it ends: it stays as the record of the update (LastUpdate)
// until the next one, and keeps the image the scheduler ran before from being pruned.
func UpdateArgs(s Self, tokenEnv, target, request string, helper []string) []string {
	args := []string{"run", "--sig-proxy=false", "--name", updateName(s.Project),
		"--label", UpdateLabel + "=" + s.Project,
		"--label", UpdateTargetLabel + "=" + target}
	if request != "" {
		args = append(args, "--label", UpdateRequestLabel+"="+request)
	}
	args = append(args,
		"-v", s.Socket+":/var/run/docker.sock",
		"-v", s.Dir+":"+s.Dir,
		"-w", s.Dir,
		"-e", tokenEnv,
		"--entrypoint", Binary, s.Image, "update")
	return append(args, helper...)
}

// RunUpdate runs the helper container for an update to target and waits for it. When the update
// succeeds, Compose replaces this container before the helper ends; the helper finishes on its
// own. The record of the update before this one is removed first.
func (d Docker) RunUpdate(ctx context.Context, s Self, tokenEnv, token, target, request string, helper []string) error {
	if err := d.remove(ctx, "rm", "-f", updateName(s.Project)); err != nil {
		return fmt.Errorf("update: remove the helper of the last update: %w", err)
	}
	cmd := exec.CommandContext(ctx, d.bin(), UpdateArgs(s, tokenEnv, target, request, helper)...)
	cmd.Env = append(cmd.Environ(), tokenEnv+"="+token)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("update: %w: %s", err, lastLines(out, 4))
	}
	return nil
}

// UpdateRecord is what Docker still knows about the last update of a compose project: its
// helper container.
type UpdateRecord struct {
	// Target is the version it went to; Request the request from the overview page, if any.
	Target, Request string
	// Running: the helper still works. Otherwise ExitCode says how it ended (0 = updated) and
	// Finished when.
	Running  bool
	ExitCode int
	Finished time.Time
	// LastLine is the last line the helper wrote: for a failed update, what went wrong.
	LastLine string
}

// LastUpdate returns the record of the last update of the compose project, nil when there is
// none.
func (d Docker) LastUpdate(ctx context.Context, project string) (*UpdateRecord, error) {
	name := updateName(project)
	cmd, cancel := d.command(ctx, listTimeout, "inspect", "--type", "container", name)
	defer cancel()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if strings.Contains(strings.ToLower(stderr.String()), "no such") {
			return nil, nil
		}
		return nil, fmt.Errorf("docker inspect %s: %w: %s", name, err, lastLines(stderr.Bytes(), 2))
	}
	rec, err := ParseUpdateRecord(out, project)
	if err != nil || rec == nil || rec.Running {
		return rec, err
	}
	// What the helper said last, from both of its streams.
	logs, cancel := d.command(ctx, listTimeout, "logs", "--tail", "20", name)
	defer cancel()
	if out, err := logs.CombinedOutput(); err == nil {
		rec.LastLine = lastLines(out, 1)
	}
	return rec, nil
}

// ParseUpdateRecord reads the output of `docker inspect` of a helper container. A container
// that carries the name without being the helper of this project is no record.
func ParseUpdateRecord(out []byte, project string) (*UpdateRecord, error) {
	var list []struct {
		State struct {
			Running    bool      `json:"Running"`
			ExitCode   int       `json:"ExitCode"`
			FinishedAt time.Time `json:"FinishedAt"`
		} `json:"State"`
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if err := json.Unmarshal(out, &list); err != nil || len(list) != 1 {
		return nil, fmt.Errorf("docker inspect: unexpected answer (%v)", err)
	}
	c := list[0]
	// The helper that installed this version was started by the version before; before the
	// renames its labels began with v090UpdateLabel or legacyUpdateLabel.
	for _, base := range []string{UpdateLabel, v090UpdateLabel, legacyUpdateLabel} {
		l := c.Config.Labels
		if l[base] != project || l[base+".target"] == "" {
			continue
		}
		return &UpdateRecord{Target: l[base+".target"], Request: l[base+".request"],
			Running: c.State.Running, ExitCode: c.State.ExitCode, Finished: c.State.FinishedAt}, nil
	}
	return nil, nil
}

// WaitUpdate returns when the helper container of the compose project has ended, or ctx has.
func (d Docker) WaitUpdate(ctx context.Context, project string) error {
	cmd, cancel := d.command(ctx, 0, "wait", updateName(project))
	defer cancel()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker wait %s: %w: %s", updateName(project), err, lastLines(out, 2))
	}
	return nil
}

// ServiceContainer is one container of a compose project: its service, the image name the
// service runs, the ID of that image and the commit the image says it was built from.
type ServiceContainer struct {
	Service, ImageName, Image, Revision string
}

// ProjectServices lists the containers of a compose project, one per service.
func (d Docker) ProjectServices(ctx context.Context, project string) ([]ServiceContainer, error) {
	ids, err := d.output(ctx, listTimeout, "ps", "-a", "--quiet", "--filter", "label=com.docker.compose.project="+project)
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w", err)
	}
	if len(strings.Fields(string(ids))) == 0 {
		return nil, nil
	}
	out, err := d.output(ctx, listTimeout, append([]string{"inspect", "--type", "container"}, strings.Fields(string(ids))...)...)
	if err != nil {
		return nil, fmt.Errorf("docker inspect: %w", err)
	}
	return ParseProjectServices(out)
}

// ParseProjectServices reads the output of `docker inspect` of a project's containers. A
// service with more than one container (a one-off run) counts once.
func ParseProjectServices(out []byte) ([]ServiceContainer, error) {
	var list []struct {
		Image  string `json:"Image"`
		Config struct {
			Image  string            `json:"Image"`
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("docker inspect: unexpected answer (%v)", err)
	}
	seen := map[string]bool{}
	var all []ServiceContainer
	for _, c := range list {
		s := c.Config.Labels["com.docker.compose.service"]
		if s == "" || seen[s] || c.Config.Labels["com.docker.compose.oneoff"] == "True" {
			continue
		}
		seen[s] = true
		all = append(all, ServiceContainer{Service: s, ImageName: c.Config.Image, Image: c.Image,
			Revision: c.Config.Labels["org.opencontainers.image.revision"]})
	}
	slices.SortFunc(all, func(a, b ServiceContainer) int { return strings.Compare(a.Service, b.Service) })
	return all, nil
}
