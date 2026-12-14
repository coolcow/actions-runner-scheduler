package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Catalog is a file with the classes shared by all hosts, on a branch of a GitHub repository. A
// class is then written once instead of in every host.json; each host still decides what it
// offers (budget, reserve, schedule, Classes below).
//
// The file decides which images run on the hosts, with which volumes and arguments: whoever
// may change it has the hosts. Keep it where changes are reviewed, and not on the branch of the
// priority overrides, which is meant to be written by many (CatalogSharesOverrides, SECURITY.md).
type Catalog struct {
	Repo   string `json:"repo"`   // owner/repo
	Branch string `json:"branch"` // default "priority"
	Path   string `json:"path"`   // default "classes.json"
	// TokenEnv names the variable with a token that may read the file (default: the host's
	// tokenEnv; the PAT then needs Contents: Read on that repository).
	TokenEnv string `json:"tokenEnv"`
	// Classes lists the classes of the file this host offers (empty = all it can run).
	Classes         []string `json:"classes"`
	IntervalSeconds int      `json:"intervalSeconds"` // default 60
}

func (c *Catalog) defaults(tokenEnv string) {
	if c.Branch == "" {
		c.Branch = "priority"
	}
	if c.Path == "" {
		c.Path = "classes.json"
	}
	if c.TokenEnv == "" {
		c.TokenEnv = tokenEnv
	}
	if c.IntervalSeconds <= 0 {
		c.IntervalSeconds = 60
	}
}

// CatalogSharesOverrides reports whether the class catalog lies on the branch that also holds
// the priority overrides. Everyone who may write there to set an override can then change the
// classes too, and with them what runs on the hosts.
func (h *Host) CatalogSharesOverrides() bool {
	c, o := h.Catalog, h.Overrides
	return c != nil && o != nil && strings.EqualFold(c.Repo, o.Repo) && c.Branch == o.Branch
}

func classDefaults(cs []Class) {
	for i := range cs {
		if cs[i].MemoryMB == 0 {
			cs[i].MemoryMB = 1024
		}
		cs[i].Runner.Docker.defaults(cs[i].MemoryMB, cs[i].CPUs())
	}
}

// CatalogClasses decodes a catalog file ({"classes": [...]}) and keeps the classes the host
// takes from it.
func (h *Host) CatalogClasses(raw []byte) ([]Class, error) {
	var f struct {
		Classes []Class `json:"classes"`
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, errors.New("catalog: the file is missing or empty")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	classDefaults(f.Classes)
	want := h.Catalog.Classes
	var out []Class
	for _, c := range f.Classes {
		if len(want) == 0 || slices.Contains(want, c.Name) {
			out = append(out, c)
		}
	}
	for _, n := range want {
		if !slices.ContainsFunc(out, func(c Class) bool { return c.Name == n }) {
			return nil, fmt.Errorf("catalog: class %q is not in the file", n)
		}
	}
	return out, nil
}

// WithCatalog returns the host with the catalog's classes after its own, validated as a whole
// (a name in both is an error).
func (h *Host) WithCatalog(raw []byte) (*Host, error) {
	shared, err := h.CatalogClasses(raw)
	if err != nil {
		return nil, err
	}
	c := *h
	c.Classes = append(slices.Clone(h.Classes), shared...)
	if len(c.Classes) == 0 {
		return nil, errors.New("catalog: no classes for this host")
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}
