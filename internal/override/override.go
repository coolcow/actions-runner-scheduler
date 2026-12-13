// Package override holds time-limited priority overrides: "give the release priority 1 until
// 15:00", "defer the docs repository until 18:00". They live in one JSON file in a GitHub repository
// (docs/overrides.md), so a session anywhere, a workflow or a person can set them, and
// the history of the file says who changed what. Managers read the file once a minute and apply
// it to their classes before planning; the planner itself stays a pure function.
package override

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/plan"
)

// MaxDuration is the longest an override may run, so a forgotten one cannot stick for good.
const MaxDuration = 7 * 24 * time.Hour

// Override changes priority or exclusivity of some classes until a given time.
type Override struct {
	ID string `json:"id"`
	// Classes (names, on every host) and Repos (owner/repo) select the classes; a class matches
	// when it is in either list.
	Classes []string `json:"classes,omitempty"`
	Repos   []string `json:"repos,omitempty"`
	// Hosts limits the override to these hosts (names from host.json); with neither Classes nor
	// Repos it applies to every class of them.
	Hosts []string `json:"hosts,omitempty"`
	// Priority replaces the configured priority (smaller starts first) when set.
	Priority *int `json:"priority,omitempty"`
	// Exclusive makes the classes exclusive: while they have demand, no other class starts.
	Exclusive bool `json:"exclusive,omitempty"`
	// Pause starts no new runner of the classes; running jobs finish, waiting jobs stay queued
	// and another host with the same class takes new ones.
	Pause bool      `json:"pause,omitempty"`
	Until time.Time `json:"until"`
	By    string    `json:"by"`
	Why   string    `json:"why"`
}

// File is the content of the override file.
type File struct {
	Overrides []Override `json:"overrides"`
	// Invalid names the entries Parse dropped.
	Invalid []string `json:"-"`
}

// Parse decodes the override file. An invalid entry does not invalidate the others: it is
// dropped and named in Invalid, so one typo cannot switch off a running release window.
func Parse(raw []byte) (File, error) {
	var f File
	if len(strings.TrimSpace(string(raw))) == 0 {
		return f, nil
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return File{}, fmt.Errorf("override file: %w", err)
	}
	kept := f.Overrides[:0]
	for _, o := range f.Overrides {
		// The maximum duration is checked when an override is set; here only its shape.
		if err := o.Validate(o.Until.Add(-time.Minute)); err != nil {
			f.Invalid = append(f.Invalid, fmt.Sprintf("%q: %v", o.ID, strings.ReplaceAll(err.Error(), "\n", "; ")))
			continue
		}
		kept = append(kept, o)
	}
	f.Overrides = kept
	return f, nil
}

// Validate checks an override that is to be active at now.
func (o Override) Validate(now time.Time) error {
	var errs []error
	if o.ID == "" {
		errs = append(errs, errors.New("id is required"))
	}
	if len(o.Classes) == 0 && len(o.Repos) == 0 && len(o.Hosts) == 0 {
		errs = append(errs, errors.New("classes, repos or hosts are required"))
	}
	for _, r := range o.Repos {
		if strings.Count(r, "/") != 1 || strings.Contains(r, ":") {
			errs = append(errs, fmt.Errorf("repo %q: owner/repo", r))
		}
	}
	if o.Priority == nil && !o.Exclusive && !o.Pause {
		errs = append(errs, errors.New("priority, exclusive or pause is required"))
	}
	if o.Until.IsZero() {
		errs = append(errs, errors.New("until is required"))
	} else if o.Until.Sub(now) > MaxDuration {
		errs = append(errs, fmt.Errorf("until is more than %s ahead", MaxDuration))
	}
	if strings.TrimSpace(o.By) == "" || strings.TrimSpace(o.Why) == "" {
		errs = append(errs, errors.New("by and why are required"))
	}
	return errors.Join(errs...)
}

// Active returns the overrides that have not ended at now.
func (f File) Active(now time.Time) []Override {
	var out []Override
	for _, o := range f.Overrides {
		if now.Before(o.Until) {
			out = append(out, o)
		}
	}
	return out
}

// Matches says whether the override applies to class name of repository repo (owner/repo) on
// host.
func (o Override) Matches(name, repo, host string) bool {
	if len(o.Hosts) > 0 && !slices.Contains(o.Hosts, host) {
		return false
	}
	if len(o.Classes) == 0 && len(o.Repos) == 0 {
		return true
	}
	for _, c := range o.Classes {
		if c == name {
			return true
		}
	}
	for _, r := range o.Repos {
		if strings.EqualFold(r, repo) {
			return true
		}
	}
	return false
}

// Apply returns the class on host with the active overrides that match it (later entries win)
// and the IDs of those overrides.
func Apply(c plan.Class, repo, host string, active []Override) (plan.Class, []string) {
	var ids []string
	for _, o := range active {
		if !o.Matches(c.Name, repo, host) {
			continue
		}
		if o.Priority != nil {
			c.Priority = *o.Priority
		}
		if o.Exclusive {
			c.Exclusive = true
		}
		if o.Pause {
			c.Paused = true
		}
		ids = append(ids, o.ID)
	}
	return c, ids
}

// RepoOf turns https://github.com/<owner>/<repo> into owner/repo.
func RepoOf(url string) string {
	s := strings.TrimSuffix(strings.TrimPrefix(url, "https://github.com/"), "/")
	return strings.TrimSuffix(s, ".git")
}

// Set returns the file with o added, replacing an override with the same ID, and without
// overrides that ended before now (the history of the file keeps them).
func (f File) Set(o Override, now time.Time) File {
	out := File{}
	for _, x := range f.Active(now) {
		if x.ID != o.ID {
			out.Overrides = append(out.Overrides, x)
		}
	}
	out.Overrides = append(out.Overrides, o)
	return out
}

// Clear returns the file without the override id and without ended ones; found says whether id
// was there.
func (f File) Clear(id string, now time.Time) (out File, found bool) {
	for _, x := range f.Active(now) {
		if x.ID == id {
			found = true
			continue
		}
		out.Overrides = append(out.Overrides, x)
	}
	return out, found
}

// Marshal writes the file as indented JSON, the way people read it in the repository.
func (f File) Marshal() []byte {
	if f.Overrides == nil {
		f.Overrides = []Override{}
	}
	b, _ := json.MarshalIndent(f, "", "  ")
	return append(b, '\n')
}
