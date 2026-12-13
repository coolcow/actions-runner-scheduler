package ghapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestScopedAsksForTheRepositoriesAndPermissionsOnly(t *testing.T) {
	key, p := testKey(t, false)
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	var lookups int
	var body map[string]any
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verify(t, key, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), now)
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/example-org/web/installation":
			lookups++
			_, _ = w.Write([]byte(`{"id": 42}`))
		case r.Method == "POST" && r.URL.Path == "/app/installations/42/access_tokens":
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_x", "expires_at": now.Add(time.Hour)})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	defer gh.Close()
	a, _ := New("Iv1.abc", 0, p)
	a.API, a.Now = gh.URL, func() time.Time { return now }
	ctx := context.Background()
	for range 2 {
		tok, exp, err := a.Scoped(ctx, []string{"example-org/web", "example-org/api"}, Permissions[PurposeRunners])
		if err != nil || tok != "ghs_x" || !exp.Equal(now.Add(time.Hour)) {
			t.Fatalf("%q %v %v", tok, exp, err)
		}
	}
	if lookups != 1 {
		t.Errorf("installation looked up %d times, want once per owner", lookups)
	}
	if repos, _ := body["repositories"].([]any); len(repos) != 2 || repos[0] != "web" || repos[1] != "api" {
		t.Errorf("repositories %v", body["repositories"])
	}
	if perms, _ := body["permissions"].(map[string]any); perms["administration"] != "write" || len(perms) != 2 {
		t.Errorf("permissions %v", body["permissions"])
	}
	if _, _, err := a.Scoped(ctx, []string{"example-org/web", "other/x"}, Permissions[PurposeRead]); err == nil {
		t.Error("two owners in one token")
	}
	if _, _, err := a.Scoped(ctx, []string{"someone/else"}, Permissions[PurposeRead]); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("not installed: %v", err)
	}
}

func TestTokenURLSitsNextToTheReportEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"https://overview.example/api/report":        "https://overview.example/api/host/token",
		"https://example.org/runners/api/report?x=1": "https://example.org/runners/api/host/token",
		"http://overview:8080/somewhere/else":        "http://overview:8080/api/host/token",
	} {
		if got, err := TokenURL(in); err != nil || got != want {
			t.Errorf("%s: %s, %v", in, got, err)
		}
	}
	if _, err := TokenURL("not a url"); err == nil {
		t.Error("no URL accepted")
	}
}

func TestTheBrokerKeepsTokensAndReadsPublicReposWithout(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	var asked []TokenRequest
	overview := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer box.mac" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var in TokenRequest
		_ = json.NewDecoder(r.Body).Decode(&in)
		asked = append(asked, in)
		if in.Repositories[0] == "other/public" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not_installed","message":"not installed"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(TokenAnswer{Token: "ghs_" + in.Purpose, ExpiresAt: now.Add(time.Hour)})
	}))
	defer overview.Close()
	b := &Broker{URL: overview.URL + TokenPath, HostToken: "box.mac", Now: func() time.Time { return now }}
	ctx := context.Background()
	runners := b.For(PurposeRunners, "Example-Org/web", "example-org/api")
	for range 2 {
		if tok, err := runners(ctx); tok != "ghs_runners" || err != nil {
			t.Fatalf("%q %v", tok, err)
		}
	}
	if len(asked) != 1 || !slices.Equal(asked[0].Repositories, []string{"example-org/api", "example-org/web"}) {
		t.Fatalf("asked %+v", asked)
	}
	now = now.Add(51 * time.Minute)
	if _, err := runners(ctx); err != nil || len(asked) != 2 {
		t.Fatalf("not renewed: %v, %d", err, len(asked))
	}
	if tok, err := b.Token(ctx, PurposeRead, []string{"other/public"}); tok != "" || err != nil {
		t.Fatalf("public read: %q %v", tok, err)
	}
	if _, err := b.Token(ctx, PurposeRunners, []string{"other/public"}); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("runners where not installed: %v", err)
	}
	b.HostToken = "wrong"
	b.cache = nil
	if _, err := runners(ctx); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("refused: %v", err)
	}
}

func TestScopedTreatsARepositoryOutsideTheInstallationAsNotInstalled(t *testing.T) {
	key, p := testKey(t, false)
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verify(t, key, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), now)
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/example-org/tool/installation":
			_, _ = w.Write([]byte(`{"id": 42}`))
		case r.Method == "POST" && r.URL.Path == "/app/installations/42/access_tokens":
			// What GitHub answers when the installation is on selected repositories only.
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"There is at least one repository that does not exist or is not accessible to the parent installation."}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer gh.Close()
	a, _ := New("Iv1.abc", 0, p)
	a.API, a.Now = gh.URL, func() time.Time { return now }
	if _, _, err := a.Scoped(context.Background(), []string{"example-org/tool"}, Permissions[PurposeRead]); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("err = %v, want ErrNotInstalled so a public repository is read without a token", err)
	}
}
