package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// Handler serves the coordinator's paths to the machines (PollPath, RunnerPath, ReleasePath).
// Auth names the machine of a request by its report token, or returns 401 or 403.
type Handler struct {
	C    *Coordinator
	Auth func(*http.Request) (host string, status int)
	Log  *slog.Logger
	// Wait is how long a poll waits for news (default PollWait).
	Wait time.Duration
}

func fail(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	host, status := h.Auth(req)
	switch status {
	case http.StatusUnauthorized:
		fail(w, status, "unauthorized", "a machine's report token is needed")
		return
	case http.StatusForbidden:
		fail(w, status, "revoked", "this machine's token is revoked")
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 256<<10))
	w.Header().Set("Cache-Control", "no-store")
	switch req.URL.Path {
	case PollPath:
		var p Poll
		if err := dec.Decode(&p); err != nil {
			fail(w, http.StatusBadRequest, "bad_request", "the body must be a poll")
			return
		}
		wait := h.Wait
		if wait == 0 {
			wait = PollWait
		}
		writeJSON(w, h.C.Poll(req.Context(), host, p, wait))
	case RunnerPath, ReleasePath:
		var r RunnerRequest
		if err := dec.Decode(&r); err != nil || r.Class == "" || r.Repo == "" || r.Runner == "" {
			fail(w, http.StatusBadRequest, "bad_request", "the body must be {\"class\", \"repo\", \"runner\"}")
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 45*time.Second)
		defer cancel()
		var refused errRefused
		if req.URL.Path == RunnerPath {
			jit, err := h.C.JIT(ctx, host, r)
			switch {
			case errors.As(err, &refused):
				fail(w, http.StatusForbidden, "refused", err.Error())
			case err != nil:
				h.Log.Warn("no runner configuration from GitHub", "host", host, "class", r.Class, "runner", r.Runner, "error", err)
				fail(w, http.StatusBadGateway, "github", "GitHub registered no runner: "+err.Error())
			default:
				writeJSON(w, RunnerAnswer{JIT: jit})
			}
			return
		}
		busy, err := h.C.Release(ctx, host, r)
		switch {
		case errors.As(err, &refused):
			fail(w, http.StatusForbidden, "refused", err.Error())
		case err != nil:
			fail(w, http.StatusBadGateway, "github", "GitHub did not say whether the runner has a job: "+err.Error())
		default:
			writeJSON(w, ReleaseAnswer{Busy: busy})
		}
	default:
		fail(w, http.StatusNotFound, "not_found", "unknown path")
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
