// Package diskguard keeps the disk of a node's Docker data from filling up
// (docs/disk-guard.md). Every check reads the disk's free space; below the minimum it cleans up
// in steps, from what nobody needs to what only costs a download, and stops as soon as the
// target is free again. It never touches running jobs, volumes or the images of the node's
// classes.
package diskguard

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Steps of a cleanup, in their order.
const (
	// StepLeftovers: stopped containers of runners and their Docker daemons, dangling images,
	// build cache unused for a day.
	StepLeftovers = "leftovers"
	// StepBuildCache: the whole build cache.
	StepBuildCache = "build-cache"
	// StepImages: images no container uses, oldest first, one by one.
	StepImages = "images"
	// StepActionsCache: the node's caches (image cache, then Actions cache) give up their least recently used entries.
	StepActionsCache = "actions-cache"
)

// Image is an image Docker keeps.
type Image struct {
	ID string
	// Ref is how it is removed: repository:tag, or the ID when it has no tag.
	Ref        string
	Repository string
	Created    time.Time
}

// Docker is what the guard asks of Docker (runtime.Docker).
type Docker interface {
	// RemoveLeftovers removes stopped runner and daemon containers, dangling images and build
	// cache unused for a day.
	RemoveLeftovers(ctx context.Context) error
	// PruneBuildCache removes the whole build cache that no build uses now.
	PruneBuildCache(ctx context.Context) error
	// UnusedImages lists the images that no container, running or stopped, uses.
	UnusedImages(ctx context.Context) ([]Image, error)
	// RemoveImage removes one image (never forced: Docker keeps an image in use).
	RemoveImage(ctx context.Context, ref string) error
}

// Disk measures the disk: what an unprivileged process may still write, and its size.
type Disk func() (free, total int64, err error)

// Shrinker is the node's Actions cache: it removes its least recently used entries until it
// freed at least n bytes or holds none, and says how much it freed.
type Shrinker func(n int64) int64

// Step is one step of a cleanup.
type Step struct {
	Name string `json:"name"`
	// FreedBytes is what the disk gained during the step.
	FreedBytes int64 `json:"freedBytes"`
	// Removed counts the images the step removed (images only).
	Removed int    `json:"removed,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Cleanup is one cleanup: when, the free space before and after, and its steps.
type Cleanup struct {
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	FreeBefore int64     `json:"freeBefore"`
	FreeAfter  int64     `json:"freeAfter"`
	// Reached: the target was free again at the end.
	Reached bool   `json:"reached"`
	Steps   []Step `json:"steps"`
}

// Stats is the guard's state, for the page, the API and the metrics.
type Stats struct {
	// Path is where the free space is measured.
	Path       string `json:"path"`
	TotalBytes int64  `json:"totalBytes"`
	FreeBytes  int64  `json:"freeBytes"`
	// MinFreeBytes starts a cleanup when less is free; TargetFreeBytes is where it stops.
	MinFreeBytes    int64 `json:"minFreeBytes"`
	TargetFreeBytes int64 `json:"targetFreeBytes"`
	// Cleanups and FreedBytes count since the scheduler started.
	Cleanups   int64    `json:"cleanups"`
	FreedBytes int64    `json:"freedBytes"`
	Last       *Cleanup `json:"lastCleanup,omitempty"`
	// Error says why the disk could not be measured at the last check.
	Error string `json:"error,omitempty"`
}

// Guard checks the disk and cleans up.
type Guard struct {
	Path string
	// MinFree and TargetFree give the thresholds for a disk of total bytes.
	MinFree, TargetFree func(total int64) int64
	Disk                Disk
	Docker              Docker
	// Cache is the node's Actions cache, nil when it has none.
	Cache Shrinker
	// Keep are image repositories that stay (the classes' images and keepImages). An entry
	// with * is a pattern on repository:tag instead, where * stands for any text ("*:local").
	Keep []string
	// Cooldown is how long the guard waits after a cleanup that did not reach the target
	// before it tries again, unless the disk fills further.
	Cooldown time.Duration
	Log      *slog.Logger
	Now      func() time.Time

	mu    sync.Mutex
	stats Stats
	// lastMiss and missFree: when a cleanup last fell short, and what was free then.
	lastMiss time.Time
	missFree int64
}

func (g *Guard) now() time.Time {
	if g.Now == nil {
		return time.Now()
	}
	return g.Now()
}

// Stats is the guard's state now.
func (g *Guard) Stats() Stats {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.stats
	if st.Last != nil {
		last := *st.Last
		last.Steps = slices.Clone(last.Steps)
		st.Last = &last
	}
	return st
}

// thresholds are the minimum and the target for a disk of total bytes; the target is never
// below the minimum.
func (g *Guard) thresholds(total int64) (lo, hi int64) {
	lo, hi = g.MinFree(total), g.TargetFree(total)
	return lo, max(lo, hi)
}

// Check measures the disk once and cleans up when less than the minimum is free. It returns the
// cleanup it made, nil when none was needed.
func (g *Guard) Check(ctx context.Context) *Cleanup {
	free, total, err := g.Disk()
	g.mu.Lock()
	g.stats.Path = g.Path
	if err != nil {
		again := g.stats.Error == err.Error()
		g.stats.Error = err.Error()
		g.mu.Unlock()
		if !again { // once, not every minute
			g.Log.Warn("disk not measured: the disk guard does nothing until it can", "path", g.Path, "error", err)
		}
		return nil
	}
	lo, hi := g.thresholds(total)
	g.stats.Error, g.stats.FreeBytes, g.stats.TotalBytes = "", free, total
	g.stats.MinFreeBytes, g.stats.TargetFreeBytes = lo, hi
	// After a cleanup that fell short, wait, unless the disk fills further.
	waiting := !g.lastMiss.IsZero() && g.now().Sub(g.lastMiss) < g.Cooldown && free >= g.missFree
	g.mu.Unlock()
	if free >= lo || waiting {
		return nil
	}

	c := &Cleanup{Start: g.now(), FreeBefore: free}
	g.Log.Warn("disk low: cleaning up", "path", g.Path, "freeGB", gb(free), "minFreeGB", gb(lo), "targetFreeGB", gb(hi))
	reached := func() bool { return free >= hi }
	measure := func() {
		if f, _, err := g.Disk(); err == nil {
			free = f
		}
	}
	step := func(name string, run func() (removed int, err error)) {
		if reached() || ctx.Err() != nil {
			return
		}
		before := free
		removed, err := run()
		measure()
		s := Step{Name: name, FreedBytes: max(0, free-before), Removed: removed}
		if err != nil {
			s.Error = err.Error()
			g.Log.Warn("disk cleanup step failed", "step", name, "error", err)
		}
		c.Steps = append(c.Steps, s)
	}
	step(StepLeftovers, func() (int, error) { return 0, g.Docker.RemoveLeftovers(ctx) })
	step(StepBuildCache, func() (int, error) { return 0, g.Docker.PruneBuildCache(ctx) })
	step(StepImages, func() (int, error) { return g.removeImages(ctx, measure, reached) })
	if g.Cache != nil {
		step(StepActionsCache, func() (int, error) {
			g.Cache(hi - free)
			return 0, nil
		})
	}
	c.End, c.FreeAfter, c.Reached = g.now(), free, reached()

	g.mu.Lock()
	g.stats.FreeBytes = free
	g.stats.Cleanups++
	g.stats.FreedBytes += max(0, free-c.FreeBefore)
	g.stats.Last = c
	if c.Reached {
		g.lastMiss = time.Time{}
	} else {
		g.lastMiss, g.missFree = c.End, free
	}
	g.mu.Unlock()
	if c.Reached {
		g.Log.Info("disk cleaned up", "freeGB", gb(free), "freedGB", gb(free-c.FreeBefore), "steps", stepNames(c.Steps))
	} else {
		g.Log.Warn("disk still low after cleaning up all it may: something else fills it", "freeGB", gb(free),
			"targetFreeGB", gb(hi), "freedGB", gb(free-c.FreeBefore), "retryIn", g.Cooldown)
	}
	return c
}

// removeImages removes unused images, oldest first, until the target is free.
func (g *Guard) removeImages(ctx context.Context, measure func(), reached func() bool) (int, error) {
	images, err := g.Docker.UnusedImages(ctx)
	if err != nil {
		return 0, err
	}
	keep := map[string]bool{}
	var patterns []string
	for _, r := range g.Keep {
		if strings.Contains(r, "*") {
			patterns = append(patterns, r)
		} else {
			keep[Repository(r)] = true
		}
	}
	sort.SliceStable(images, func(i, j int) bool { return images[i].Created.Before(images[j].Created) })
	removed := 0
	var failed []string
	for _, im := range images {
		if reached() || ctx.Err() != nil {
			break
		}
		if im.Repository != "" && (keep[Repository(im.Repository)] || slices.ContainsFunc(patterns, func(p string) bool { return Matches(p, im.Ref) })) {
			continue
		}
		if err := g.Docker.RemoveImage(ctx, im.Ref); err != nil {
			failed = append(failed, im.Ref)
			continue
		}
		removed++
		measure()
	}
	if len(failed) > 0 {
		return removed, fmt.Errorf("%d images not removed (in use or still tagged): %s", len(failed), strings.Join(first(failed, 3), ", "))
	}
	return removed, nil
}

// Repository is an image reference without tag or digest, in the short form Docker lists
// (docker.io/library/ dropped): "docker:29-dind" and "docker.io/library/docker" are both
// "docker".
func Repository(ref string) string {
	r, _, _ := strings.Cut(ref, "@")
	if i := strings.LastIndex(r, ":"); i > strings.LastIndex(r, "/") {
		r = r[:i]
	}
	r = strings.TrimPrefix(r, "docker.io/")
	r = strings.TrimPrefix(r, "index.docker.io/")
	return strings.TrimPrefix(r, "library/")
}

// Matches says whether ref (repository:tag) fits pattern, where * stands for any text, "/"
// and ":" included: "*:local" fits every image tagged local, "ghcr.io/example-org/*" every
// image of that owner.
func Matches(pattern, ref string) bool {
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(ref, parts[0]) {
		return false
	}
	ref = ref[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(ref, p)
		if i < 0 {
			return false
		}
		ref = ref[i+len(p):]
	}
	return len(parts) > 1 && strings.HasSuffix(ref, last)
}

func first(s []string, n int) []string { return s[:min(n, len(s))] }

func gb(b int64) float64 { return float64(b/1e7) / 100 }

func stepNames(steps []Step) []string {
	n := make([]string, len(steps))
	for i, s := range steps {
		n[i] = s.Name
	}
	return n
}
