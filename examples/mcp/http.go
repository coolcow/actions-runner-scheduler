package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxMessage bounds one MCP message. The largest this server expects is a prio_set call.
const maxMessage = 1 << 20

// handler serves MCP over Streamable HTTP at POST /mcp, and GET /healthz for health checks.
//
// Every request to /mcp carries the API token of its sender as a bearer token, and this server
// acts for the sender with exactly that token. It holds no token of its own, so it cannot do
// more for anyone than the overview's API allows them.
func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", s.serveMCP)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	})
	return mux
}

func (s *server) serveMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodPost {
		// Nothing to GET and nothing to DELETE in either era of the protocol: the server opens
		// no stream of its own and has no sessions a client could end.
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "MCP messages are sent with POST", http.StatusMethodNotAllowed)
		return
	}
	// A web page must not use this server with what a browser sends along (DNS rebinding): a
	// request that names another origin than the server itself is refused.
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			http.Error(w, "requests from web pages of another origin are not accepted", http.StatusForbidden)
			return
		}
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="mcp"`)
		http.Error(w, "an API token of the overview is required: Authorization: Bearer <token>", http.StatusUnauthorized)
		return
	}
	info, err := s.who(r.Context(), token)
	if err != nil {
		s.refuse(w, err)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessage))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, fmt.Sprintf("the message is larger than %d bytes", maxMessage), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "the message could not be read", http.StatusBadRequest)
		return
	}
	a := s.handle(r.Context(), raw, caller{token: token, info: info}, r.Header)
	if a == nil {
		w.WriteHeader(http.StatusAccepted) // a notification: taken, and nothing to say
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_ = json.NewEncoder(w).Encode(a.body)
}

// refuse answers a request whose token the overview did not accept, or could not be asked about.
func (s *server) refuse(w http.ResponseWriter, err error) {
	var e *apiError
	switch {
	case errors.As(err, &e) && e.Status == http.StatusUnauthorized:
		w.Header().Set("WWW-Authenticate", `Bearer realm="mcp", error="invalid_token"`)
		http.Error(w, e.Message, http.StatusUnauthorized)
	case errors.As(err, &e) && e.Status == http.StatusForbidden:
		http.Error(w, e.Message, http.StatusForbidden)
	case errors.As(err, &e) && e.Status == http.StatusTooManyRequests:
		if e.RetryAfter != "" {
			w.Header().Set("Retry-After", e.RetryAfter)
		}
		http.Error(w, e.Message, http.StatusTooManyRequests)
	default:
		// The overview is down, or the URL this server has for it is wrong. What exactly is in
		// the log; a caller whose token nobody has checked yet learns only that it is so.
		if e != nil {
			s.log.Warn("overview does not answer as the API", "status", e.Status, "error", e.Message)
		}
		http.Error(w, "the overview behind this MCP server does not answer", http.StatusBadGateway)
	}
}

// serveHTTP serves the handler on addr until ctx ends; ready gets the address it listens on.
func (s *server) serveHTTP(ctx context.Context, addr string, ready func(net.Addr)) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if ready != nil {
		ready(l.Addr())
	}
	srv := &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(stop)
}
