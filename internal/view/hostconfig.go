package view

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/coolcow/arsch/internal/central"
)

// HostConfigPath is where a machine with `coordinator` in its host.json reads its configuration.
const HostConfigPath = "/api/host/config"

// HostConfig is what a machine reads at HostConfigPath.
type HostConfig struct {
	// Version changes whenever Host or Classes change.
	Version string `json:"version"`
	// Host is the machine's host.json without its local settings (config.LocalKeys).
	Host json.RawMessage `json:"host"`
	// Classes is the file of shared classes, when there is one.
	Classes json.RawMessage `json:"classes,omitempty"`
}

// HostConfigs serves HostConfigPath to the machines, with their report tokens: GET reads the
// machine's configuration, POST offers the machine's own host.json while the overview keeps
// none for it yet (taking a machine over without typing its configuration again).
type HostConfigs struct {
	Hosts *Registry
	Store *central.Store
	Log   *slog.Logger
}

func (c *HostConfigs) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	host, status := c.Hosts.Authenticate(req)
	switch status {
	case http.StatusUnauthorized:
		brokerError(w, status, "unauthorized", "a machine's report token is needed")
		return
	case http.StatusForbidden:
		brokerError(w, status, "revoked", "this machine's token is revoked")
		return
	}
	switch req.Method {
	case http.MethodGet:
		doc, classes, version, err := c.Store.Effective(host)
		if errors.Is(err, central.ErrNotFound) {
			brokerError(w, http.StatusNotFound, "not_configured", "the overview keeps no configuration for "+host+" yet")
			return
		}
		if err != nil {
			c.Log.Error("configuration of a machine not read", "host", host, "error", err)
			brokerError(w, http.StatusInternalServerError, "internal", "the configuration could not be read")
			return
		}
		etag := `"` + version + `"`
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "no-store")
		if req.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(HostConfig{Version: version, Host: doc, Classes: classes})
	case http.MethodPost:
		raw, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<20))
		if err != nil {
			brokerError(w, http.StatusBadRequest, "bad_request", "the body must be the machine's host.json, at most 1 MB")
			return
		}
		switch err := c.Store.Adopt(host, raw); {
		case errors.Is(err, central.ErrExists):
			brokerError(w, http.StatusConflict, "exists", err.Error())
		case err != nil:
			brokerError(w, http.StatusUnprocessableEntity, "invalid", err.Error())
		default:
			c.Log.Info("configuration taken over from a machine", "host", host)
			w.WriteHeader(http.StatusCreated)
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		brokerError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET or POST")
	}
}

// HostOverrides serves override.HostPath to the nodes, with their report tokens: the
// overrides the coordinator keeps, as the file the nodes would read at GitHub.
type HostOverrides struct {
	Hosts *Registry
	File  *central.OverrideFile
	Log   *slog.Logger
}

func (o *HostOverrides) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch _, status := o.Hosts.Authenticate(req); status {
	case http.StatusUnauthorized:
		brokerError(w, status, "unauthorized", "a machine's report token is needed")
		return
	case http.StatusForbidden:
		brokerError(w, status, "revoked", "this machine's token is revoked")
		return
	}
	if req.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		brokerError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET")
		return
	}
	raw, version, err := o.File.Get(req.Context())
	if err != nil {
		o.Log.Error("overrides not read", "error", err)
		brokerError(w, http.StatusInternalServerError, "internal", "the overrides could not be read")
		return
	}
	if raw == nil {
		raw, version = []byte(`{"overrides":[]}`+"\n"), "0"
	}
	etag := `"` + version + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-store")
	if req.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}
