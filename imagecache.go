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
	stop  func()
}

// startImageCache opens the cache's store, puts the scheduler on the cache's network and
// answers the daemons there as a registry mirror. When any of that fails, the node runs on
// and the daemons pull from Docker Hub; the page shows why.
func startImageCache(ctx context.Context, a *config.ImageCache, d runtime.Docker, log *slog.Logger) nodeMirror {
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
	// Only on the cache's network, not on the scheduler's other addresses.
	ln, err := net.Listen("tcp", net.JoinHostPort(cn.IP, strconv.Itoa(runtime.MirrorPort)))
	if err != nil {
		return failed(err)
	}
	// No read or write limit: a layer may take minutes. Idle connections close.
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	go func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("image cache server", "error", err)
		}
	}()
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
	log.Info("image cache on", "dir", a.Dir, "maxGB", a.MaxGB, "usedBytes", st.UsedBytes, "items", st.Items, "url", m.URL)
	return nodeMirror{daemons: &m, net: cn, stats: store.Stats, stop: func() {
		cancel()
		sctx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = hs.Shutdown(sctx)
		_ = store.Sweep()
	}}
}
