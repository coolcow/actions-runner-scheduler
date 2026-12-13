package view

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/manager"
	"github.com/coolcow/actions-runner-scheduler/internal/update"
)

// order sends st and decodes the overview's answer.
func order(t *testing.T, r http.Handler, st manager.State) update.Order {
	t.Helper()
	b, _ := json.Marshal(st)
	req := httptest.NewRequest("POST", "/api/report", bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+HostToken("secret", st.Host))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var o update.Order
	if rec.Code != 200 || json.NewDecoder(rec.Body).Decode(&o) != nil {
		t.Fatalf("report answered %d %s", rec.Code, rec.Body)
	}
	return o
}

func TestTheUpdateButtonReachesTheHostWithItsNextReport(t *testing.T) {
	r, _ := newRegistry(t)
	r.Meta = Meta{Version: "abc1234", SchedulerVersion: "def5678"}
	h := Handler(r, r, r, r.Meta)
	press := func(host string, hdr map[string]string) int {
		req := httptest.NewRequest("POST", "/api/hosts/"+host+"/update", nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	page := map[string]string{"X-Requested-By": "overview", "Sec-Fetch-Site": "same-origin"}

	plain := state("plain", config.LifetimePermanent, 1)
	if o := order(t, h, plain); o.Version != "abc1234" || o.SchedulerVersion != "def5678" || o.Request != "" {
		t.Fatalf("answer %+v", o)
	}
	if code := press("plain", page); code != http.StatusConflict {
		t.Fatalf("host without update: %d", code)
	}
	if code := press("nobody", page); code != http.StatusNotFound {
		t.Fatalf("unknown host: %d", code)
	}

	dev := state("dev", config.LifetimePermanent, 1)
	dev.Update = &update.Status{}
	order(t, h, dev)
	if code := press("dev", nil); code != http.StatusForbidden {
		t.Fatalf("request without the page's header: %d", code)
	}
	if code := press("dev", map[string]string{"X-Requested-By": "overview", "Sec-Fetch-Site": "cross-site"}); code != http.StatusForbidden {
		t.Fatalf("cross-site request: %d", code)
	}
	if code := press("dev", page); code != http.StatusAccepted {
		t.Fatalf("press: %d", code)
	}
	if !requested(r, "dev") {
		t.Fatal("request not shown on the page")
	}
	o := order(t, h, dev)
	if o.Request == "" {
		t.Fatal("request not in the answer")
	}
	// Repeated until the host says it took it.
	if again := order(t, h, dev); again.Request != o.Request {
		t.Fatalf("request lost before the host took it: %+v", again)
	}
	dev.Update = &update.Status{State: update.Running, Request: o.Request}
	if o := order(t, h, dev); o.Request != "" || requested(r, "dev") {
		t.Fatalf("request still pending after the host took it: %+v", o)
	}
}

func requested(r *Registry, host string) bool {
	for _, h := range r.Overview().Hosts {
		if h.Name == host {
			return h.UpdateRequested
		}
	}
	return false
}

func TestNoUpdateButtonUnlessConfigured(t *testing.T) {
	r, _ := newRegistry(t)
	h := Handler(r, r, nil, Meta{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/hosts/dev/update", nil)
	req.Header.Set("X-Requested-By", "overview")
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusAccepted {
		t.Fatal("update accepted without updates in view.json")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/hosts", nil))
	var o Overview
	_ = json.NewDecoder(rec.Body).Decode(&o)
	if o.Updates {
		t.Fatal("page offers the button")
	}
}
