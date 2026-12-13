package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/ghapp"
)

// The updater asks the overview's token endpoint, not its page.
func TestTheUpdaterAsksTheTokenEndpoint(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		_ = json.NewEncoder(w).Encode(ghapp.TokenAnswer{Token: "ghs_x", ExpiresAt: time.Now().Add(time.Hour)})
	}))
	defer srv.Close()
	tok, err := updaterBroker(srv.URL+"/", "updater.abc").For(ghapp.PurposeRead, "example-org/scheduler")(context.Background())
	if err != nil || tok != "ghs_x" || path != "POST "+ghapp.TokenPath {
		t.Fatalf("token %q, err %v, asked %s", tok, err, path)
	}
}

func TestTheUpdaterLooksAgainSoonAfterAFailedLook(t *testing.T) {
	for _, c := range []struct {
		since  time.Duration
		failed bool
		want   bool
	}{
		{30 * time.Second, true, false},
		{time.Minute, true, true},
		{time.Minute, false, false},
		{15 * time.Minute, false, true},
	} {
		if got := lookAgain(c.since, 15*time.Minute, c.failed); got != c.want {
			t.Errorf("lookAgain(%v, 15m, %v) = %v", c.since, c.failed, got)
		}
	}
}
