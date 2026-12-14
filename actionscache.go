package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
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
	// net is where the scheduler meets the runners.
	net   runtime.CacheNet
	stats func() actionscache.Stats
	// shrink gives up the least recently used entries, for the disk guard; nil when the cache
	// does not work.
	shrink func(int64) int64
	stop   func()
}

// notFromRunners refuses what the runners send to the scheduler through the cache's network
// (its status server listens on all addresses): they reach the cache, nothing else. Docker may
// bring a published port in through that network too; that comes from the gateway or from
// outside the network's subnet, and stays allowed.
func notFromRunners(n runtime.CacheNet, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && n.IP != "" {
			local, _, err := net.SplitHostPort(a.String())
			remote, _, rerr := net.SplitHostPort(r.RemoteAddr)
			if err == nil && local == n.IP && (rerr != nil || n.FromRunner(net.ParseIP(remote))) {
				http.Error(w, "not for runners", http.StatusForbidden)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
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
	cn, err := d.SetUpCache(ctx, c)
	if err != nil {
		return failed(err)
	}
	if cn.Subnet == nil {
		log.Warn("actions cache: no subnet of the cache's network known; the status port refuses everything that comes in through it", "network", c.Network)
	}
	// Only on the cache's network, not on the scheduler's other addresses.
	ln, err := net.Listen("tcp", net.JoinHostPort(cn.IP, strconv.Itoa(runtime.CachePort)))
	if err != nil {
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
	return nodeCache{runners: &c, net: cn, stats: store.Stats, shrink: store.Shrink, stop: func() {
		cancel()
		// Calls in flight get the few seconds the scheduler has to stop (compose.yml).
		sctx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = hs.Shutdown(sctx)
		_ = store.Sweep()
	}}
}

// shrinkFunc is the cache's shrink for the disk guard; nil without a working cache.
func (c *nodeCache) shrinkFunc() func(int64) int64 {
	if c == nil {
		return nil
	}
	return c.shrink
}
