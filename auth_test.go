package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/ghapp"
)

func writeKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "app.pem")
	b := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheGitHubAppSignsInWhereItIsSet(t *testing.T) {
	host := &config.Host{TokenEnv: "TEST_RUNNER_TOKEN", Classes: []config.Class{{Name: "web", Repo: "https://github.com/example-org/web"}}}
	t.Setenv("TEST_RUNNER_TOKEN", "")

	// Without an app the token is needed, and the error says both ways.
	if _, err := newSignIn(host, true); err == nil || !strings.Contains(err.Error(), "githubApp") {
		t.Fatalf("missing token: %v", err)
	}
	// -check without a catalog reads nothing at GitHub.
	if s, err := newSignIn(host, false); err != nil || s.app != nil || s.broker != nil {
		t.Fatalf("check: %+v, %v", s, err)
	}

	host.GitHubApp = &config.GitHubApp{ClientID: "Iv1.abc", PrivateKeyFile: writeKey(t)}
	s, err := newSignIn(host, true)
	if err != nil || s.app == nil || s.app.Repo != "https://github.com/example-org/web" || s.token != "" {
		t.Fatalf("app: %+v, %v", s, err)
	}
	// Reads at GitHub take a token of their own when one is set, else the app's.
	if tok, fn := s.reader("TEST_RUNNER_TOKEN", "example-org/prio"); tok != "" || fn == nil {
		t.Fatal("no app token for an empty variable")
	}
	t.Setenv("TEST_RUNNER_TOKEN", "pat")
	if tok, fn := s.reader("TEST_RUNNER_TOKEN", "example-org/prio"); tok != "pat" || fn != nil {
		t.Fatal("the variable's token does not win")
	}
	if tok, fn := (*signIn)(nil).reader("TEST_RUNNER_TOKEN", "example-org/prio"); tok != "pat" || fn != nil {
		t.Fatal("token without an app")
	}

	// The scale set client signs in as the app.
	s.app.InstallationID = 7
	if _, err := newGitHub(host, s).connect(host.Classes[0].Repo); err != nil {
		t.Fatalf("connect as the app: %v", err)
	}

	host.GitHubApp.PrivateKeyFile = filepath.Join(t.TempDir(), "missing.pem")
	if _, err := newSignIn(host, true); err == nil || !strings.Contains(err.Error(), "privateKeyFile") {
		t.Fatalf("missing key: %v", err)
	}
	if _, err := config.Parse([]byte(`{"name":"box","githubApp":{"clientId":""},"classes":[{"name":"c","repo":"https://github.com/o/r","labels":["x"],"weight":1,"memoryMB":512,"runner":{"image":"i"}}]}`)); err == nil ||
		!strings.Contains(err.Error(), "githubApp") {
		t.Fatalf("githubApp without clientId: %v", err)
	}
}

const oneClass = `"classes":[{"name":"c","repo":"https://github.com/example-org/web","labels":["x"],"weight":1,"memoryMB":512,"runner":{"image":"i","command":["run"]}}]`

func TestViaOverviewNeedsTheReportAndNoKey(t *testing.T) {
	for in, want := range map[string]string{
		`{"name":"box","githubApp":{"viaOverview":true},` + oneClass + `}`:                                                                "needs report",
		`{"name":"box","githubApp":{"viaOverview":true,"clientId":"x"},"report":{"url":"https://o.example/api/report"},` + oneClass + `}`: "takes no clientId",
		`{"name":"box","githubApp":{"viaOverview":true},"report":{"url":"https://o.example/api/report"},` + oneClass + `}`:                "",
	} {
		_, err := config.Parse([]byte(in))
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
}

// The machine signs in with the overview's tokens: it asks with its report token, and the
// scale set clients carry the token from the overview instead of the stand-in.
func TestViaOverviewPutsTheOverviewsTokenIntoGitHubRequests(t *testing.T) {
	var asked []ghapp.TokenRequest
	overview := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ghapp.TokenPath || r.Header.Get("Authorization") != "Bearer box.mac" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		var in ghapp.TokenRequest
		_ = json.NewDecoder(r.Body).Decode(&in)
		asked = append(asked, in)
		_ = json.NewEncoder(w).Encode(ghapp.TokenAnswer{Token: "ghs_" + in.Purpose, ExpiresAt: time.Now().Add(time.Hour)})
	}))
	defer overview.Close()
	host, err := config.Parse([]byte(`{"name":"box","githubApp":{"viaOverview":true},"report":{"url":"` + overview.URL + `/api/report"},` + oneClass + `}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(host.Report.TokenEnv, "box.mac")
	s, err := newSignIn(host, true)
	if err != nil || s.broker == nil {
		t.Fatalf("%+v, %v", s, err)
	}
	var seen []string
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = append(seen, r.Header.Get("Authorization")) }))
	defer github.Close()
	g := newGitHub(host, s)
	if g.token != brokered {
		t.Fatalf("token %q", g.token)
	}
	for _, auth := range []string{"Bearer " + brokered, "Bearer other"} {
		req, _ := http.NewRequest(http.MethodGet, github.URL, nil)
		req.Header.Set("Authorization", auth)
		resp, err := g.http.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if len(seen) != 2 || seen[0] != "Bearer ghs_runners" || seen[1] != "Bearer other" {
		t.Fatalf("GitHub saw %v", seen)
	}
	if len(asked) != 1 || asked[0].Purpose != ghapp.PurposeRunners || !slices.Equal(asked[0].Repositories, []string{"example-org/web"}) {
		t.Fatalf("asked %+v", asked)
	}
	// Reads ask for a read token of their own repository.
	_, fn := s.reader("UNSET_VARIABLE", "example-org/prio")
	if tok, err := fn(context.Background()); tok != "ghs_read" || err != nil {
		t.Fatalf("read token %q, %v", tok, err)
	}
	if !strings.Contains(s.describe(), overview.URL) {
		t.Errorf("describe: %s", s.describe())
	}
}
