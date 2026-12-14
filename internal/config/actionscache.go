package config

import (
	"errors"
	"math"
	"path/filepath"
)

// ActionsCache is the node's own Actions cache (docs/actions-cache.md): actions/cache and the
// caches of the setup actions of classes with ActionsCache land on the node's disk instead of
// at GitHub. It never grows past MaxGB, and it leaves MinFreeGB free on its disk.
type ActionsCache struct {
	// MaxGB is the most the cache keeps on disk, uploads in progress included; the least
	// recently used entries go first when a new one needs room. Required.
	MaxGB float64 `json:"maxGB"`
	// MaxAgeDays removes an entry that nobody restored for that many days (default 14).
	MaxAgeDays int `json:"maxAgeDays"`
	// MinFreeGB is what the cache always leaves free on its disk, whatever MaxGB allows
	// (default 5): when the disk fills up for other reasons, the cache gives way.
	MinFreeGB *float64 `json:"minFreeGB,omitempty"`
	// Dir is where the cache keeps its files, in the scheduler's container (default
	// /var/lib/arsch/actions-cache, in the volume of compose.yml).
	Dir string `json:"dir"`
}

// maxCacheGB keeps MaxBytes far from overflowing.
const maxCacheGB = 1e6

// Defaults of ActionsCache.
const (
	DefaultCacheMaxAgeDays = 14
	DefaultCacheMinFreeGB  = 5
	DefaultCacheDir        = "/var/lib/arsch/actions-cache"
)

func (a *ActionsCache) defaults() {
	if a.MaxAgeDays == 0 {
		a.MaxAgeDays = DefaultCacheMaxAgeDays
	}
	if a.MinFreeGB == nil {
		f := float64(DefaultCacheMinFreeGB)
		a.MinFreeGB = &f
	}
	if a.Dir == "" {
		a.Dir = DefaultCacheDir
	}
}

func (a *ActionsCache) validate() []error {
	var errs []error
	if !(a.MaxGB > 0) || a.MaxGB > maxCacheGB {
		errs = append(errs, errors.New("actionsCache.maxGB is required: the most the cache may keep on disk, in GB (at most 1000000)"))
	}
	if a.MaxAgeDays < 0 {
		errs = append(errs, errors.New("actionsCache.maxAgeDays must not be negative"))
	}
	if a.MinFreeGB != nil && (*a.MinFreeGB < 0 || math.IsNaN(*a.MinFreeGB)) {
		errs = append(errs, errors.New("actionsCache.minFreeGB must not be negative"))
	}
	if !filepath.IsAbs(a.Dir) || filepath.Clean(a.Dir) == "/" {
		errs = append(errs, errors.New("actionsCache.dir must be an absolute path below /"))
	}
	return errs
}

// MaxBytes is MaxGB in bytes.
func (a *ActionsCache) MaxBytes() int64 { return int64(a.MaxGB * 1e9) }

// MinFreeBytes is MinFreeGB in bytes.
func (a *ActionsCache) MinFreeBytes() int64 {
	if a.MinFreeGB == nil {
		return DefaultCacheMinFreeGB * 1e9
	}
	return int64(*a.MinFreeGB * 1e9)
}

// UsesActionsCache says whether the runners of the class use the node's Actions cache: the class
// asks for it and the node has one.
func (h *Host) UsesActionsCache(c Class) bool { return c.ActionsCache && h.ActionsCache != nil }
