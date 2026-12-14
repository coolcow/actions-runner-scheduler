package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Central is a machine that takes its configuration from the overview (docs/coordinator.md "Configure in one place"): its host.json keeps only what belongs to the machine itself (LocalKeys), the
// overview keeps the rest, and the machine follows changes within a minute.
type Central struct {
	// HostAccess allows classes that reach into the machine: volumes (the Docker socket),
	// devices and extra docker run arguments (Class.HostAccess). Off by default, so that the
	// overview, and whoever can change its configuration, cannot gain root on this machine.
	HostAccess bool `json:"hostAccess"`
	// CacheFile keeps the last configuration from the overview, so the machine can start while
	// the overview is down (default central.json in StateDir).
	CacheFile string `json:"cacheFile"`
	// IntervalSeconds between two reads of the configuration (default 60).
	IntervalSeconds int `json:"intervalSeconds"`
}

func (c *Central) defaults() {
	if c.CacheFile == "" {
		c.CacheFile = filepath.Join(StateDir, "central.json")
	}
	if c.IntervalSeconds <= 0 {
		c.IntervalSeconds = 60
	}
}

// LocalKeys are the settings of host.json that stay on the machine when the overview keeps the
// configuration: who it is, where its overview is, how it signs in, where its status is served,
// the disk its Actions cache and image cache may fill, and how its disk guard keeps that disk free.
var LocalKeys = []string{"name", "report", "githubApp", "coordinator", "central", "tokenEnv", "statusAddr", "actionsCache", "imageCache", "diskGuard"}

// HostAccess says whether the class reaches into the machine beyond an ordinary container:
// volumes (such as the Docker socket), devices, extra arguments of docker run (such as
// --privileged), a Docker daemon of its own that is privileged or not Docker's official one, or
// no container at all (runner.kind "process").
func (c Class) HostAccess() bool {
	return c.Runner.IsProcess() || len(c.Runner.Volumes) > 0 || len(c.Runner.Devices) > 0 || len(c.Runner.ExtraArgs) > 0 ||
		c.Runner.dockerHostAccess()
}

// FromOverview is this machine's configuration from the overview: doc (a host.json without
// LocalKeys) with the machine's own LocalKeys, and with the overview's shared classes (a
// catalog file, {"classes": [...]}) when doc has a catalog without repo. Classes with access
// to the machine are skipped unless its host.json allows them (Central.HostAccess).
func (h *Host) FromOverview(doc, shared []byte) (*Host, error) {
	if err := NoLocalKeys(doc); err != nil {
		return nil, err
	}
	c, err := decode(doc)
	if err != nil {
		return nil, err
	}
	c.Name, c.Report, c.GitHubApp, c.Central, c.TokenEnv = h.Name, h.Report, h.GitHubApp, h.Central, h.TokenEnv
	c.StatusAddr, c.ActionsCache, c.ImageCache, c.DiskGuard = h.StatusAddr, h.ActionsCache, h.ImageCache, h.DiskGuard
	c.noHostAccess = h.Central == nil || !h.Central.HostAccess
	fromShared := c.Catalog != nil && c.Catalog.Repo == ""
	var cat *Catalog
	if fromShared {
		cat, c.Catalog = c.Catalog, nil
	}
	c.fill()
	if fromShared {
		c.Catalog = cat
		shared, err := c.CatalogClasses(shared)
		if err != nil {
			return nil, fmt.Errorf("shared classes: %w", err)
		}
		c.Catalog = nil
		c.Classes = append(c.Classes, shared...)
	}
	if len(c.Classes) == 0 && c.Catalog == nil {
		return nil, errors.New("the overview's configuration has no classes for this machine")
	}
	return c, c.validate()
}

// NoLocalKeys refuses a configuration kept in the overview that sets one of LocalKeys: those
// belong to the machine's own host.json.
func NoLocalKeys(doc []byte) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(doc, &keys); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	var found []string
	for k := range keys {
		if slices.Contains(LocalKeys, k) {
			found = append(found, k)
		}
	}
	if len(found) > 0 {
		slices.Sort(found)
		return fmt.Errorf("config: %s belong(s) to the machine's own host.json, not to the overview", strings.Join(found, ", "))
	}
	return nil
}

// WithoutLocalKeys is a host.json without LocalKeys: what a machine hands the overview when the
// overview has no configuration for it yet.
func WithoutLocalKeys(raw []byte) ([]byte, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	for _, k := range LocalKeys {
		delete(keys, k)
	}
	return json.MarshalIndent(keys, "", "  ")
}

// CheckSharedClasses validates a file of shared classes as the overview keeps it.
func CheckSharedClasses(raw []byte) error {
	h := &Host{Catalog: &Catalog{}}
	cs, err := h.CatalogClasses(raw)
	if err != nil {
		return err
	}
	if len(cs) == 0 {
		return nil
	}
	check := &Host{Name: "check", Classes: cs}
	check.fill()
	return check.validate()
}

// OverviewKeys are the settings of a host.json that the overview decides for a central machine
// (all but LocalKeys): left in its host.json, they are ignored once the overview keeps them.
func OverviewKeys(raw []byte) []string {
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil {
		return nil
	}
	var out []string
	for k := range keys {
		if !slices.Contains(LocalKeys, k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}
