package view

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/ghapp"
)

type fakeIssuer struct {
	calls []string
	err   error
}

func (f *fakeIssuer) Scoped(_ context.Context, repos []string, perms map[string]string) (string, time.Time, error) {
	if f.err != nil {
		return "", time.Time{}, f.err
	}
	f.calls = append(f.calls, strings.Join(repos, ",")+" "+perms["administration"]+perms["contents"])
	return "ghs_" + string(rune('a'+len(f.calls)-1)), time.Date(2026, 1, 1, 13, 0, 0, 0, time.UTC), nil
}

func TestTheBrokerHandsMachinesScopedTokens(t *testing.T) {
	cfg, err := Parse([]byte(`{"revoked":["old"]}`))
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry(cfg, "secret")
	app := &fakeIssuer{}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	b := &Broker{Hosts: reg, App: app, Now: func() time.Time { return now }}
	ask := func(token, body string) (int, map[string]string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, ghapp.TokenPath, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		b.ServeHTTP(w, req)
		var out map[string]string
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	box := HostToken("secret", "box")
	runners := `{"purpose":"runners","repositories":["Example-Org/web","example-org/api"]}`

	for name, c := range map[string]struct {
		token, body string
		status      int
		code        string
	}{
		"no token":       {"", runners, 401, "unauthorized"},
		"forged":         {"box.00", runners, 401, "unauthorized"},
		"revoked":        {HostToken("secret", "old"), runners, 403, "revoked"},
		"purpose":        {box, `{"purpose":"admin","repositories":["a/b"]}`, 400, "bad_request"},
		"no repos":       {box, `{"purpose":"read","repositories":[]}`, 400, "bad_request"},
		"two owners":     {box, `{"purpose":"read","repositories":["a/b","c/d"]}`, 400, "bad_request"},
		"not owner/repo": {box, `{"purpose":"read","repositories":["a"]}`, 400, "bad_request"},
		"unknown field":  {box, `{"purpose":"read","repositories":["a/b"],"permissions":{"x":"write"}}`, 400, "bad_request"},
	} {
		if status, out := ask(c.token, c.body); status != c.status || out["error"] != c.code {
			t.Errorf("%s: %d %v, want %d %s", name, status, out, c.status, c.code)
		}
	}
	if len(app.calls) != 0 {
		t.Fatalf("GitHub asked for refused requests: %v", app.calls)
	}

	status, out := ask(box, runners)
	if status != 200 || out["token"] != "ghs_a" {
		t.Fatalf("%d %v", status, out)
	}
	// The same request again comes from the cache; the order of the repositories does not matter.
	if _, out := ask(box, `{"purpose":"runners","repositories":["example-org/api","example-org/web"]}`); out["token"] != "ghs_a" {
		t.Fatalf("not cached: %v", out)
	}
	if !slices.Equal(app.calls, []string{"example-org/api,example-org/web write"}) {
		t.Fatalf("calls %v", app.calls)
	}
	// Reading gets a token of its own, with read permissions only.
	if _, out := ask(box, `{"purpose":"read","repositories":["example-org/prio"]}`); out["token"] != "ghs_b" || app.calls[1] != "example-org/prio read" {
		t.Fatalf("read: %v %v", out, app.calls)
	}
	// Close to its end a token is renewed.
	now = now.Add(50 * time.Minute)
	if _, out := ask(box, runners); out["token"] != "ghs_c" {
		t.Fatalf("not renewed: %v", out)
	}
	// Not installed is said as such, so that a machine can read a public repository without.
	app.err = ghapp.ErrNotInstalled
	if status, out := ask(box, `{"purpose":"read","repositories":["other/public"]}`); status != 404 || out["error"] != "not_installed" {
		t.Fatalf("%d %v", status, out)
	}
}

func TestTheBrokerBoundsTheTokensOfAMachine(t *testing.T) {
	cfg, _ := Parse([]byte(`{}`))
	app := &fakeIssuer{}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	b := &Broker{Hosts: NewRegistry(cfg, "secret"), App: app, Now: func() time.Time { return now }}
	last := 0
	for i := range maxTokensPerHour + 1 {
		req := httptest.NewRequest(http.MethodPost, ghapp.TokenPath, strings.NewReader(`{"purpose":"read","repositories":["o/r`+string(rune('a'+i%26))+string(rune('a'+i/26))+`"]}`))
		req.Header.Set("Authorization", "Bearer "+HostToken("secret", "box"))
		w := httptest.NewRecorder()
		b.ServeHTTP(w, req)
		last = w.Code
	}
	if last != http.StatusTooManyRequests || len(app.calls) != maxTokensPerHour {
		t.Fatalf("last %d after %d calls", last, len(app.calls))
	}
}
