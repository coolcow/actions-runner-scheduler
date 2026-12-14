package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/view"
)

// errNotConfigured: the overview keeps no configuration for this machine yet.
var errNotConfigured = errors.New("the overview keeps no configuration for this machine yet")

// centralWatch reads this machine's configuration from the overview (config.Central) and
// notices when it changes. The last one it read stays in a file, so the machine can start while
// the overview is down.
type centralWatch struct {
	local *config.Host
	// own is the machine's host.json, offered to the overview when it keeps none for the
	// machine yet.
	own    []byte
	url    string
	token  string
	client *http.Client
	log    *slog.Logger
	// version and host are those in force: the overview's version, and the machine's
	// configuration as JSON, to tell a change that matters to this machine.
	version string
	host    []byte
	// mu guards version, which the coordinator's poll reads (pushed).
	mu sync.Mutex
}

// configURL is the configuration endpoint of the overview that takes reports at reportURL.
func configURL(reportURL string) (string, error) {
	return overviewURL(reportURL, view.HostConfigPath)
}

// overviewURL is path at the overview that takes reports at reportURL.
func overviewURL(reportURL, path string) (string, error) {
	u, err := url.Parse(reportURL)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("report url %q is no URL", reportURL)
	}
	if base, ok := strings.CutSuffix(u.Path, "/api/report"); ok {
		u.Path = base + path
	} else {
		u.Path = path
	}
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

func newCentralWatch(local *config.Host, own []byte, log *slog.Logger) (*centralWatch, error) {
	u, err := configURL(local.Report.URL)
	if err != nil {
		return nil, err
	}
	token := os.Getenv(local.Report.TokenEnv)
	if token == "" {
		return nil, fmt.Errorf("central: the configuration comes with the report token, and environment variable %s is empty", local.Report.TokenEnv)
	}
	return &centralWatch{local: local, own: own, url: u, token: token, client: &http.Client{Timeout: 30 * time.Second}, log: log}, nil
}

// load reads the configuration. When the overview keeps none for this machine and its host.json
// has classes, it offers that host.json first. When the overview cannot be reached, it starts
// with the last configuration it read. With retry it tries again until one of these works.
func (w *centralWatch) load(ctx context.Context, retry bool) (*config.Host, error) {
	wait := 10 * time.Second
	offered := false
	for {
		h, err := w.read(ctx, "")
		if errors.Is(err, errNotConfigured) && !offered && (len(w.local.Classes) > 0 || w.local.Catalog != nil) {
			offered = true
			if err = w.offer(ctx); err == nil {
				w.log.Info("the overview took over this machine's host.json; from now on its configuration is kept there")
				continue
			}
		}
		if err == nil {
			return h, nil
		}
		if !errors.Is(err, errNotConfigured) {
			if h, cerr := w.cached(); cerr == nil {
				w.log.Warn("configuration not read from the overview, starting with the last one read", "error", err, "file", w.local.Central.CacheFile)
				return h, nil
			}
		}
		if !retry {
			return nil, err
		}
		w.log.Warn("configuration not read from the overview, trying again", "error", err, "in", wait)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, 5*time.Minute)
	}
}

// read gets the configuration; with the version in force it returns nil, nil when nothing changed.
func (w *centralWatch) read(ctx context.Context, version string) (*config.Host, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+w.token)
	if version != "" {
		req.Header.Set("If-None-Match", `"`+version+`"`)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		return nil, nil
	case http.StatusNotFound:
		if bytes.Contains(body, []byte(`"not_configured"`)) {
			return nil, errNotConfigured
		}
		return nil, fmt.Errorf("%s: HTTP 404 (does the overview keep configurations? coordinator in its view.json)", w.url)
	default:
		return nil, fmt.Errorf("%s: HTTP %d %s", w.url, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return w.apply(body)
}

// apply makes the machine's configuration of an answer of the overview, and keeps the answer.
func (w *centralWatch) apply(body []byte) (*config.Host, error) {
	var c view.HostConfig
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, fmt.Errorf("configuration from the overview: %w", err)
	}
	h, err := w.local.FromOverview(c.Host, c.Classes)
	if err != nil {
		return nil, fmt.Errorf("configuration from the overview: %w", err)
	}
	w.mu.Lock()
	w.version = c.Version
	w.mu.Unlock()
	w.host, _ = json.Marshal(h)
	if err := writeCache(w.local.Central.CacheFile, body); err != nil {
		w.log.Warn("last configuration not kept for a start without the overview", "error", err)
	}
	return h, nil
}

func writeCache(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (w *centralWatch) cached() (*config.Host, error) {
	body, err := os.ReadFile(w.local.Central.CacheFile)
	if err != nil {
		return nil, err
	}
	return w.apply(body)
}

// offer hands the machine's host.json to the overview.
func (w *centralWatch) offer(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(w.own))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+w.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusConflict {
		return fmt.Errorf("the overview did not take this machine's host.json: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// current is the version of the configuration in force.
func (w *centralWatch) current() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.version
}

// watch reads the configuration after each interval, or at once on wake (the coordinator said
// it changed), and calls restart when this machine's part of it changed. A configuration that
// cannot be read or is invalid changes nothing.
func (w *centralWatch) watch(ctx context.Context, interval func() time.Duration, wake <-chan struct{}, restart func()) {
	for {
		t := time.NewTimer(interval())
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-wake:
		case <-t.C:
		}
		t.Stop()
		before, version := w.host, w.current()
		h, err := w.read(ctx, version)
		if err != nil {
			if ctx.Err() == nil {
				w.log.Warn("configuration from the overview not applied, keeping the one in force", "error", err)
			}
			w.host = before
			w.mu.Lock()
			w.version = version
			w.mu.Unlock()
			continue
		}
		if h != nil && !bytes.Equal(before, w.host) {
			w.log.Info("configuration changed at the overview, restarting with it")
			restart()
			return
		}
	}
}
