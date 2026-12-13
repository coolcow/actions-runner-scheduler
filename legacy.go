package main

import (
	"errors"
	"io/fs"
	"os"
	"strings"
)

// configDir is where the images look for their configuration; legacyConfigDir is where the
// compose files before the rename mount it. A machine that updates from such a version keeps its
// compose file, so its new image finds the configuration there.
const (
	configDir       = "/etc/actions-runner-scheduler/"
	legacyConfigDir = "/etc/self-hosted-runner-scheduler/"
)

// legacyPath returns the configuration at legacyConfigDir when path names one in configDir that
// does not exist there; any other path stays as it is.
func legacyPath(path string) string { return legacyPathIn(path, configDir, legacyConfigDir) }

func legacyPathIn(path, dir, legacyDir string) string {
	rest, ok := strings.CutPrefix(path, dir)
	if !ok {
		return path
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return path
	}
	if _, err := os.Stat(legacyDir + rest); err == nil {
		return legacyDir + rest
	}
	return path
}
