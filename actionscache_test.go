package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTheStatusIsNotForRunners(t *testing.T) {
	h := notFromRunners("172.30.0.2", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for local, want := range map[string]int{"172.30.0.2:8095": 403, "127.0.0.1:8095": 200, "172.18.0.5:8095": 200} {
		addr, _ := net.ResolveTCPAddr("tcp", local)
		r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("on %s: %d, want %d", local, w.Code, want)
		}
	}
}
