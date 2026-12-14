package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coolcow/arsch/internal/runtime"
)

func TestTheStatusIsNotForRunners(t *testing.T) {
	_, sub, _ := net.ParseCIDR("172.30.0.0/16")
	n := runtime.CacheNet{IP: "172.30.0.2", Subnet: sub, Gateway: net.ParseIP("172.30.0.1")}
	h := notFromRunners(n, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for c, want := range map[[2]string]int{
		{"172.30.0.2:8095", "172.30.0.5:40000"}:   403, // a runner
		{"172.30.0.2:8095", "172.30.0.1:40000"}:   200, // a published port, through the gateway
		{"172.30.0.2:8095", "192.168.1.20:40000"}: 200, // a published port, from the LAN
		{"127.0.0.1:8095", "127.0.0.1:40000"}:     200,
		{"172.18.0.5:8095", "172.18.0.1:40000"}:   200,
	} {
		local := c[0]
		addr, _ := net.ResolveTCPAddr("tcp", local)
		r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
		r.RemoteAddr = c[1]
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%v: %d, want %d", c, w.Code, want)
		}
	}
}
