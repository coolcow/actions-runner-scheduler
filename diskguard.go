package main

import (
	"context"
	"log/slog"
	"strconv"
	"syscall"
	"time"

	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/diskguard"
	"github.com/coolcow/arsch/internal/runtime"
)

// diskGuardEvery is how often the disk guard measures the disk.
const diskGuardEvery = time.Minute

// newDiskGuard is the node's disk guard (docs/disk-guard.md), nil when host.json switches it
// off. It keeps the images of the node's classes and keepImages, and shrinks the node's Actions
// cache (shrink, nil without one) last.
func newDiskGuard(host *config.Host, docker runtime.Docker, shrink func(int64) int64, log *slog.Logger) *diskguard.Guard {
	g := host.Guard()
	if g == nil {
		return nil
	}
	lo, hi := g.Thresholds()
	keep := append([]string{}, g.KeepImages...)
	for _, c := range host.Classes {
		keep = append(keep, c.Runner.Image)
		if d := c.Runner.Docker; d != nil {
			keep = append(keep, d.Image)
		}
	}
	guard := &diskguard.Guard{
		Path:       g.Path,
		MinFree:    lo.Of,
		TargetFree: hi.Of,
		Disk:       func() (int64, int64, error) { return diskSpace(g.Path) },
		Docker:     docker,
		Keep:       keep,
		Cooldown:   10 * time.Minute,
		Log:        log,
	}
	if shrink != nil {
		guard.Cache = shrink
	}
	return guard
}

// watchDisk lets the guard check the disk every minute.
func watchDisk(ctx context.Context, g *diskguard.Guard) {
	tick := time.NewTicker(diskGuardEvery)
	defer tick.Stop()
	for {
		g.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// diskSpace is what an unprivileged process may still write on the disk of path, and the
// disk's size.
func diskSpace(path string) (free, total int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := int64(st.Bsize) //nolint:unconvert // the field types differ between platforms
	return int64(st.Bavail) * bs, int64(st.Blocks) * bs, nil
}

// describeDiskGuard is what -check says about the guard: its thresholds and the disk now.
func describeDiskGuard(g *config.DiskGuard) string {
	lo, hi := g.Thresholds()
	s := "disk guard     cleans up below " + lo.String() + " free, until " + hi.String() + " is free, measured at " + g.Path
	if free, total, err := diskSpace(g.Path); err == nil {
		s += " (now " + gbString(free) + " of " + gbString(total) + " free)"
	} else {
		s += " (cannot measure it here: " + err.Error() + ")"
	}
	return s + "\n"
}

func gbString(b int64) string { return strconv.FormatFloat(float64(b/1e8)/10, 'f', -1, 64) + " GB" }
