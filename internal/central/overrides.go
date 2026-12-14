package central

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"

	"github.com/coolcow/arsch/internal/override"
)

const overridesFile = "overrides.json"

// OverrideFile is the priority overrides the coordinator keeps (docs/overrides.md), in
// overrides.json of the store, with its last versions in the history like the configuration.
// It reads and writes like the override file at GitHub (override.Source), so the REST API
// changes either the same way.
type OverrideFile struct{ s *Store }

// Overrides is the store's override file.
func (s *Store) Overrides() *OverrideFile { return &OverrideFile{s} }

// version names a state of the file, as a blob SHA does at GitHub; "" is no file.
func version(raw []byte) string {
	if raw == nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func (f *OverrideFile) path() string { return filepath.Join(f.s.Dir, overridesFile) }

// Version names the state of the file the nodes read (the ETag at override.HostPath): "0" while
// there is none.
func (f *OverrideFile) Version() string {
	_, v, err := f.Get(context.Background())
	if err != nil {
		return ""
	}
	return cmp.Or(v, "0")
}

// Get returns the file and its version; without a file, nothing and "".
func (f *OverrideFile) Get(context.Context) ([]byte, string, error) {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	raw, err := read(f.path())
	if errors.Is(err, ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return raw, version(raw), nil
}

// Put replaces the file when its version is still the one Get returned, else it fails with
// override.ErrConflict. The message says in the history who changed it and how.
func (f *OverrideFile) Put(_ context.Context, content []byte, sha, message string) error {
	if _, err := override.Parse(content); err != nil {
		return err
	}
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	old, err := read(f.path())
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if version(old) != sha {
		return override.ErrConflict
	}
	by := strings.Join(strings.Fields(message), " ")
	if r := []rune(by); len(r) > 300 {
		by = string(r[:300])
	}
	return f.s.write(f.path(), "overrides", bytes.TrimSpace(content), by)
}
