package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/coolcow/arsch/internal/actionscache"
	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/runtime"
)

// nodeCache is the node's running Actions cache (docs/actions-cache.md).
type nodeCache struct {
	// runners is what Docker gives the runners of classes with actionsCache; nil when the
	// cache does not work, and they use GitHub's.
	runners *runtime.Cache
	stats   func() actionscache.Stats
	stop    func()
}

// startActionsCache opens the cache's store, puts the scheduler on the cache's network and
// answers the runners there. When any of that fails, the node runs on and its runners use
// GitHub's cache; the page shows why.
func startActionsCache(ctx context.Context, a *config.ActionsCache, d runtime.Docker, log *slog.Logger) nodeCache {
	limits := actionscache.Limits{MaxBytes: a.MaxBytes(), MinFreeBytes: a.MinFreeBytes(), MaxAge: time.Duration(a.MaxAgeDays) * 24 * time.Hour}
	failed := func(err error) nodeCache {
		log.Error("actions cache off: the runners use GitHub's cache", "error", err)
		msg := err.Error()
		return nodeCache{stats: func() actionscache.Stats {
			return actionscache.Stats{MaxBytes: limits.MaxBytes, MinFreeBytes: limits.MinFreeBytes, Error: msg}
		}, stop: func() {}}
	}
	store, err := actionscache.Open(a.Dir, limits)
	if err != nil {
		return failed(fmt.Errorf("open %s: %w", a.Dir, err))
	}
	c := runtime.DefaultCache
	u, _ := url.Parse(actionscache.Upstream)
	srv, err := actionscache.NewServer(store, actionscache.NewVerifier().Verify, c.URL, u, log)
	if err != nil {
		return failed(err)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", runtime.CachePort))
	if err != nil {
		return failed(err)
	}
	if err := d.SetUpCache(ctx, c); err != nil {
		_ = ln.Close()
		return failed(err)
	}
	// No read or write limit: an archive may take minutes. Idle connections close.
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	go func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("actions cache server", "error", err)
		}
	}()
	sweepCtx, cancel := context.WithCancel(ctx)
	go func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			if err := store.Sweep(); err != nil {
				log.Warn("actions cache sweep", "error", err)
			}
			select {
			case <-sweepCtx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	st := store.Stats()
	log.Info("actions cache on", "dir", a.Dir, "maxGB", a.MaxGB, "usedBytes", st.UsedBytes, "entries", st.Entries, "url", c.URL)
	return nodeCache{runners: &c, stats: store.Stats, stop: func() {
		cancel()
		_ = hs.Close()
		_ = store.Sweep()
	}}
}
