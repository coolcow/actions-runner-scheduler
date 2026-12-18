// Command arsch schedules GitHub Actions jobs onto one host (README.md): it
// measures the host, registers one runner scale set per class it can run, and starts ephemeral
// runner containers only as far as the host's budget allows, in priority order.
//
//	arsch -config host.json         # the scheduler of one host
//	arsch -config host.json -check  # validate, print what the host offers, exit
//	arsch -view view.json [-demo]   # overview page of all hosts and its REST API (docs/api.md)
//	arsch prio list|set|clear       # time-limited priority overrides (prio.go)
//	arsch update …                  # helper container of an update (update.go)
//	arsch update-exe …              # helper of a Windows node's update (exeupdate.go)
//	arsch version                   # print the build
//	arsch -updater http://view:8080 # the overview's own updater (updater.go)
//
// The token comes from the environment variable named in the configuration (tokenEnv). Stopping
// the scheduler stops no job: running runner containers finish their job and remove themselves,
// and a restarted scheduler adopts the ones still running.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata" // schedule time zones in the scratch image

	"github.com/coolcow/arsch/internal/api"
	"github.com/coolcow/arsch/internal/capacity"
	"github.com/coolcow/arsch/internal/central"
	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/dispatch"
	"github.com/coolcow/arsch/internal/manager"
	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/runtime"
	"github.com/coolcow/arsch/internal/version"
	"github.com/coolcow/arsch/internal/view"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "prio" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		src := &override.Source{Token: prioToken()}
		if err := runPrio(ctx, os.Args[2:], os.Stdout, src, time.Now()); err != nil {
			if !errors.Is(err, flag.ErrHelp) {
				fmt.Fprintln(os.Stderr, err)
			}
			os.Exit(2)
		}
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "install" || os.Args[1] == "uninstall") {
		// A Windows node installs itself for the current user (install.go, docs/windows.md).
		var err error
		if os.Args[1] == "install" {
			err = runInstall(config.StateDir, os.Args[2:], osInstall{}, os.Stdin, os.Stdout)
		} else {
			err = runUninstall(config.StateDir, os.Args[2:], osInstall{}, os.Stdout)
		}
		if err != nil {
			if !errors.Is(err, flag.ErrHelp) {
				fmt.Fprintln(os.Stderr, err)
			}
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "version" {
		// The build, for the update of a Windows node (exeupdate.go), which asks the new program.
		fmt.Println(version.Get())
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "update-exe" {
		// The helper of a Windows node's update (exeupdate.go), started by the node itself.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := runExeHelper(ctx, os.Args[2:], osInstall{}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "update" {
		// The helper container of an update (update.go), started by the scheduler itself.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runUpdateHelper(ctx, os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	path := flag.String("config", "host.json", "host configuration (JSON)")
	root := flag.String("root", "/", "file system root to measure the host from (/proc, /sys)")
	check := flag.Bool("check", false, "validate the configuration, print the measured capacity and the offered classes, and exit")
	viewPath := flag.String("view", "", "run the read-only overview page with this configuration (JSON) instead of a manager")
	centralPath := flag.String("coordinator", "", "run the coordinator (the nodes' configuration, the GitHub App's key and the jobs of coordinated nodes) with the overview's configuration (JSON) instead of a node")
	oldCentralPath := flag.String("central", "", "the old name of -coordinator")
	demo := flag.Bool("demo", false, "with -view: show made-up demo data instead of the reports of the managers")
	tokenFor := flag.String("token", "", "with -view: print the report token of this machine name and exit")
	apiTokenFor := flag.String("api-token", "", "with -view: print the API token of this client name and exit")
	apiLevel := flag.String("api-level", view.APIRead, "with -api-token: read (look), write (also change overrides and ask hosts to update) or admin (also change the machines' configuration)")
	pruneSets := flag.Bool("prune", false, "delete the scale sets this host registered for classes no longer in its configuration, and exit")
	probe := flag.String("probe", "", "GET this URL and exit 0 on HTTP 200 (container health check without curl)")
	updaterOf := flag.String("updater", "", "run the overview's updater: report to the overview at this URL and keep the overview, coordinator and MCP server of this compose project up to date (needs the Docker socket)")
	updaterServices := flag.String("updater-services", "", "with -updater: the compose services to update, comma-separated (default: those that run the project's published images)")
	migrateRepos := flag.String("migrate", "", "list the runs-on of these repositories' workflows (owner/repo, comma-separated; GITHUB_TOKEN for private ones), rewrite them with -map, and exit")
	var migrateMaps mapFlag
	flag.Var(&migrateMaps, "map", "with -migrate: move jobs that ask for exactly these labels to others, from=to, such as ubuntu-latest=self-hosted,linux,check (repeatable)")
	openPR := flag.Bool("open-pr", false, "with -migrate: open a pull request with the change in each repository (the token needs contents, pull requests and workflows: write)")
	health := flag.Bool("health", false, "ask the scheduler that runs with this -config whether its scheduling loop is alive, and exit 0 or 1 (container health check)")
	hold := flag.Bool("hold", false, "keep a network namespace for a runner without LAN until stopped (started by the scheduler)")
	blockLAN := flag.Bool("block-lan", false, "keep this network namespace out of the LAN, check it and exit (started by the scheduler with NET_ADMIN)")
	lanAllow := flag.String("lan-allow", "", "with -block-lan: addresses, networks or names (resolved here) still reachable, comma-separated")
	tray := flag.Bool("tray", false, "Windows node: run without a window, with an icon in the notification area and the log in arsch.log (what a node started from Explorer or its Startup file does)")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if *hold {
		holdNamespace()
		return
	}
	if *blockLAN {
		os.Exit(runBlockLAN(*lanAllow))
	}
	if *probe != "" {
		os.Exit(probeURL(*probe))
	}
	if *health {
		os.Exit(healthOf(*path))
	}
	if *viewPath != "" && *tokenFor != "" {
		if err := printToken(*viewPath, *tokenFor); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *viewPath != "" && *apiTokenFor != "" {
		if err := printAPIToken(*viewPath, *apiTokenFor, *apiLevel); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *viewPath != "" {
		if err := runView(*viewPath, *demo, log); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("overview stopped", "error", err)
			os.Exit(1)
		}
		return
	}
	if *updaterOf != "" {
		if err := runStackUpdater(*updaterOf, *updaterServices, log); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("updater stopped", "error", err)
			os.Exit(1)
		}
		return
	}
	if *centralPath == "" {
		*centralPath = *oldCentralPath
	}
	if *centralPath != "" {
		if err := runCentral(*centralPath, log); err != nil && !errors.Is(err, context.Canceled) {
			log.Error("coordinator stopped", "error", err)
			os.Exit(1)
		}
		return
	}
	if *migrateRepos != "" {
		if err := runMigrate(*migrateRepos, migrateMaps, *openPR); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *pruneSets {
		host, err := config.Load(*path)
		if err == nil {
			err = prune(context.Background(), host)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if windowsNode && !*check {
		os.Exit(runWindowsNode(*path, *root, *tray))
	}
	if err := run(*path, *root, *check, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("manager stopped", "error", err)
		os.Exit(1)
	}
}

// printToken prints the report token of one machine, derived from the overview's secret.
func printToken(viewPath, host string) error {
	cfg, err := view.Load(viewPath)
	if err != nil {
		return err
	}
	secret := os.Getenv(cfg.TokenEnv)
	if secret == "" {
		return fmt.Errorf("environment variable %s is empty", cfg.TokenEnv)
	}
	if !view.ValidHostName(host) {
		return fmt.Errorf("%q is no valid machine name (lower case, digits, -)", host)
	}
	fmt.Println(view.HostToken(secret, host))
	return nil
}

// printAPIToken prints the API token of one client at one level, derived from the overview's secret.
func printAPIToken(viewPath, client, level string) error {
	cfg, err := view.Load(viewPath)
	if err != nil {
		return err
	}
	if cfg.API == nil {
		return fmt.Errorf("%s has no api section: the overview serves no API", viewPath)
	}
	secret := os.Getenv(cfg.TokenEnv)
	if secret == "" {
		return fmt.Errorf("environment variable %s is empty", cfg.TokenEnv)
	}
	if !view.ValidHostName(client) {
		return fmt.Errorf("%q is no valid client name (lower case, digits, -)", client)
	}
	if level != view.APIRead && level != view.APIWrite && level != view.APIAdmin {
		return fmt.Errorf("-api-level must be %s, %s or %s", view.APIRead, view.APIWrite, view.APIAdmin)
	}
	fmt.Println(view.APIToken(secret, client, level))
	return nil
}

// probeURL is the health check of the scratch image, which has no curl or wget.
func probeURL(url string) int {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "HTTP", resp.StatusCode)
		return 1
	}
	return 0
}

// healthOf is the health check of the scheduler's container (compose.yml): it asks the status
// server of the scheduler that runs with the same configuration whether the scheduling loop is
// alive. A scheduler without a status server (no statusAddr in host.json) cannot be asked and
// counts as healthy, so the check never marks a working container.
func healthOf(path string) int {
	host, err := config.Load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if host.StatusAddr == "" {
		return 0
	}
	return probeURL(healthURL(host.StatusAddr))
}

// healthURL is where the status server that listens on addr (":8095", "0.0.0.0:8095",
// "127.0.0.1:8095") answers GET /healthz from inside the container.
func healthURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr + "/healthz"
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

// runView serves the overview page of all schedulers (internal/view) and, with `api` in its
// configuration, the REST API (internal/api).
func runView(path string, demo bool, log *slog.Logger) error {
	cfg, err := view.Load(path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	meta := view.Meta{Version: version.Get(), SchedulerVersion: version.Scheduler, ProjectURL: cmp.Or(cfg.ProjectURL, version.ProjectURL)}
	handler, src, err := overview(cfg, demo, meta, os.Getenv, log)
	if err != nil {
		return err
	}
	if reg, ok := src.(*view.Registry); ok && cfg.Central != nil {
		go reg.WatchCoordinator(ctx, cfg.Central.URL, 30*time.Second)
		go reg.WatchJournal(ctx, cfg.Central.URL, 5*time.Second)
	}
	if a := cfg.Alert; a != nil && !demo {
		al := &view.Alerter{URL: a.URL, Rules: *a, Log: log.With("part", "alert")}
		if a.TokenEnv != "" {
			al.Token = os.Getenv(a.TokenEnv)
		}
		go al.Run(ctx, src, 30*time.Second)
	}
	// The limits fit what the overview serves: small requests (a report is the largest) and
	// answers that are done at once.
	srv := &http.Server{Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	log.Info("overview listening", "addr", cfg.Listen, "demo", demo, "version", meta.Version)
	if w := view.SelfUpdateWarning(cfg.SelfUpdate); w != "" && !demo {
		log.Warn(w)
	}
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return ctx.Err()
}

// overview builds what the overview serves: the page with its data, the report endpoint of the
// schedulers and, with `api` in the configuration, the REST API beside them. The demo shows
// made-up hosts and touches nothing real: it takes no reports and no update requests, and its
// API never gets the GitHub token. It keeps its overrides in memory instead, so that page, API
// and clients can be tried in full. env reads an environment variable.
func overview(cfg *view.Config, demo bool, meta view.Meta, env func(string) string, log *slog.Logger) (http.Handler, view.Source, error) {
	secret := env(cfg.TokenEnv)
	var src view.Source
	var report http.Handler
	var updates view.Requester
	var sandbox *view.Demo
	if demo {
		sandbox = view.NewDemo()
		sandbox.Meta = meta
		src = sandbox
	} else {
		if secret == "" {
			return nil, nil, fmt.Errorf("environment variable %s is empty", cfg.TokenEnv)
		}
		reg := view.NewRegistry(cfg, secret)
		reg.Meta = meta
		src, report = reg, reg
		if cfg.Updates {
			updates = reg
		}
	}
	// The machines' configuration and the GitHub App's key live in the coordinator, a
	// process of its own (-coordinator); the overview forwards to it. Only the demo keeps made-up
	// settings itself, in a temporary directory.
	var store *central.Store
	if cfg.Central != nil && demo {
		var err error
		if store, err = sandbox.Central(); err != nil {
			log.Warn("the demo shows no settings: no temporary directory for them", "error", err)
		}
	}
	// The page's override form and settings need the API, which needs the secret.
	meta.Overrides = cfg.API != nil && cfg.API.PageOverrides && secret != ""
	meta.Config = cfg.API != nil && cfg.API.PageConfig && (store != nil || (cfg.Central != nil && !demo)) && secret != ""
	handler := view.Handler(src, report, updates, meta)
	mux := http.NewServeMux()
	mux.Handle("/", handler)
	if !cfg.OverridesAtCoordinator() || demo {
		// Says to the nodes that there are none here, so they do not keep old ones.
		mux.HandleFunc(override.HostPath, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"` + override.NotKeptCode + `","message":"this overview keeps no overrides"}}` + "\n"))
		})
	}
	if c := cfg.Central; c != nil && !demo {
		fwd, err := forwardTo(c.URL, secret, log.With("part", "coordinator"))
		if err != nil {
			return nil, nil, err
		}
		paths := centralPaths()
		if cfg.OverridesAtCoordinator() {
			paths = append(paths, overridePaths(cfg)...)
		}
		for _, p := range paths {
			mux.Handle(p, fwd)
		}
		log.Info("the coordinator at "+c.URL+" answers the machines' sign-in and configuration and the settings; this overview forwards them",
			"githubApp", cfg.GitHubApp != nil)
	}
	if cfg.API == nil {
		return mux, src, nil
	}
	log = log.With("part", "api")
	if secret == "" {
		// Only the demo gets here.
		log.Warn("the API is off: its tokens derive from the overview's secret, which is empty", "variable", cfg.TokenEnv)
		return mux, src, nil
	}
	github := ""
	if o := cfg.API.Overrides; o != nil && o.TokenEnv != "" && !demo {
		if github = env(o.TokenEnv); github == "" {
			log.Warn("the API cannot change overrides: the variable with the GitHub token is empty", "variable", o.TokenEnv)
		}
	}
	rest := api.New(cfg, secret, src, updates, github, meta, log)
	if demo {
		// The demo is a sandbox: its overrides live in memory, whatever the configuration names,
		// and so does the machines' configuration.
		rest.SetOverrides(sandbox.Overrides())
	}
	if store != nil {
		// Only the demo: elsewhere /api/v1/config goes to the coordinator.
		rest.SetCentral(store)
	}
	forwarded := cfg.OverridesAtCoordinator() && !demo
	if forwarded {
		// The coordinator keeps the overrides; their operations go there (overridePaths).
		rest.OverridesAtCoordinator()
	}
	overrides, writable, upd := rest.Features()
	log.Info("API at "+api.Prefix, "overrides", overrides, "overridesWritable", writable, "updates", upd, "demo", demo)
	mux.Handle(api.Prefix, rest)
	mux.Handle(api.Prefix+"/", rest)
	if cfg.API.PageOverrides && !forwarded {
		page := rest.Page()
		mux.Handle(api.PagePrefix, page)
		mux.Handle(api.PagePrefix+"/", page)
		log.Info("the page sets and ends overrides at "+api.PagePrefix+"; keep it behind a login", "writable", writable)
	}
	if meta.Config && store != nil {
		page := rest.ConfigPage()
		mux.Handle(api.PageConfigPrefix+"/", page)
		log.Info("the page reads and changes the machines' configuration at " + api.PageConfigPrefix + "; keep it behind a login")
	}
	return mux, src, nil
}

// errCatalogChanged ends one run of the scheduler so that the next one starts with the new
// classes, or with the new configuration from the overview.
var errCatalogChanged = errors.New("the catalog changed")

// run runs the scheduler of one host until it is stopped. A changed catalog starts it anew in
// the same process: the scale sets are set up again, and the runners that work are adopted
// again and keep running.
func run(path, root string, check bool, log *slog.Logger) error {
	if windowsNode && !check {
		// The node file tells arsch.exe install and uninstall, and the helper of an update, that
		// the node runs: written once per process, at once, and one node per directory.
		if other := nodeRunning(osInstall{}, config.StateDir); other != "" {
			return fmt.Errorf("a node runs already in %s (process %s): quit it first", config.StateDir, other)
		}
		defer markRunning(config.StateDir)()
	}
	for {
		err := runOnce(path, root, check, log)
		if !errors.Is(err, errCatalogChanged) || quitting.Load() {
			return err
		}
	}
}

// quitting is set when the node ends for its update (exeupdate.go): a restart for a changed
// catalog that happens at the same time must not keep it running.
var quitting atomic.Bool

func runOnce(path, root string, check bool, log *slog.Logger) error {
	own, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	host, err := config.Parse(own)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(nodeBase, os.Interrupt, syscall.SIGTERM)
	defer stop()
	var centrally *centralWatch
	if host.Central != nil {
		if centrally, err = newCentralWatch(host, own, log.With("part", "central")); err != nil {
			return err
		}
		if host, err = centrally.load(ctx, !check); err != nil {
			return err
		}
		log.Info("configuration from the overview", "version", centrally.version, "hostAccess", host.Central.HostAccess)
		if keys := config.OverviewKeys(own); len(keys) > 0 {
			log.Warn("host.json still has settings the overview now keeps; they are ignored and can go", "keys", keys)
		}
	}
	if host.CatalogSharesOverrides() {
		log.Warn("the class catalog lies on the branch of the priority overrides: whoever may set an override there can also "+
			"change which images run on this host and how; keep the catalog where changes are reviewed (SECURITY.md)",
			"repo", host.Catalog.Repo, "branch", host.Catalog.Branch)
	}
	// -check reads nothing at GitHub but the catalog, so the key need not be there for it.
	auth, err := newSignIn(host, !check || host.Catalog != nil)
	if err != nil {
		return err
	}
	var catalog *catalogWatch
	if cat := host.Catalog; cat != nil {
		token, tokenFunc := auth.reader(cat.TokenEnv, cat.Repo)
		catalog = &catalogWatch{src: &override.Source{Repo: cat.Repo, Branch: cat.Branch, Path: cat.Path, Token: token, TokenFunc: tokenFunc},
			local: host, log: log.With("part", "catalog")}
		if host, err = catalog.load(ctx, !check); err != nil {
			return err
		}
	}
	c := capacity.Detect(root)
	b := host.Budget(c)
	log.Info("host measured", "host", host.Name, "cpus", c.CPUs, "memoryMB", c.MemoryMB, "gpus", c.GPUs, "cpu", c.CPUModel,
		"budgetCpu", b.CPU, "budgetMemoryMB", b.MemoryMB)
	if check {
		offered, skipped := host.Offer(c)
		for _, cl := range offered {
			if host.IsCoordinated(cl) {
				fmt.Printf("offered  %-20s through the coordinator\n", cl.Name)
				continue
			}
			fmt.Printf("offered  %-20s scale set %s\n", cl.Name, host.ScaleSetName(cl))
		}
		for name, why := range skipped {
			fmt.Printf("skipped  %-20s %s\n", name, why)
		}
		if a := host.ActionsCache; a != nil {
			fmt.Printf("actions cache  up to %g GB in %s, keeps %g GB free on the disk, entries unused for %d days go\n",
				a.MaxGB, a.Dir, float64(a.MinFreeBytes())/1e9, a.MaxAgeDays)
		}
		if a := host.ImageCache; a != nil && !windowsNode {
			fmt.Printf("image cache    up to %g GB in %s, keeps %g GB free on the disk, layers unused for %d days go\n",
				a.MaxGB, a.Dir, float64(a.MinFreeBytes())/1e9, a.MaxAgeDays)
			if !slices.ContainsFunc(offered, func(c config.Class) bool { return c.Runner.Docker != nil }) {
				fmt.Printf("note     no class has runner.docker: the image cache serves only the Docker daemons of such classes\n")
			}
		}
		if windowsNode {
			fmt.Println("disk guard     off on Windows: each runner's directory goes when the runner ends (docs/windows.md)")
		} else if g := host.Guard(); g != nil {
			fmt.Print(describeDiskGuard(g))
		} else {
			fmt.Println("disk guard     off: keep a cleanup of Docker's disk of your own (docs/disk-guard.md)")
		}
		for _, cl := range offered {
			if cl.ActionsCache && host.ActionsCache == nil {
				fmt.Printf("note     %-20s asks for the actions cache, but this node has none (actionsCache in host.json): GitHub's cache\n", cl.Name)
			}
			if host.UsesActionsCache(cl) && slices.ContainsFunc(cl.Runner.ExtraArgs, func(a string) bool { return strings.HasPrefix(a, "--net") }) {
				fmt.Printf("note     %-20s picks its own network and cannot reach the actions cache: GitHub's cache\n", cl.Name)
			}
		}
		return nil
	}
	log.Info("signing in to GitHub " + auth.describe())

	// push hears of changes from the coordinator, when the node polls one (coordinated).
	push := newPushed()
	if centrally != nil {
		push.knownConfig = centrally.current
	}
	var changed atomic.Bool
	if catalog != nil || centrally != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		restart := func() {
			changed.Store(true)
			cancel()
		}
		if catalog != nil {
			go catalog.watch(ctx, time.Duration(host.Catalog.IntervalSeconds)*time.Second, restart)
		}
		if centrally != nil {
			go centrally.watch(ctx, push.every(time.Duration(host.Central.IntervalSeconds)*time.Second), push.config, restart)
		}
	}

	gh := newGitHub(host, auth)
	jit, release := gh.jit, gh.release
	var coord *coordinated
	if slices.ContainsFunc(host.Classes, host.IsCoordinated) {
		// The jobs of these classes come from the coordinator, which registers their
		// runners too; the others keep their own listener.
		if coord, err = newCoordinated(host, os.Getenv(host.Report.TokenEnv), log.With("part", "coordinator")); err != nil {
			return err
		}
		jit = func(ctx context.Context, class, name string) (string, error) {
			if _, ok := coord.classes[class]; ok {
				return coord.jit(ctx, class, name)
			}
			return gh.jit(ctx, class, name)
		}
		release = func(ctx context.Context, class, name string) (bool, error) {
			if _, ok := coord.classes[class]; ok {
				return coord.release(ctx, class, name)
			}
			return gh.release(ctx, class, name)
		}
	}
	docker := runtime.Docker{}
	var rt manager.Runtime = docker
	if windowsNode {
		// A Windows node starts the runners of process classes, in a fresh directory per
		// runner that goes when it ends (docs/windows.md); the Docker parts stay off.
		rt = runtime.NewProcess(config.StateDir)
		if host.ActionsCache != nil {
			log.Warn("actionsCache is ignored: a Windows node has no Actions cache of its own yet")
		}
	}
	var cache *nodeCache
	if a := host.ActionsCache; a != nil && !windowsNode {
		nc := startActionsCache(ctx, a, docker, log.With("part", "actions-cache"))
		defer nc.stop()
		docker.Cache, cache = nc.runners, &nc
	}
	var mirror *nodeMirror
	if a := host.ImageCache; a != nil && !windowsNode {
		actionsIP := ""
		if cache != nil && cache.runners != nil {
			actionsIP = cache.net.IP
		}
		nm := startImageCache(ctx, a, docker, actionsIP, log.With("part", "image-cache"))
		defer nm.stop()
		docker.Mirror, mirror = nm.daemons, &nm
	}
	if !windowsNode {
		rt = docker
	}
	mgr := manager.New(host, c, rt, jit, log)
	if cache != nil {
		mgr.CacheStats = cache.stats
	}
	if mirror != nil {
		mgr.ImageCacheStats = mirror.stats
	}
	// The disk guard shrinks the caches last: the image cache first (Docker Hub has it all), then
	// the Actions cache.
	var shrinks []func(int64) int64
	for _, f := range []func(int64) int64{mirror.shrinkFunc(), cache.shrinkFunc()} {
		if f != nil {
			shrinks = append(shrinks, f)
		}
	}
	var shrink func(int64) int64
	if len(shrinks) > 0 {
		shrink = func(n int64) int64 {
			var freed int64
			for _, f := range shrinks {
				if freed >= n {
					break
				}
				freed += f(n - freed)
			}
			return freed
		}
	}
	if windowsNode {
		log.Info("disk guard off: it cleans up Docker's disk; a Windows node removes each runner's directory when the runner ends")
	} else if guard := newDiskGuard(host, docker, shrink, log.With("part", "disk")); guard != nil {
		mgr.DiskStats = guard.Stats
		go watchDisk(ctx, guard)
	} else {
		log.Warn("disk guard off (diskGuard.off in host.json): keep a cleanup of Docker's disk of your own")
	}
	mgr.Release = release
	mgr.Jobs, mgr.DaemonName = openJobStats(log), runtime.DaemonName
	if coord != nil {
		coord.mgr, coord.push = mgr, push
		mgr.Coordinated = map[string]bool{}
		for n := range coord.classes {
			mgr.Coordinated[n] = true
		}
	}
	if !windowsNode {
		if half, err := docker.RemoveCreated(ctx); err != nil {
			log.Warn("containers that were created and never started not cleaned up", "error", err)
		} else if len(half) > 0 {
			log.Info("removed containers that were created and never started", "containers", half)
		}
	}
	if err := mgr.Adopt(ctx); err != nil {
		return fmt.Errorf("adopt running runners: %w", err)
	}
	if !windowsNode {
		go watchDaemons(ctx, docker, log.With("part", "docker"))
	}
	// A Windows node serves its status page on the machine itself without statusAddr.
	if ln, err := listenStatus(host.StatusAddr); err != nil {
		log.Error("status server", "error", err)
	} else if ln != nil {
		// Runners on the caches' networks reach the caches, not the status port.
		var status http.Handler = mgr
		if cache != nil {
			status = notFromRunners(cache.net, status)
		}
		if mirror != nil {
			status = notFromRunners(mirror.net, status)
		}
		link, edit := overviewLink(host)
		srv := &http.Server{Handler: statusPage(status, nodeTail, link, edit), ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("status server", "error", err)
			}
		}()
		defer srv.Close()
		url := statusURL(ln.Addr())
		log.Info("status page", "url", url)
		if nodeTray != nil {
			nodeTray.setURL(url)
		}
	}
	if nodeTray != nil {
		nodeTray.setStatus(mgr.Status)
	}

	// wg holds what must finish before the process may end: the sign-off at the overview and the
	// sessions with GitHub.
	var wg sync.WaitGroup
	if r := host.Report; r != nil {
		token := os.Getenv(r.TokenEnv)
		if token == "" {
			return fmt.Errorf("report: environment variable %s is empty", r.TokenEnv)
		}
		rep := &manager.Reporter{URL: r.URL, Token: token, Interval: time.Duration(r.IntervalSeconds) * time.Second,
			Log: log.With("part", "report")}
		if u := host.Update; u != nil && windowsNode {
			// Ending the node is how its update goes on: the helper starts the new program.
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			quit := func() { quitting.Store(true); cancel() }
			rep.Updater = newExeUpdater(ctx, u, auth, path, quit, log.With("part", "update"))
		} else if u != nil {
			rep.Updater = newUpdater(ctx, u, auth, docker, log.With("part", "update"))
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rep.Run(ctx, mgr)
		}()
	}

	if o := host.Overrides; o != nil {
		token, tokenFunc := auth.reader(o.TokenEnv, o.Repo)
		src := &override.Source{Repo: o.Repo, Branch: o.Branch, Path: o.Path, Token: token, TokenFunc: tokenFunc}
		go override.Watch(ctx, src, override.Every(time.Duration(o.IntervalSeconds)*time.Second), nil, mgr.SetOverrides, log.With("part", "overrides"))
	} else if r := host.Report; r != nil {
		// Without a repository of its own, a node follows the overrides the coordinator keeps.
		u, err := overviewURL(r.URL, override.HostPath)
		if err != nil {
			return err
		}
		src := &override.Coordinator{URL: u, Token: os.Getenv(r.TokenEnv)}
		push.knownOverrides = src.Version
		go override.Watch(ctx, src, push.every(time.Minute), push.overrides, mgr.SetOverrides, log.With("part", "overrides"))
	}

	if !windowsNode {
		go watchUsage(ctx, mgr, log.With("part", "usage"))
	}
	go newSpeedWatch(mgr, root, c.CPUs, log.With("part", "speed")).run(ctx)
	if e := host.ExternalLoad; e != nil && windowsNode {
		log.Warn("externalLoad is ignored: it measures Docker containers, which a Windows node does not run")
	} else if e != nil {
		go watchExternal(ctx, mgr, e, log.With("part", "external"))
	}

	go watchSleep(ctx, sleepCheck, func(slept time.Duration) { gh.resumed(slept, log) })
	for _, cl := range mgr.Offered() {
		if host.IsCoordinated(cl) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			gh.listen(ctx, managerTarget{mgr}, cl, log.With("class", cl.Name))
		}()
	}
	if coord != nil {
		log.Info("the jobs of the coordinated classes come from the coordinator", "url", coord.base+dispatch.PollPath, "classes", coord.names())
		wg.Add(1)
		go func() {
			defer wg.Done()
			coord.run(ctx)
		}()
	}
	err = mgr.Run(ctx, 30*time.Second)
	wg.Wait()
	if coord != nil {
		coord.signOff(ctx)
	}
	if changed.Load() {
		return errCatalogChanged
	}
	return err
}

// watchUsage measures what every runner container uses every 15 seconds, for the status page
// and the job statistics.
func watchUsage(ctx context.Context, mgr *manager.Manager, log *slog.Logger) {
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		usage, err := runtime.Docker{}.Usage(ctx, mgr.MeasureNames())
		if err != nil {
			log.Debug("runner usage not measured", "error", err)
		} else {
			byName := make(map[string]manager.Usage, len(usage))
			for n, u := range usage {
				byName[n] = manager.Usage{CPUPercent: u.CPUPercent, MemoryMB: u.MemoryMB, MemoryLimitMB: u.MemoryLimitMB, MemoryMaxEvents: u.MemoryMaxEvents, OOMKills: u.OOMKills, CPUs: u.CPUs}
			}
			mgr.ObserveUsage(byName)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// watchDaemons removes the Docker daemons of runners that are gone (runner.docker), at once and
// then every minute, so what their jobs pulled and built never stays on the node.
func watchDaemons(ctx context.Context, docker runtime.Docker, log *slog.Logger) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if removed, err := docker.RemoveOrphanDaemons(ctx); err != nil {
			log.Warn("Docker daemons of finished runners not removed", "error", err)
		} else if len(removed) > 0 {
			log.Info("removed Docker daemons of finished runners", "containers", removed)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// watchExternal measures the load of the containers outside the runners every 30 seconds.
func watchExternal(ctx context.Context, mgr *manager.Manager, e *config.ExternalLoad, log *slog.Logger) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	window := time.Duration(e.WindowMinutes) * time.Minute
	for {
		cpu, mem, err := runtime.Docker{}.External(ctx, e.Ignored)
		if err != nil {
			log.Warn("external load not measured", "error", err)
		} else {
			mgr.ObserveExternal(cpu, mem, window)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// catalogWatch reads the shared classes (config.Catalog) and notices when they change.
type catalogWatch struct {
	src   *override.Source
	local *config.Host
	log   *slog.Logger
	// classes is the JSON of the classes in force, to compare with later reads.
	classes []byte
}

// load reads the catalog and returns the host with its classes. With retry it tries again until
// it succeeds, so a host that starts while GitHub is unreachable waits instead of failing.
func (w *catalogWatch) load(ctx context.Context, retry bool) (*config.Host, error) {
	wait := 10 * time.Second
	for {
		h, err := w.read(ctx)
		if err == nil || !retry {
			return h, err
		}
		w.log.Warn("catalog not read, trying again", "error", err, "in", wait)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, 5*time.Minute)
	}
}

func (w *catalogWatch) read(ctx context.Context) (*config.Host, error) {
	raw, _, err := w.src.Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("catalog %s %s:%s: %w", w.src.Repo, w.src.Branch, w.src.Path, err)
	}
	h, err := w.local.WithCatalog(raw)
	if err != nil {
		return nil, err
	}
	w.classes, _ = json.Marshal(h.Classes)
	return h, nil
}

// watch reads the catalog every interval and calls restart when the host's classes changed. A
// file that cannot be read or is invalid changes nothing: the host keeps its classes.
func (w *catalogWatch) watch(ctx context.Context, interval time.Duration, restart func()) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		before := w.classes
		if _, err := w.read(ctx); err != nil {
			w.log.Warn("catalog not applied, keeping the classes in force", "error", err)
			w.classes = before
			continue
		}
		if !bytes.Equal(before, w.classes) {
			w.log.Info("catalog changed, restarting with the new classes")
			restart()
			return
		}
	}
}
