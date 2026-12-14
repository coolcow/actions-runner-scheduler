// Package central keeps the configuration of the machines in the overview (README.md
// "Configure in one place"): one host.json per machine without its local settings, and one file
// of classes shared by all, each with its last versions to go back to.
package central

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coolcow/arsch/internal/config"
)

// ErrNotFound: the overview keeps no configuration for that machine.
var ErrNotFound = errors.New("no configuration for this machine")

// ErrExists: a machine offered its host.json, but the overview already keeps one for it.
var ErrExists = errors.New("the overview already keeps a configuration for this machine")

// Store is a directory: hosts/<name>.json, classes.json, and history/ with the versions before.
type Store struct {
	Dir string
	// Keep is how many earlier versions of each file stay (default 20).
	Keep int
	Now  func() time.Time
	// OnChange, when set, is called after each change of a file, outside the store's lock
	// (the coordinator wakes the nodes' polls with it). Set it before the first change.
	OnChange func()
	mu       sync.Mutex
}

// Version is one earlier state of a file.
type Version struct {
	At  time.Time       `json:"at"`
	By  string          `json:"by"`
	Doc json.RawMessage `json:"doc"`
}

const classesFile = "classes.json"

var hostName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Open makes sure the directory is there and writable.
func Open(dir string) (*Store, error) {
	s := &Store{Dir: dir}
	for _, d := range []string{dir, filepath.Join(dir, "hosts"), filepath.Join(dir, "history")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("central config: %w", err)
		}
	}
	probe := filepath.Join(dir, ".write-test")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		return nil, fmt.Errorf("central config: %s is not writable: %w", dir, err)
	}
	_ = os.Remove(probe)
	return s, nil
}

func (s *Store) hostPath(name string) (string, error) {
	if !hostName.MatchString(name) {
		return "", fmt.Errorf("%q is no machine name", name)
	}
	return filepath.Join(s.Dir, "hosts", name+".json"), nil
}

func read(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

// Host is the configuration the overview keeps for a machine, or ErrNotFound.
func (s *Store) Host(name string) ([]byte, error) {
	p, err := s.hostPath(name)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return read(p)
}

// Classes is the file of shared classes, or nil when there is none.
func (s *Store) Classes() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := read(filepath.Join(s.Dir, classesFile))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return b, err
}

// Hosts lists the machines the overview keeps a configuration for.
func (s *Store) Hosts() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, "hosts"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".json"); ok && hostName.MatchString(n) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names, nil
}

// probe is the local part of a machine, to check a configuration as that machine would read it.
func probe(name string) *config.Host {
	return &config.Host{Name: name, Report: &config.Report{URL: "https://overview.invalid/api/report"},
		Central: &config.Central{HostAccess: true}}
}

// Check validates a machine's configuration with the shared classes, as the machine will read it.
func Check(name string, doc, classes []byte) error {
	if !hostName.MatchString(name) {
		return fmt.Errorf("%q is no machine name", name)
	}
	_, err := probe(name).FromOverview(doc, classes)
	return err
}

// PutHost keeps a new configuration for a machine, after checking it; by says who changed it.
func (s *Store) PutHost(name string, doc []byte, by string) error {
	return s.putHost(name, doc, by, false)
}

// Adopt keeps the host.json a machine offers (without its local settings) when the overview has
// no configuration for it yet, else ErrExists.
func (s *Store) Adopt(name string, hostJSON []byte) error {
	doc, err := config.WithoutLocalKeys(hostJSON)
	if err != nil {
		return err
	}
	return s.putHost(name, doc, "taken over from the machine "+name, true)
}

func (s *Store) putHost(name string, doc []byte, by string, onlyNew bool) error {
	p, err := s.hostPath(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if onlyNew {
		if _, err := os.Stat(p); err == nil {
			return ErrExists
		}
	}
	classes, err := read(filepath.Join(s.Dir, classesFile))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err := Check(name, doc, classes); err != nil {
		return err
	}
	return s.write(p, "hosts-"+name, doc, by)
}

// PutClasses keeps a new file of shared classes, after checking it and every machine's
// configuration with it.
func (s *Store) PutClasses(doc []byte, by string) error {
	if err := config.CheckSharedClasses(doc); err != nil {
		return err
	}
	names, err := s.Hosts()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range names {
		p, _ := s.hostPath(n)
		h, err := read(p)
		if err != nil {
			return err
		}
		if err := Check(n, h, doc); err != nil {
			return fmt.Errorf("machine %s would no longer work: %w", n, err)
		}
	}
	return s.write(filepath.Join(s.Dir, classesFile), "classes", doc, by)
}

// write replaces a file atomically and keeps the version before it in the history.
func (s *Store) write(path, history string, doc []byte, by string) error {
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, doc, "", "  "); err != nil {
		return err
	}
	pretty.WriteByte('\n')
	if old, err := os.ReadFile(path); err == nil {
		if bytes.Equal(old, pretty.Bytes()) {
			return nil
		}
		if err := s.remember(history, old); err != nil {
			return err
		}
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, pretty.Bytes(), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if s.OnChange != nil {
		go s.OnChange()
	}
	return s.note(history, by)
}

// remember moves the state before a change into the history and drops what is beyond Keep.
func (s *Store) remember(history string, old []byte) error {
	dir := filepath.Join(s.Dir, "history", history)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	by, at := "", time.Time{}
	if b, err := os.ReadFile(filepath.Join(dir, "current-by")); err == nil {
		_ = json.Unmarshal(b, &struct {
			By *string    `json:"by"`
			At *time.Time `json:"at"`
		}{&by, &at})
	}
	raw, err := json.Marshal(Version{At: at, By: by, Doc: json.RawMessage(bytes.TrimSpace(old))})
	if err != nil {
		return err
	}
	name := s.now().UTC().Format("20060102T150405.000000000Z") + ".json"
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		return err
	}
	keep := s.Keep
	if keep <= 0 {
		keep = 20
	}
	entries, err := s.versions(dir)
	if err != nil {
		return err
	}
	for len(entries) > keep {
		_ = os.Remove(filepath.Join(dir, entries[0]))
		entries = entries[1:]
	}
	return nil
}

// note records who made the state now in force, for the history entry it becomes later.
func (s *Store) note(history, by string) error {
	dir := filepath.Join(s.Dir, "history", history)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, _ := json.Marshal(map[string]any{"by": by, "at": s.now().UTC()})
	return os.WriteFile(filepath.Join(dir, "current-by"), raw, 0o600)
}

func (s *Store) versions(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

// History is the versions before the current one of a machine's configuration (name) or of the
// shared classes (name ""), newest first.
func (s *Store) History(name string) ([]Version, error) {
	h := "classes"
	if name != "" {
		if !hostName.MatchString(name) {
			return nil, fmt.Errorf("%q is no machine name", name)
		}
		h = "hosts-" + name
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.Dir, "history", h)
	names, err := s.versions(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Version
	for _, n := range slices.Backward(names) {
		raw, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return nil, err
		}
		var v Version
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// Effective is what a machine reads: its configuration, the shared classes when it uses them,
// and a version that changes whenever either changes.
func (s *Store) Effective(name string) (doc, classes []byte, version string, err error) {
	if doc, err = s.Host(name); err != nil {
		return nil, nil, "", err
	}
	if classes, err = s.Classes(); err != nil {
		return nil, nil, "", err
	}
	sum := sha256.New()
	sum.Write(doc)
	sum.Write([]byte{0})
	sum.Write(classes)
	return doc, classes, hex.EncodeToString(sum.Sum(nil))[:16], nil
}

// HostClasses are the classes of a machine's configuration (by name and repository), and whether
// the configuration names them all: a catalog read from a repository is not known here.
func (s *Store) HostClasses(name string) ([]config.Class, bool, error) {
	doc, classes, _, err := s.Effective(name)
	if err != nil {
		return nil, false, err
	}
	h, err := probe(name).FromOverview(doc, classes)
	if err != nil {
		return nil, false, err
	}
	return h.Classes, h.Catalog == nil, nil
}

// HostRepos are the repositories (owner/repo, lower case) a machine whose configuration the
// coordinator keeps may ask GitHub tokens for: runners for the repositories of its classes, read
// for its override file, class catalog and update source. ErrNotFound when the coordinator
// keeps no configuration for it.
func (s *Store) HostRepos(name string) (runners, read map[string]bool, err error) {
	doc, classes, _, err := s.Effective(name)
	if err != nil {
		return nil, nil, err
	}
	h, err := probe(name).FromOverview(doc, classes)
	if err != nil {
		return nil, nil, err
	}
	runners, read = map[string]bool{}, map[string]bool{}
	for _, c := range h.Classes {
		runners[strings.ToLower(strings.Trim(strings.TrimPrefix(c.Repo, "https://github.com"), "/"))] = true
	}
	for _, r := range []string{overridesRepo(h), catalogRepo(h), updateRepo(h)} {
		if r != "" {
			read[strings.ToLower(r)] = true
		}
	}
	return runners, read, nil
}

func overridesRepo(h *config.Host) string {
	if h.Overrides == nil {
		return ""
	}
	return h.Overrides.Repo
}

func catalogRepo(h *config.Host) string {
	if h.Catalog == nil {
		return ""
	}
	return h.Catalog.Repo
}

func updateRepo(h *config.Host) string {
	if h.Update == nil {
		return ""
	}
	return h.Update.Repo
}
