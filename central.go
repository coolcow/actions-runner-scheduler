package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coolcow/arsch/internal/api"
	"github.com/coolcow/arsch/internal/central"
	"github.com/coolcow/arsch/internal/dispatch"
	"github.com/coolcow/arsch/internal/ghapp"
	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/version"
	"github.com/coolcow/arsch/internal/view"
)

// The coordinator (`-coordinator`) is a process of its own beside the overview: it keeps the
// machines' configuration and the GitHub App's key, and answers the machines' sign-in and
// configuration and the settings of the page and the API. The overview holds neither; it
// forwards these paths to the service, and a reverse proxy may send them there directly.

// centralPaths are what the coordinator answers, as patterns of http.ServeMux.
func centralPaths() []string {
	return []string{
		ghapp.TokenPath,
		view.HostConfigPath,
		dispatch.PollPath,
		dispatch.RunnerPath,
		dispatch.ReleasePath,
		api.Prefix + "/config",
		api.Prefix + "/config/",
		api.PageConfigPrefix + "/",
	}
}

// overridePaths are what the coordinator answers in addition when it keeps the overrides
// (view.Config.OverridesAtCoordinator): the nodes' reading, the API's operations and, with
// api.pageOverrides, the page's form.
func overridePaths(cfg *view.Config) []string {
	paths := []string{override.HostPath}
	if cfg.API != nil {
		paths = append(paths, api.Prefix+"/overrides", api.Prefix+"/overrides/")
		if cfg.API.PageOverrides {
			paths = append(paths, api.PagePrefix, api.PagePrefix+"/")
		}
	}
	return paths
}

// vouched are the page's paths the overview vouches for at the coordinator.
func vouched(path string) bool {
	return strings.HasPrefix(path, api.PageConfigPrefix+"/") || path == api.PagePrefix || strings.HasPrefix(path, api.PagePrefix+"/")
}

// forwardTo passes requests on to the coordinator at target, headers and all: the service
// checks the tokens itself. The page's settings carry no token of their own (the page sits
// behind a login), so the overview vouches for them with view.OverviewKeyHeader, derived from
// the secret both share; a request that arrives with that header already loses it.
func forwardTo(target, secret string, log *slog.Logger) (http.Handler, error) {
	u, err := url.Parse(target)
	if err != nil {
		return nil, fmt.Errorf("central.url: %w", err)
	}
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(u)
			r.SetXForwarded()
			r.Out.Header.Del(view.OverviewKeyHeader)
			if secret != "" && vouched(r.In.URL.Path) {
				r.Out.Header.Set(view.OverviewKeyHeader, view.OverviewKey(secret))
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Warn("the coordinator does not answer", "url", target, "path", r.URL.Path, "error", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"central_unreachable","message":"the coordinator does not answer"}}` + "\n"))
		},
	}, nil
}

// runCentral runs the coordinator with the overview's configuration file: both read the
// same view.json, and each uses its part of it.
func runCentral(path string, log *slog.Logger) error {
	cfg, err := view.Load(path)
	if err != nil {
		return err
	}
	if cfg.Central == nil {
		return errors.New("the coordinator needs coordinator in " + path)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	handler, err := centralService(ctx, cfg, os.Getenv, log)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.Central.Listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	log.Info("coordinator listening", "addr", cfg.Central.Listen, "version", version.Get())
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return ctx.Err()
}

// centralService builds what the coordinator serves. It checks the machines' tokens and the
// API tokens with the overview's secret, so it needs the same one. env reads an environment
// variable.
func centralService(ctx context.Context, cfg *view.Config, env func(string) string, log *slog.Logger) (http.Handler, error) {
	secret := env(cfg.TokenEnv)
	if secret == "" {
		return nil, fmt.Errorf("environment variable %s is empty: the coordinator checks tokens with the overview's secret", cfg.TokenEnv)
	}
	store, err := central.Open(cfg.Central.Dir)
	if err != nil {
		return nil, err
	}
	// The registry only checks the machines' tokens here; the reports go to the overview.
	machines := view.NewRegistry(cfg, secret)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	// Its build, for the overview's page: the coordinator has no port of its own to look at.
	mux.HandleFunc("GET "+view.CoordinatorVersionPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(view.VersionAnswer{Version: version.Get(), SchedulerVersion: version.Scheduler})
	})
	mux.Handle(view.HostConfigPath, &view.HostConfigs{Hosts: machines, Store: store, Log: log.With("part", "config")})
	log.Info("machines with coordinator in their host.json read their configuration at "+view.HostConfigPath, "dir", cfg.Central.Dir)
	if a := cfg.GitHubApp; a != nil {
		key, err := os.ReadFile(a.PrivateKeyFile)
		if err != nil {
			return nil, fmt.Errorf("githubApp.privateKeyFile: %w", err)
		}
		app, err := ghapp.New(a.ClientID, a.InstallationID, key)
		if err != nil {
			return nil, err
		}
		mux.Handle(ghapp.TokenPath, &view.Broker{Hosts: machines, App: app, Log: log.With("part", "broker"),
			Allowed: updaterReads(cfg.SelfUpdate, allowedRepos(store, cfg.Central.OwnConfigNodes, log.With("part", "broker")))})
		log.Info("machines sign in to GitHub through the coordinator at "+ghapp.TokenPath, "clientId", a.ClientID)
		// The coordinator: one scale set per class for the machines with coordinated in their
		// configuration. It listens to GitHub only for classes such a machine offers.
		clog := log.With("part", "coordinator")
		coord := dispatch.New(ctx, &coordGitHub{app: app, log: clog}, clog)
		coord.Allowed = allowedClasses(store, cfg.Central.OwnConfigNodes, clog)
		// Every answer tells the node the versions of its configuration and of the overrides, and
		// a change answers the waiting polls at once: the nodes need not poll for them.
		keeps := cfg.OverridesAtCoordinator()
		coord.Versions = func(host string) dispatch.Versions {
			var v dispatch.Versions
			if _, _, version, err := store.Effective(host); err == nil {
				v.Config = version
			}
			if keeps {
				v.Overrides = store.Overrides().Version()
			}
			return v
		}
		store.OnChange = coord.Wake
		go coord.Run(ctx)
		h := &dispatch.Handler{C: coord, Auth: machines.Authenticate, Log: clog}
		for _, p := range []string{dispatch.PollPath, dispatch.RunnerPath, dispatch.ReleasePath} {
			mux.Handle(p, h)
		}
		// What it did and why, for the overview's page: only through the overview.
		mux.Handle("GET "+dispatch.JournalPath, fromOverview(secret, dispatch.JournalHandler(coord)))
		log.Info("coordinated machines take their jobs from the coordinator at " + dispatch.PollPath)
	} else {
		for _, p := range []string{dispatch.PollPath, dispatch.RunnerPath, dispatch.ReleasePath} {
			mux.HandleFunc(p, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"coordinator_off","message":"the coordinator needs githubApp in view.json"}` + "\n"))
			})
		}
	}
	keepOverrides := cfg.OverridesAtCoordinator()
	if keepOverrides {
		mux.Handle(override.HostPath, &view.HostOverrides{Hosts: machines, File: store.Overrides(), Log: log.With("part", "overrides")})
		log.Info("the coordinator keeps the priority overrides; nodes read them at " + override.HostPath)
	}
	if cfg.API != nil {
		meta := view.Meta{Version: version.Get(), Config: cfg.API.PageConfig}
		rest := api.New(cfg, secret, nil, nil, "", meta, log.With("part", "api"))
		rest.SetCentral(store)
		mux.Handle(api.Prefix+"/config", rest)
		mux.Handle(api.Prefix+"/config/", rest)
		log.Info("API tokens of level admin read and change the configuration at " + api.Prefix + "/config")
		if cfg.API.PageConfig {
			mux.Handle(api.PageConfigPrefix+"/", fromOverview(secret, rest.ConfigPage()))
			log.Info("the page reads and changes the configuration at " + api.PageConfigPrefix + "; keep it behind a login")
		}
		if keepOverrides {
			rest.KeepOverrides(store.Overrides())
			mux.Handle(api.Prefix+"/overrides", rest)
			mux.Handle(api.Prefix+"/overrides/", rest)
			if cfg.API.PageOverrides {
				page := fromOverview(secret, rest.Page())
				mux.Handle(api.PagePrefix, page)
				mux.Handle(api.PagePrefix+"/", page)
			}
		}
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not found: the coordinator answers only the machines' sign-in and configuration and the settings", http.StatusNotFound)
	})
	return mux, nil
}

// allowedClasses names the classes a node may offer the coordinator: those of its
// configuration, when the coordinator keeps it (read at most every 30 seconds per node). A
// node with its own host.json may offer any class with ownConfigNodes, and none without.
func allowedClasses(store *central.Store, ownConfigNodes bool, log *slog.Logger) func(string) (map[string]bool, bool) {
	type entry struct {
		at    time.Time
		keys  map[string]bool
		known bool
	}
	var mu sync.Mutex
	cache := map[string]entry{}
	return func(host string) (map[string]bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		if e, ok := cache[host]; ok && time.Since(e.at) < 30*time.Second {
			return e.keys, e.known
		}
		e := entry{at: time.Now()}
		classes, all, err := store.HostClasses(host)
		switch {
		case errors.Is(err, central.ErrNotFound):
			// known with no class at all refuses every offer.
			e.known = !ownConfigNodes
		case err != nil:
			// Refuse rather than guess: the configuration is there, but unreadable.
			log.Warn("configuration of a coordinated machine not read; its classes are refused", "host", host, "error", err)
			e.known = true
		case all:
			e.known, e.keys = true, map[string]bool{}
			for _, c := range classes {
				e.keys[dispatch.Class{Name: c.Name, Repo: c.Repo}.Key()] = true
			}
		}
		cache[host] = e
		return e.keys, e.known
	}
}

// allowedRepos decides which repositories a node may get GitHub tokens for: those its
// configuration in the coordinator names (HostRepos), read at most every 30 seconds per node.
// A node whose configuration the coordinator does not keep gets tokens for any repository of
// the app with ownConfigNodes, and none without.
func allowedRepos(store *central.Store, ownConfigNodes bool, log *slog.Logger) func(host, purpose string, repos []string) (bool, string) {
	type entry struct {
		at            time.Time
		runners, read map[string]bool
		err           error
	}
	var mu sync.Mutex
	cache := map[string]entry{}
	return func(host, purpose string, repos []string) (bool, string) {
		mu.Lock()
		e, ok := cache[host]
		if !ok || time.Since(e.at) >= 30*time.Second {
			e = entry{at: time.Now()}
			e.runners, e.read, e.err = store.HostRepos(host)
			cache[host] = e
		}
		mu.Unlock()
		switch {
		case errors.Is(e.err, central.ErrNotFound):
			if ownConfigNodes {
				return true, ""
			}
			return false, "the coordinator keeps no configuration for " + host + ": add the node (Settings, Add a node), or set coordinator.ownConfigNodes in view.json"
		case e.err != nil:
			log.Warn("configuration of a node not read; its tokens are refused", "host", host, "error", e.err)
			return false, "the coordinator cannot read the configuration of " + host
		}
		allowed := e.runners
		if purpose == ghapp.PurposeRead {
			allowed = e.read
		}
		for _, r := range repos {
			if !allowed[r] {
				return false, "the configuration of " + host + " does not name " + r + " for " + purpose
			}
		}
		return true, ""
	}
}

// updaterReads lets the overview's updater (selfUpdate.updater) read the source repository it
// follows, and nothing else; every other request goes to next.
func updaterReads(su *view.SelfUpdate, next func(host, purpose string, repos []string) (bool, string)) func(host, purpose string, repos []string) (bool, string) {
	return func(host, purpose string, repos []string) (bool, string) {
		if su != nil && host == su.Updater {
			if purpose == ghapp.PurposeRead && len(repos) == 1 && strings.EqualFold(repos[0], su.Repo) {
				return true, ""
			}
			return false, "the updater may only read " + su.Repo
		}
		return next(host, purpose, repos)
	}
}

// fromOverview lets through only requests the overview forwarded (view.OverviewKeyHeader): the
// page's settings carry no token, so whoever reaches the coordinator past the overview could
// otherwise change every node's configuration and issue node tokens.
func fromOverview(secret string, next http.Handler) http.Handler {
	want := []byte(view.OverviewKey(secret))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(view.OverviewKeyHeader)), want) != 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"forbidden_origin","message":"the page's settings reach the coordinator only through the overview"}}` + "\n"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
