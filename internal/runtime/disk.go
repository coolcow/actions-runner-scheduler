package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/coolcow/arsch/internal/diskguard"
)

// What the disk guard asks of Docker (package diskguard). Nothing here removes a running
// container, a volume of its own or an image that a container uses.

// pruneTimeout bounds one cleanup call: a prune of a large build cache takes a while.
const pruneTimeout = 10 * time.Minute

// leftoverAge is how old a stopped container of the scheduler must be before the guard removes
// it: a runner that is being started now is "created" for a moment.
const leftoverAge = time.Hour

var _ diskguard.Docker = Docker{}

func (d Docker) run(ctx context.Context, limit time.Duration, args ...string) error {
	cmd, cancel := d.command(ctx, limit, args...)
	defer cancel()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker %s: %w: %s", strings.Join(args[:min(2, len(args))], " "), err, lastLines(out, 2))
	}
	return nil
}

// RemoveLeftovers removes the scheduler's stopped runner and daemon containers older than an
// hour with their anonymous volumes, dangling images, and build cache unused for a day.
func (d Docker) RemoveLeftovers(ctx context.Context) error {
	var errs []error
	now := time.Now()
	for _, label := range append(labels(), DaemonLabel) {
		out, err := d.output(ctx, listTimeout, "ps", "-a", "--filter", "label="+label,
			"--filter", "status=exited", "--filter", "status=dead", "--filter", "status=created",
			"--format", "{{.Names}}\t{{.CreatedAt}}")
		if err != nil {
			errs = append(errs, fmt.Errorf("docker ps: %w", err))
			continue
		}
		for _, name := range oldContainers(string(out), now.Add(-leftoverAge)) {
			if err := d.remove(ctx, "rm", "-v", name); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if err := d.run(ctx, pruneTimeout, "image", "prune", "-f"); err != nil {
		errs = append(errs, err)
	}
	if err := d.run(ctx, pruneTimeout, "builder", "prune", "-f", "--filter", "until=24h"); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// oldContainers picks the names from `docker ps --format "{{.Names}}\t{{.CreatedAt}}"` of the
// containers created before cut. A time it cannot read counts as new.
func oldContainers(out string, cut time.Time) []string {
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		name, at, ok := strings.Cut(line, "\t")
		if !ok || name == "" {
			continue
		}
		if t, err := parseDockerTime(at); err == nil && t.Before(cut) {
			names = append(names, name)
		}
	}
	return names
}

// parseDockerTime reads the CreatedAt of the docker CLI ("2026-12-14 10:00:00 +0100 CET").
func parseDockerTime(s string) (time.Time, error) {
	f := strings.Fields(s)
	if len(f) < 3 {
		return time.Time{}, fmt.Errorf("time %q", s)
	}
	return time.Parse("2006-01-02 15:04:05 -0700", strings.Join(f[:3], " "))
}

// PruneBuildCache removes all build cache that no build uses now.
func (d Docker) PruneBuildCache(ctx context.Context) error {
	return d.run(ctx, pruneTimeout, "builder", "prune", "-af")
}

// UnusedImages lists the images no container uses, running or stopped.
func (d Docker) UnusedImages(ctx context.Context) ([]diskguard.Image, error) {
	out, err := d.output(ctx, listTimeout, "image", "ls", "--no-trunc",
		"--format", "{{.ID}}\t{{.Repository}}\t{{.Tag}}\t{{.CreatedAt}}")
	if err != nil {
		return nil, fmt.Errorf("docker image ls: %w", err)
	}
	used, err := d.usedImages(ctx)
	if err != nil {
		return nil, err
	}
	return ParseImages(string(out), used), nil
}

// usedImages are the images of all containers, by name as they were started and by ID.
func (d Docker) usedImages(ctx context.Context) (map[string]bool, error) {
	out, err := d.output(ctx, listTimeout, "ps", "-a", "--no-trunc", "--format", "{{.ID}}\t{{.Image}}")
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w", err)
	}
	used := map[string]bool{}
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		id, image, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		ids = append(ids, id)
		used[image] = true
	}
	if len(ids) == 0 {
		return used, nil
	}
	out, err = d.output(ctx, listTimeout, append([]string{"inspect", "--type", "container", "--format", "{{.Image}}"}, ids...)...)
	if err != nil {
		// A container may have gone in between; Docker still refuses to remove an image in use.
		return used, nil
	}
	for _, id := range strings.Fields(string(out)) {
		used[id] = true
	}
	return used, nil
}

// ParseImages reads `docker image ls --no-trunc --format "{{.ID}}\t{{.Repository}}\t{{.Tag}}\t{{.CreatedAt}}"`
// and leaves out the images in used (by ID or by repository:tag).
func ParseImages(out string, used map[string]bool) []diskguard.Image {
	var images []diskguard.Image
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.SplitN(line, "\t", 4)
		if len(f) != 4 || f[0] == "" {
			continue
		}
		id, repo, tag := f[0], f[1], f[2]
		if repo == "<none>" {
			repo = ""
		}
		ref := id
		if repo != "" && tag != "" && tag != "<none>" {
			ref = repo + ":" + tag
		}
		if used[id] || used[ref] || (tag == "latest" && used[repo]) {
			continue
		}
		created, _ := parseDockerTime(f[3])
		images = append(images, diskguard.Image{ID: id, Ref: ref, Repository: repo, Created: created})
	}
	return images
}

// RemoveImage removes one image without force: Docker refuses one that a container uses.
func (d Docker) RemoveImage(ctx context.Context, ref string) error {
	return d.run(ctx, removeTimeout, "image", "rm", ref)
}
