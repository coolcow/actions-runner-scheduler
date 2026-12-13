package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// roundTrip answers every request with fn.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

// TestMain keeps the tests off GitHub: every repository looks private unless a test says
// otherwise.
func TestMain(m *testing.M) {
	visibilityClient = func() *http.Client {
		return &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
			return answer(http.StatusNotFound, `{"message":"Not Found"}`), nil
		})}
	}
	os.Exit(m.Run())
}

func TestAPIURL(t *testing.T) {
	for repo, want := range map[string]string{
		"https://github.com/example-org/app":      "https://api.github.com/repos/example-org/app",
		"https://github.com/example-org/app/":     "https://api.github.com/repos/example-org/app",
		"https://git.example.org/example-org/app": "https://git.example.org/api/v3/repos/example-org/app",
	} {
		if got, err := apiURL(repo); err != nil || got != want {
			t.Errorf("apiURL(%q) = %q, %v; want %q", repo, got, err, want)
		}
	}
	for _, bad := range []string{"https://github.com/example-org", "example-org/app", "https://github.com/a/b/c"} {
		if _, err := apiURL(bad); err == nil {
			t.Errorf("apiURL(%q) accepted", bad)
		}
	}
}

func TestPublicRepositoryIsRefusedUnlessTheClassAllowsIt(t *testing.T) {
	var calls atomic.Int32
	answers := map[string]*http.Response{}
	v := newVisibility(&http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("the question must go without a token")
		}
		if a, ok := answers[r.URL.Path]; ok {
			return a, nil
		}
		return answer(http.StatusNotFound, `{}`), nil
	})})
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	v.now = func() time.Time { return now }
	answers["/repos/example-org/open"] = answer(http.StatusOK, `{"private":false,"visibility":"public"}`)
	answers["/repos/example-org/closed"] = answer(http.StatusOK, `{"private":true,"visibility":"private"}`)
	ctx := context.Background()

	if err := v.allowed(ctx, "web", "https://github.com/example-org/open", false); err == nil || !strings.Contains(err.Error(), "allowPublicRepository") {
		t.Fatalf("public repository: %v", err)
	}
	if err := v.allowed(ctx, "web", "https://github.com/example-org/open", true); err != nil {
		t.Fatalf("public repository, allowed: %v", err)
	}
	if err := v.allowed(ctx, "web", "https://github.com/example-org/closed", false); err != nil {
		t.Fatalf("private repository: %v", err)
	}
	if err := v.allowed(ctx, "web", "https://github.com/example-org/unseen", false); err != nil {
		t.Fatalf("not found counts as private: %v", err)
	}

	// The answer is kept for an hour, then asked again.
	before := calls.Load()
	_ = v.allowed(ctx, "web", "https://github.com/example-org/open", false)
	if calls.Load() != before {
		t.Fatal("asked again within the hour")
	}
	now = now.Add(visibilityTTL)
	answers["/repos/example-org/open"] = answer(http.StatusOK, `{"private":false,"visibility":"public"}`)
	_ = v.allowed(ctx, "web", "https://github.com/example-org/open", false)
	if calls.Load() != before+1 {
		t.Fatal("not asked again after an hour")
	}

	// No clear answer refuses too, and is not kept.
	answers["/repos/example-org/limited"] = answer(http.StatusForbidden, `{"message":"rate limit"}`)
	if err := v.allowed(ctx, "web", "https://github.com/example-org/limited", false); err == nil {
		t.Fatal("a refused question let the class run")
	}
	answers["/repos/example-org/limited"] = answer(http.StatusNotFound, `{}`)
	if err := v.allowed(ctx, "web", "https://github.com/example-org/limited", false); err != nil {
		t.Fatalf("not asked again after an unclear answer: %v", err)
	}
}
