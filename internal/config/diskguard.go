package config

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
)

// DiskGuard keeps the disk that holds Docker's data from filling up (docs/disk-guard.md): when
// less than MinFree is free, the scheduler cleans up in steps until TargetFree is free again.
// It is on unless Off is set; a host.json without diskGuard gets the defaults.
type DiskGuard struct {
	// Off switches the guard off; the node then needs a cleanup of its own (cron).
	Off bool `json:"off,omitempty"`
	// MinFree starts a cleanup when less is free: a size ("15GB") or a share of the disk
	// ("10%"). Default 10%.
	MinFree string `json:"minFree,omitempty"`
	// TargetFree is where a cleanup stops: as MinFree, at least MinFree. Default 20%.
	TargetFree string `json:"targetFree,omitempty"`
	// Path is a directory in the scheduler's container on the disk of Docker's data; its free
	// space is measured. Default /var/lib/arsch, the scheduler's volume, which Docker keeps there.
	Path string `json:"path,omitempty"`
	// KeepImages are image repositories (without tag) that the guard never removes, on top of
	// the images of the node's classes.
	KeepImages []string `json:"keepImages,omitempty"`
}

// Defaults of DiskGuard.
const (
	DefaultDiskMinFree    = "10%"
	DefaultDiskTargetFree = "20%"
	DefaultDiskPath       = "/var/lib/arsch"
)

func (g *DiskGuard) defaults() {
	if g.MinFree == "" {
		g.MinFree = DefaultDiskMinFree
	}
	if g.TargetFree == "" {
		g.TargetFree = DefaultDiskTargetFree
	}
	if g.Path == "" {
		// StateDir: /var/lib/arsch (DefaultDiskPath), on a Windows node an absolute path there.
		g.Path = StateDir
	}
}

// Amount is a size in bytes or a share of the disk.
type Amount struct {
	Bytes   int64
	Percent float64
}

// Of is the amount on a disk of total bytes.
func (a Amount) Of(total int64) int64 {
	if a.Percent > 0 {
		return int64(float64(total) * a.Percent / 100)
	}
	return a.Bytes
}

// String is the amount as it is written in host.json.
func (a Amount) String() string {
	if a.Percent > 0 {
		return strconv.FormatFloat(a.Percent, 'f', -1, 64) + "%"
	}
	return strconv.FormatFloat(float64(a.Bytes)/1e9, 'f', -1, 64) + "GB"
}

// ParseAmount reads "10%", "15GB", "500MB" or "1TB" (decimal units, as Docker shows them).
func ParseAmount(s string) (Amount, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	num := func(v string) (float64, error) {
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("%q: a size such as 15GB or a share such as 10%%", s)
		}
		return f, nil
	}
	if p, ok := strings.CutSuffix(t, "%"); ok {
		f, err := num(p)
		if err != nil {
			return Amount{}, err
		}
		if f >= 100 {
			return Amount{}, fmt.Errorf("%q: a share below 100%%", s)
		}
		return Amount{Percent: f}, nil
	}
	for _, u := range []struct {
		suffix string
		bytes  float64
	}{{"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}} {
		if v, ok := strings.CutSuffix(t, u.suffix); ok {
			f, err := num(v)
			if err != nil {
				return Amount{}, err
			}
			if f*u.bytes > 1e18 {
				return Amount{}, fmt.Errorf("%q: too large", s)
			}
			return Amount{Bytes: int64(f * u.bytes)}, nil
		}
	}
	return Amount{}, fmt.Errorf("%q: a size such as 15GB or a share such as 10%%", s)
}

// Thresholds are MinFree and TargetFree, read.
func (g *DiskGuard) Thresholds() (minFree, targetFree Amount) {
	minFree, _ = ParseAmount(g.MinFree)
	targetFree, _ = ParseAmount(g.TargetFree)
	return minFree, targetFree
}

func (g *DiskGuard) validate() []error {
	var errs []error
	lo, err := ParseAmount(g.MinFree)
	if err != nil {
		errs = append(errs, fmt.Errorf("diskGuard.minFree %w", err))
	}
	hi, err2 := ParseAmount(g.TargetFree)
	if err2 != nil {
		errs = append(errs, fmt.Errorf("diskGuard.targetFree %w", err2))
	}
	if err == nil && err2 == nil && (lo.Percent > 0) == (hi.Percent > 0) &&
		(hi.Percent < lo.Percent || hi.Bytes < lo.Bytes) {
		errs = append(errs, errors.New("diskGuard.targetFree must be at least minFree"))
	}
	if !filepath.IsAbs(g.Path) {
		errs = append(errs, errors.New("diskGuard.path must be an absolute path"))
	}
	for _, r := range g.KeepImages {
		if strings.TrimSpace(r) == "" || strings.ContainsAny(r, " @") {
			errs = append(errs, fmt.Errorf("diskGuard.keepImages: %q is no image repository", r))
		}
	}
	return errs
}

// Guard is the node's disk guard with its defaults, nil when it is off.
func (h *Host) Guard() *DiskGuard {
	if h.DiskGuard != nil && h.DiskGuard.Off {
		return nil
	}
	g := DiskGuard{}
	if h.DiskGuard != nil {
		g = *h.DiskGuard
	}
	g.defaults()
	return &g
}
