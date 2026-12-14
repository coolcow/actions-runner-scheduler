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

	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/imagecache"
	"github.com/coolcow/arsch/internal/runtime"
)

// nodeMirror is the node's running image cache (docs/configuration.md "Image cache").
type nodeMirror struct {
	// daemons is what Docker gives the Docker daemons of the jobs; nil when the cache does not
	// work, and they pull from Docker Hub.
	daemons *runtime.Mirror
	// net is where the scheduler meets the daemons.
	net   runtime.CacheNet
	stats func() imagecache.Stats
	// shrink gives up the least recently pulled layers, for the disk guard; nil when the cache
	// does not work.
	shrink func(int64) int64
	stop   func()
}

// shrinkFunc is the cache's shrink for the disk guard; nil without a working cache.
func (m *nodeMirror) shrinkFunc() func(int64) int64 {
	if m == nil {
		return nil
	}
	return m.shrink
}

// startImageCache opens the cache's store, puts the scheduler on the image cache's network
// and answers the daemons there as a registry mirror, and also on actionsIP, the scheduler's
// address on the Actions cache's network, when the node has a working one: the daemons of
// classes with actionsCache join that network instead. When any of that fails, the node runs
// on and the daemons pull from Docker Hub; the page shows why.
func startImageCache(ctx context.Context, a *config.ImageCache, d runtime.Docker, actionsIP string, log *slog.Logger) nodeMirror {
	limits := imagecache.Limits{MaxBytes: a.MaxBytes(), MinFreeBytes: a.MinFreeBytes(), MaxAge: time.Duration(a.MaxAgeDays) * 24 * time.Hour}
	failed := func(err error) nodeMirror {
		log.Error("image cache off: the jobs' Docker daemons pull from Docker Hub", "error", err)
		msg := err.Error()
		return nodeMirror{stats: func() imagecache.Stats {
			return imagecache.Stats{MaxBytes: limits.MaxBytes, MinFreeBytes: limits.MinFreeBytes, Error: msg}
		}, stop: func() {}}
	}
	store, err := imagecache.Open(a.Dir, limits)
	if err != nil {
		return failed(fmt.Errorf("open %s: %w", a.Dir, err))
	}
	m := runtime.DefaultMirror
	cn, err := d.SetUpCache(ctx, runtime.Cache{Network: m.Network})
	if err != nil {
		return failed(err)
	}
	u, _ := url.Parse(imagecache.Upstream)
	srv := imagecache.NewServer(store, u, log)
	// Only on the caches' networks, not on the scheduler's other addresses.
	var lns []net.Listener
	for _, ip := range []string{cn.IP, actionsIP} {
		if ip == "" {
			continue
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(ip, strconv.Itoa(runtime.MirrorPort)))
		if err != nil {
			for _, l := range lns {
				_ = l.Close()
			}
			return failed(err)
		}
		lns = append(lns, ln)
	}
	// No read or write limit: a layer may take minutes. Idle connections close.
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	for _, ln := range lns {
		go func() {
			if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("image cache server", "error", err)
			}
		}()
	}
	sweepCtx, cancel := context.WithCancel(ctx)
	go func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			if err := store.Sweep(); err != nil {
				log.Warn("image cache sweep", "error", err)
			}
			select {
			case <-sweepCtx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	st := store.Stats()
	log.Info("image cache on", "dir", a.Dir, "maxGB", a.MaxGB, "usedBytes", st.UsedBytes, "items", st.Items, "network", m.Network)
	return nodeMirror{daemons: &m, net: cn, stats: store.Stats, shrink: store.Shrink, stop: func() {
		cancel()
		sctx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = hs.Shutdown(sctx)
		_ = store.Sweep()
	}}
}
