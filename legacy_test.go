package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyPath(t *testing.T) {
	root := t.TempDir()
	dir, old := filepath.Join(root, "new")+"/", filepath.Join(root, "old")+"/"
	for _, d := range []string{dir, old} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(old+"host.json", []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Only in the old place: the compose file of a version before the rename mounts it there.
	if got := legacyPathIn(dir+"host.json", dir, old); got != old+"host.json" {
		t.Errorf("got %q", got)
	}
	// In the new place, in neither, or somewhere else: the path stays.
	if err := os.WriteFile(dir+"view.json", []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir + "view.json", dir + "missing.json", "host.json", "/srv/host.json", ""} {
		if got := legacyPathIn(p, dir, old); got != p {
			t.Errorf("%q became %q", p, got)
		}
	}
	if legacyPath("host.json") != "host.json" {
		t.Error("a relative path changed")
	}
}
