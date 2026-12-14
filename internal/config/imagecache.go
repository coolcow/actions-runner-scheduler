package config

import (
	"errors"
	"math"
	"path/filepath"
)

// ImageCache is the node's own cache of Docker Hub images for the Docker daemons of its jobs
// (runner.docker, docs/configuration.md "Image cache"): a pull-through registry mirror that
// keeps the layers jobs pull, so the next job's empty daemon gets them from the node. It never
// grows past MaxGB, and it leaves MinFreeGB free on its disk.
type ImageCache struct {
	// MaxGB is the most the cache keeps on disk, downloads in progress included; the least
	// recently used layers go first when a new one needs room. Required.
	MaxGB float64 `json:"maxGB"`
	// MaxAgeDays removes a layer or manifest that no job pulled for that many days (default 14).
	MaxAgeDays int `json:"maxAgeDays"`
	// MinFreeGB is what the cache always leaves free on its disk, whatever MaxGB allows
	// (default 5): when the disk fills up for other reasons, the cache gives way.
	MinFreeGB *float64 `json:"minFreeGB,omitempty"`
	// Dir is where the cache keeps its files, in the scheduler's container (default
	// /var/lib/arsch/image-cache, in the volume of compose.yml).
	Dir string `json:"dir"`
}

// DefaultImageCacheDir is where the image cache keeps its files unless Dir says otherwise.
const DefaultImageCacheDir = "/var/lib/arsch/image-cache"

func (a *ImageCache) defaults() {
	if a.MaxAgeDays == 0 {
		a.MaxAgeDays = DefaultCacheMaxAgeDays
	}
	if a.MinFreeGB == nil {
		f := float64(DefaultCacheMinFreeGB)
		a.MinFreeGB = &f
	}
	if a.Dir == "" {
		a.Dir = DefaultImageCacheDir
	}
}

func (a *ImageCache) validate(actions *ActionsCache) []error {
	var errs []error
	if !(a.MaxGB > 0) || a.MaxGB > maxCacheGB {
		errs = append(errs, errors.New("imageCache.maxGB is required: the most the cache may keep on disk, in GB (at most 1000000)"))
	}
	if a.MaxAgeDays < 0 {
		errs = append(errs, errors.New("imageCache.maxAgeDays must not be negative"))
	}
	if a.MinFreeGB != nil && (*a.MinFreeGB < 0 || math.IsNaN(*a.MinFreeGB)) {
		errs = append(errs, errors.New("imageCache.minFreeGB must not be negative"))
	}
	if !filepath.IsAbs(a.Dir) || filepath.Clean(a.Dir) == "/" {
		errs = append(errs, errors.New("imageCache.dir must be an absolute path below /"))
	}
	if actions != nil && filepath.Clean(a.Dir) == filepath.Clean(actions.Dir) {
		errs = append(errs, errors.New("imageCache.dir must not be actionsCache.dir: each cache cleans up its own directory"))
	}
	return errs
}

// MaxBytes is MaxGB in bytes.
func (a *ImageCache) MaxBytes() int64 { return int64(a.MaxGB * 1e9) }

// MinFreeBytes is MinFreeGB in bytes.
func (a *ImageCache) MinFreeBytes() int64 {
	if a.MinFreeGB == nil {
		return DefaultCacheMinFreeGB * 1e9
	}
	return int64(*a.MinFreeGB * 1e9)
}
