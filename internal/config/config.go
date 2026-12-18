// Package config reads the host configuration of the runner manager (README.md).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/coolcow/arsch/internal/capacity"
	"github.com/coolcow/arsch/internal/plan"
	"github.com/coolcow/arsch/internal/version"
)

// Host is one runner host.
type Host struct {
	// Name goes into every scale set name (`<class>-<host>`), so several hosts can offer the same
	// class. Same rule as the host label of compose.yml: no internal host names in the repo.
	Name string `json:"name"`
	// The host measures its own CPU threads and memory (package capacity); the budget is that
	// minus what the host keeps for everything else on it (instances, desktop).
	ReserveCPUs     int `json:"reserveCpus"`
	ReserveMemoryMB int `json:"reserveMemoryMB"`
	// OfferCPUs and OfferMemoryMB cap what the host gives to runners at all, whatever is free
	// (0 = no cap): a desktop can say "at most 4 cores and 8 GB".
	OfferCPUs     int `json:"offerCpus"`
	OfferMemoryMB int `json:"offerMemoryMB"`
	// ExternalLoad, when set, subtracts what Docker containers outside the runners use (instances,
	// databases) from the budget, on top of the reserve. The reserve then only covers the system
	// and processes outside Docker.
	ExternalLoad *ExternalLoad `json:"externalLoad,omitempty"`
	// Lifetime is "permanent" (a server: silence is a fault) or "temporary" (a desktop or laptop
	// that comes and goes); the overview shows it. Default permanent.
	Lifetime    string `json:"lifetime"`
	RunnerGroup string `json:"runnerGroup"`
	// TokenEnv names the environment variable with the fine-grained PAT (default
	// GITHUB_RUNNER_ACCESS_TOKEN, the same token as compose.yml). Not needed with GitHubApp.
	TokenEnv string `json:"tokenEnv"`
	// GitHubApp, when set, signs in as a GitHub App instead of with the token of TokenEnv
	// (docs/configuration.md "GitHub App"). Reading overrides, the catalog and the update source then uses an
	// installation token of the app, unless their own tokenEnv names a variable that is set.
	GitHubApp *GitHubApp `json:"githubApp,omitempty"`
	// StatusAddr serves GET /status as JSON when set, e.g. "127.0.0.1:8095".
	StatusAddr string `json:"statusAddr"`
	// Report, when set, sends the host's state to the overview page every few seconds, so a
	// new host shows up there by itself.
	Report *Report `json:"report,omitempty"`
	// Overrides, when set, reads time-limited priority overrides from a file in a GitHub
	// repository (package override).
	Overrides *Overrides `json:"overrides,omitempty"`
	// Catalog, when set, reads the classes shared by all hosts from a file in a GitHub repository
	// (catalog.go); Classes then holds only the classes of this host alone.
	Catalog *Catalog `json:"catalog,omitempty"`
	// Schedule, when set, limits when the host accepts new jobs (a desktop at night).
	Schedule *Schedule `json:"schedule,omitempty"`
	// Update, when set, lets the overview page update this host to its version (package update).
	Update *Update `json:"update,omitempty"`
	// Preference, when set, tells the coordinator how much to prefer this node over others,
	// on top of its measured speed (docs/coordinator.md "Faster nodes first").
	Preference *Preference `json:"preference,omitempty"`
	// ActionsCache, when set, keeps the Actions cache of the classes that ask for it on this
	// node instead of at GitHub (docs/actions-cache.md). It belongs to the node (LocalKeys):
	// the coordinator cannot turn it on or point the runners elsewhere.
	ActionsCache *ActionsCache `json:"actionsCache,omitempty"`
	// ImageCache, when set, keeps the Docker Hub images that the Docker daemons of its jobs
	// (runner.docker) pull on this node (docs/configuration.md "Image cache"). It belongs to
	// the node (LocalKeys), like ActionsCache.
	ImageCache *ImageCache `json:"imageCache,omitempty"`
	// DiskGuard keeps the disk of Docker's data from filling up (docs/disk-guard.md); on with
	// its defaults when absent. It belongs to the node (LocalKeys), like ActionsCache.
	DiskGuard *DiskGuard `json:"diskGuard,omitempty"`
	Classes   []Class    `json:"classes"`
	// Central, when set, takes everything but this node's own settings from the coordinator,
	// reached through the overview of Report (central.go, docs/coordinator.md "Configure in one place").
	// In host.json it is "coordinator"; "central", its first name, is still read.
	Central *Central `json:"coordinator,omitempty"`
	// OldCentral is "central", the first name of "coordinator".
	OldCentral *Central `json:"central,omitempty"`
	// Coordinated: the machine takes the jobs of its classes from the coordinator
	// (docs/coordinator.md "One coordinator for all nodes") instead of listening to GitHub itself. It
	// needs report and a coordinator with githubApp; a class can stay with its own listener
	// (Class.Coordinated false).
	Coordinated bool `json:"coordinated,omitempty"`

	// noHostAccess: the configuration came from the overview and this machine does not allow
	// classes with access to it (Central.HostAccess); Offer skips them.
	noHostAccess bool
}

// Preference is a node's preference factor: it multiplies the node's measured speed when the
// coordinator picks among the nodes that would start a job at once. 1 is as measured, 2 twice as
// eager, 0 a reserve that gets a job only when no other node starts it.
type Preference struct {
	// Factor applies to every class of the node; nil is 1.
	Factor *float64 `json:"factor,omitempty"`
	// Classes overrides Factor for single classes, by name.
	Classes map[string]float64 `json:"classes,omitempty"`
}

// maxPreference keeps a factor in a range where it still means something.
const maxPreference = 100

// PreferenceOf is the node's preference factor for a class, nil for the default of 1.
func (h *Host) PreferenceOf(class string) *float64 {
	p := h.Preference
	if p == nil {
		return nil
	}
	if f, ok := p.Classes[class]; ok {
		return &f
	}
	return p.Factor
}

// Update is how the host updates itself to the overview's version: it pulls the published
// image of that version and recreates its own container (docs/updates.md).
type Update struct {
	// Auto updates without anyone asking, whenever the overview runs another scheduler.
	Auto bool `json:"auto"`
	// Repo is the scheduler's source repository (default: the project URL of the build); the
	// host checks there that the target is newer than what it runs.
	Repo string `json:"repo"`
	// TokenEnv names the variable with a token that may read Repo (default: the host's
	// tokenEnv; not needed for a public repository).
	TokenEnv string `json:"tokenEnv"`
	// Image is the published scheduler image without tag (default
	// ghcr.io/<owner>/arsch of Repo); the tag is the version.
	Image string `json:"image"`
	// RegistryTokenEnv names the variable with a token that may pull Image (a private package;
	// for ghcr.io a classic token with read:packages); default RUNNER_SCHEDULER_REGISTRY_TOKEN.
	// When the variable is empty, the image is pulled without login (a public package).
	RegistryTokenEnv string `json:"registryTokenEnv"`
}

// GitHubApp is the GitHub App the scheduler signs in as: with its key on this machine, or with
// ViaOverview through the overview, which holds the key.
type GitHubApp struct {
	// ViaOverview gets short-lived tokens of the overview's app from the overview of Report,
	// with this machine's report token (docs/configuration.md "Sign in through the overview"). The key and
	// the fields below then stay away from this machine.
	ViaOverview bool `json:"viaOverview,omitempty"`
	// ClientID is the app's client ID (or its numeric app ID).
	ClientID string `json:"clientId"`
	// InstallationID is the app's installation on the repositories or the organization of the
	// classes; 0 finds it through the first class's repository.
	InstallationID int64 `json:"installationId,omitempty"`
	// PrivateKeyFile is the path of the app's private key (.pem), mounted read-only.
	PrivateKeyFile string `json:"privateKeyFile"`
}

// Overrides is where the priority overrides live: a JSON file on its own branch of a repository.
type Overrides struct {
	Repo   string `json:"repo"`   // owner/repo
	Branch string `json:"branch"` // default "priority"
	Path   string `json:"path"`   // default "priority.json"
	// TokenEnv names the variable with a token that may read the file (default: the host's
	// tokenEnv; the PAT then needs Contents: Read on that repository).
	TokenEnv        string `json:"tokenEnv"`
	IntervalSeconds int    `json:"intervalSeconds"` // default 60
}

// Report is where the manager announces its state (GET /api/state body) to the overview.
type Report struct {
	// URL of the overview's report endpoint, e.g. https://overview.example/api/report.
	URL string `json:"url"`
	// TokenEnv names the environment variable with the machine's report token (default
	// RUNNER_SCHEDULER_REPORT_TOKEN), printed by the overview with -token <name>.
	TokenEnv        string `json:"tokenEnv"`
	IntervalSeconds int    `json:"intervalSeconds"`
}

// Class is one kind of job on this host: one runner scale set.
type Class struct {
	Name     string   `json:"name"`
	Repo     string   `json:"repo"` // https://github.com/<owner>/<repo>
	Labels   []string `json:"labels"`
	Weight   int      `json:"weight"`   // CPU units of one runner
	MemoryMB int      `json:"memoryMB"` // memory of one runner (default 1024)
	// Requires lists host features the class needs ("gpu", "gpu:intel", ...); a host without
	// them does not offer the class.
	Requires     []string `json:"requires"`
	Priority     int      `json:"priority"`
	Max          int      `json:"max"`
	Exclusive    bool     `json:"exclusive"`
	AgingMinutes int      `json:"agingMinutes"`
	// Warm is how many idle runners the node keeps started for the class, so its next jobs start
	// at once; 0 (the default) starts a runner only for a job. They take only room no waiting job
	// needs and leave when one does (docs/how-it-works.md, warm runners).
	Warm   int    `json:"warm,omitempty"`
	Runner Runner `json:"runner"`
	// Coordinated, when set, overrides Host.Coordinated for this class.
	Coordinated *bool `json:"coordinated,omitempty"`
	// AllowPublicRepository lets the class run jobs of a public repository. Without it the
	// scheduler refuses one: anyone could run code on the node through a pull request
	// (SECURITY.md, "Self-hosted runners and public repositories").
	AllowPublicRepository bool `json:"allowPublicRepository,omitempty"`
	// ActionsCache: the runners of the class keep their Actions cache on the node, when the
	// node has one (Host.ActionsCache); otherwise they use GitHub's as before.
	ActionsCache bool `json:"actionsCache,omitempty"`
}

// Runner is how a runner of a class is started: as a container (the default) or, on a Windows
// node, as a process (Kind, process.go).
type Runner struct {
	// Kind is "container" (the default) or "process".
	Kind string `json:"kind,omitempty"`
	// Version is the actions/runner version of a process class: "latest" (the default) or x.y.z.
	Version string `json:"version,omitempty"`
	Image   string `json:"image"`
	// Command runs the runner with the JIT configuration in ACTIONS_RUNNER_INPUT_JITCONFIG,
	// e.g. ["/actions-runner/run.sh"] in the myoung34 image, ["/home/runner/run.sh"] in the
	// official one.
	Command []string          `json:"command"`
	User    string            `json:"user"`
	Env     map[string]string `json:"env"`
	Volumes []string          `json:"volumes"`
	Devices []string          `json:"devices"`
	// GPUs is passed to `docker run --gpus` (NVIDIA Container Toolkit, e.g. "all"); Intel and
	// AMD GPUs come in through Devices ("/dev/dri").
	GPUs   string `json:"gpus"`
	Memory string `json:"memory"`
	// CPUs caps the container (cgroup CPU quota); 0 = the class weight.
	CPUs float64 `json:"cpus"`
	// Burst lets the container use idle cores beyond its weight: CPU shares in proportion to the
	// weight instead of a hard quota. The planner still counts only the weight, so a bursting
	// runner never keeps another one from starting; under load every runner gets its share.
	Burst     bool     `json:"burst"`
	ExtraArgs []string `json:"extraArgs"`
	// Hardening limits the container's rights (hardening.go); nil is the preset standard.
	Hardening *Hardening `json:"hardening,omitempty"`
	// Docker, when set, gives every runner a Docker daemon of its own (docker.go).
	Docker *Docker `json:"docker,omitempty"`
}

// imagePattern is an image name with registry and without tag or digest.
var imagePattern = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9._-]+)+$`)

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// Load reads and validates a JSON host configuration.
func Load(path string) (*Host, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// Parse decodes and validates a JSON host configuration.
func Parse(raw []byte) (*Host, error) {
	h, err := decode(raw)
	if err != nil {
		return nil, err
	}
	h.fill()
	return h, h.validate()
}

func decode(raw []byte) (*Host, error) {
	var h Host
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if h.OldCentral != nil {
		if h.Central != nil {
			return nil, errors.New(`config: "central" is the old name of "coordinator": keep one of them`)
		}
		h.Central, h.OldCentral = h.OldCentral, nil
	}
	return &h, nil
}

// fill sets the defaults.
func (h *Host) fill() {
	if h.RunnerGroup == "" || strings.EqualFold(h.RunnerGroup, "default") {
		h.RunnerGroup = "default"
	}
	if h.TokenEnv == "" {
		h.TokenEnv = "GITHUB_RUNNER_ACCESS_TOKEN"
	}
	if h.Lifetime == "" {
		h.Lifetime = LifetimePermanent
	}
	if r := h.Report; r != nil {
		if r.TokenEnv == "" {
			r.TokenEnv = "RUNNER_SCHEDULER_REPORT_TOKEN"
		}
		if r.IntervalSeconds <= 0 {
			r.IntervalSeconds = 10
		}
	}
	if o := h.Overrides; o != nil {
		if o.Branch == "" {
			o.Branch = "priority"
		}
		if o.Path == "" {
			o.Path = "priority.json"
		}
		if o.TokenEnv == "" {
			o.TokenEnv = h.TokenEnv
		}
		if o.IntervalSeconds <= 0 {
			o.IntervalSeconds = 60
		}
	}
	if c := h.Catalog; c != nil {
		c.defaults(h.TokenEnv)
	}
	if u := h.Update; u != nil {
		if u.Repo == "" {
			u.Repo = strings.TrimPrefix(version.ProjectURL, "https://github.com/")
		}
		if u.TokenEnv == "" {
			u.TokenEnv = h.TokenEnv
		}
		if u.RegistryTokenEnv == "" {
			u.RegistryTokenEnv = "RUNNER_SCHEDULER_REGISTRY_TOKEN"
		}
		if u.Image == "" {
			owner, _, _ := strings.Cut(u.Repo, "/")
			u.Image = "ghcr.io/" + strings.ToLower(owner) + "/arsch"
		}
	}
	if c := h.Central; c != nil {
		c.defaults()
	}
	if a := h.ActionsCache; a != nil {
		a.defaults()
	}
	if a := h.ImageCache; a != nil {
		a.defaults()
	}
	classDefaults(h.Classes)
}

func (h *Host) validate() error {
	var errs []error
	if !namePattern.MatchString(h.Name) {
		errs = append(errs, fmt.Errorf("name %q: lower-case letters, digits and dashes", h.Name))
	}
	if h.ReserveCPUs < 0 || h.ReserveMemoryMB < 0 || h.OfferCPUs < 0 || h.OfferMemoryMB < 0 {
		errs = append(errs, errors.New("reserve* and offer* must not be negative"))
	}
	if h.Lifetime != LifetimePermanent && h.Lifetime != LifetimeTemporary {
		errs = append(errs, fmt.Errorf("lifetime %q: permanent or temporary", h.Lifetime))
	}
	if p := h.Preference; p != nil {
		bad := func(f float64) bool { return f < 0 || f > maxPreference || math.IsNaN(f) }
		if p.Factor != nil && bad(*p.Factor) {
			errs = append(errs, fmt.Errorf("preference.factor %v: from 0 to %d", *p.Factor, maxPreference))
		}
		for n, f := range p.Classes {
			if bad(f) {
				errs = append(errs, fmt.Errorf("preference.classes.%s %v: from 0 to %d", n, f, maxPreference))
			}
		}
	}
	if len(h.Classes) == 0 && h.Catalog == nil && h.Central == nil {
		errs = append(errs, errors.New("no classes"))
	}
	if h.Report == nil && slices.ContainsFunc(h.Classes, h.IsCoordinated) {
		errs = append(errs, errors.New("coordinated needs report: the jobs come from the coordinator of that overview"))
	}
	if h.Central != nil && h.Report == nil {
		errs = append(errs, errors.New("central needs report: the configuration comes from that overview"))
	}
	if a := h.GitHubApp; a != nil && a.ViaOverview {
		if a.ClientID != "" || a.PrivateKeyFile != "" || a.InstallationID != 0 {
			errs = append(errs, errors.New("githubApp.viaOverview takes no clientId, installationId or privateKeyFile: the overview holds the app"))
		}
		if h.Report == nil {
			errs = append(errs, errors.New("githubApp.viaOverview needs report: the tokens come from that overview"))
		}
	} else if a != nil && (strings.TrimSpace(a.ClientID) == "" || a.PrivateKeyFile == "" || a.InstallationID < 0) {
		errs = append(errs, errors.New("githubApp needs clientId and privateKeyFile (installationId is optional), or viaOverview"))
	}
	if c := h.Catalog; c != nil && (strings.Count(c.Repo, "/") != 1 || strings.Contains(c.Repo, ":")) {
		errs = append(errs, errors.New("catalog.repo must be <owner>/<repo>"))
	}
	if r := h.Report; r != nil {
		if u, err := url.Parse(r.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			errs = append(errs, errors.New("report.url must be an http(s) URL"))
		}
	}
	if u := h.Update; u != nil {
		if strings.Count(u.Repo, "/") != 1 || strings.Contains(u.Repo, ":") {
			errs = append(errs, errors.New("update.repo must be <owner>/<repo>"))
		}
		if h.Report == nil {
			errs = append(errs, errors.New("update needs report: the overview page names the version"))
		}
		if !imagePattern.MatchString(u.Image) {
			errs = append(errs, errors.New("update.image must be an image name without tag"))
		}
	}
	if o := h.Overrides; o != nil && (strings.Count(o.Repo, "/") != 1 || strings.Contains(o.Repo, ":")) {
		errs = append(errs, errors.New("overrides.repo must be <owner>/<repo>"))
	}
	if a := h.ActionsCache; a != nil {
		errs = append(errs, a.validate()...)
	}
	if a := h.ImageCache; a != nil {
		errs = append(errs, a.validate(h.ActionsCache)...)
	}
	if g := h.Guard(); g != nil {
		errs = append(errs, g.validate()...)
	}
	if h.Schedule != nil {
		if err := h.Schedule.prepare(); err != nil {
			errs = append(errs, err)
		}
	}
	if e := h.ExternalLoad; e != nil {
		if e.WindowMinutes < 0 {
			errs = append(errs, errors.New("externalLoad.windowMinutes must not be negative"))
		}
		if e.WindowMinutes == 0 {
			e.WindowMinutes = 5
		}
		for _, p := range e.Ignore {
			if _, err := path.Match(p, ""); err != nil {
				errs = append(errs, fmt.Errorf("externalLoad.ignore %q: %w", p, err))
			}
		}
	}
	seen := map[string]bool{}
	for i, c := range h.Classes {
		at := fmt.Sprintf("classes[%d] %q", i, c.Name)
		if !namePattern.MatchString(c.Name) {
			errs = append(errs, fmt.Errorf("%s: name: lower-case letters, digits and dashes", at))
		}
		if seen[c.Name] {
			errs = append(errs, fmt.Errorf("%s: duplicate name", at))
		}
		seen[c.Name] = true
		if u, err := url.Parse(c.Repo); err != nil || u.Scheme != "https" || strings.Count(strings.Trim(u.Path, "/"), "/") != 1 {
			errs = append(errs, fmt.Errorf("%s: repo must be https://github.com/<owner>/<repo>", at))
		}
		if len(c.Labels) == 0 {
			errs = append(errs, fmt.Errorf("%s: at least one label", at))
		}
		for _, l := range c.Labels {
			if strings.TrimSpace(l) == "" {
				errs = append(errs, fmt.Errorf("%s: invalid label %q", at, l))
			}
		}
		if c.Weight < 1 || c.MemoryMB < 0 {
			errs = append(errs, fmt.Errorf("%s: weight must be at least 1, memoryMB not negative", at))
		}
		if c.Max < 0 || c.AgingMinutes < 0 || c.Warm < 0 {
			errs = append(errs, fmt.Errorf("%s: max, agingMinutes and warm must not be negative", at))
		}
		if c.Warm > maxWarm {
			errs = append(errs, fmt.Errorf("%s: warm %d: at most %d", at, c.Warm, maxWarm))
		}
		errs = append(errs, c.validateKind(at)...)
		if c.Runner.CPUs < 0 {
			errs = append(errs, fmt.Errorf("%s: runner.cpus must not be negative", at))
		}
		errs = append(errs, c.Runner.Hardening.validate(at)...)
		errs = append(errs, c.Runner.validateLAN(at)...)
		errs = append(errs, c.Runner.validateDocker(at, c.MemoryMB, c.CPUs())...)
	}
	return errors.Join(errs...)
}

// maxWarm bounds Class.Warm: idle runners are for a quick start, not a pool to fill a node with.
const maxWarm = 20

// ScaleSetName is the name of the class's scale set on GitHub, unique per host.
func (h *Host) ScaleSetName(c Class) string { return c.Name + "-" + h.Name }

// IsCoordinated reports whether the jobs of the class come from the coordinator.
func (h *Host) IsCoordinated(c Class) bool {
	if c.Coordinated != nil {
		return *c.Coordinated
	}
	return h.Coordinated
}

// AllCoordinated reports whether every class takes its jobs from the coordinator: the machine
// then needs no sign-in at GitHub for its runners.
func (h *Host) AllCoordinated() bool {
	return len(h.Classes) > 0 && !slices.ContainsFunc(h.Classes, func(c Class) bool { return !h.IsCoordinated(c) })
}

// PlanClass converts a class for the planner.
func (c Class) PlanClass() plan.Class {
	return plan.Class{
		Name:      c.Name,
		Weight:    c.Weight,
		MemoryMB:  c.MemoryMB,
		Priority:  c.Priority,
		Max:       c.Max,
		Exclusive: c.Exclusive,
		AgingStep: time.Duration(c.AgingMinutes) * time.Minute,
		Warm:      c.Warm,
	}
}

// Budget is what the runners of this host may use together: the measured capacity minus the
// reserve.
func (h *Host) Budget(c capacity.Capacity) plan.Budget { return h.BudgetBeside(c, plan.Budget{}) }

// BudgetBeside is the budget while other containers on the host use external: the capacity minus
// the reserve and that load, capped by the offer.
func (h *Host) BudgetBeside(c capacity.Capacity, external plan.Budget) plan.Budget {
	b := plan.Budget{CPU: max(0, c.CPUs-h.ReserveCPUs-external.CPU), MemoryMB: max(0, c.MemoryMB-h.ReserveMemoryMB-external.MemoryMB)}
	if h.OfferCPUs > 0 {
		b.CPU = min(b.CPU, h.OfferCPUs)
	}
	if h.OfferMemoryMB > 0 {
		b.MemoryMB = min(b.MemoryMB, h.OfferMemoryMB)
	}
	return b
}

// ExternalLoad configures how load outside the runners is counted.
type ExternalLoad struct {
	// Ignore lists container name patterns (path.Match, e.g. "ci-*") that are not counted:
	// containers that jobs start themselves already count through their class's weight.
	Ignore []string `json:"ignore"`
	// WindowMinutes is how long a peak is kept (default 5): load that comes and goes in bursts
	// keeps its room instead of being given away between two bursts.
	WindowMinutes int `json:"windowMinutes"`
}

// Ignored says whether a container is left out of the external load.
func (e *ExternalLoad) Ignored(name string) bool {
	for _, p := range e.Ignore {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}

// Host lifetimes.
const (
	LifetimePermanent = "permanent"
	LifetimeTemporary = "temporary"
)

// Offer splits the classes into those this host can run and the reasons it cannot run the others.
func (h *Host) Offer(c capacity.Capacity) (offered []Class, skipped map[string]string) {
	b := h.Budget(c)
	skipped = map[string]string{}
	for _, cl := range h.Classes {
		var missing []string
		for _, f := range cl.Requires {
			if !c.Has(f) {
				missing = append(missing, f)
			}
		}
		switch why := cl.offeredOn(c.OS()); {
		case why != "":
			skipped[cl.Name] = why
		case len(missing) > 0:
			skipped[cl.Name] = "host lacks " + strings.Join(missing, ", ")
		case h.noHostAccess && cl.HostAccess():
			skipped[cl.Name] = "has access to the machine (volumes, devices, extraArgs, a privileged or unofficial Docker daemon, or runner.kind process), which coordinator.hostAccess in its host.json does not allow"
		case cl.Weight > b.CPU:
			skipped[cl.Name] = fmt.Sprintf("weight %d exceeds the CPU budget %d", cl.Weight, b.CPU)
		case cl.MemoryMB > b.MemoryMB:
			skipped[cl.Name] = fmt.Sprintf("memory %d MB exceeds the budget %d MB", cl.MemoryMB, b.MemoryMB)
		default:
			offered = append(offered, cl)
		}
	}
	return offered, skipped
}
