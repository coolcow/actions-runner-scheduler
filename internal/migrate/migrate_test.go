package migrate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeGitHub serves a private repository example-org/app with two workflows, a public one
// example-org/open, and records what is written.
type fakeGitHub struct {
	mu     sync.Mutex
	writes map[string]map[string]any
	token  string
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.token = r.Header.Get("Authorization")
	file := func(s string) map[string]any {
		return map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(s))}
	}
	var out any
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v3/repos/example-org/app":
		out = map[string]any{"full_name": "example-org/app", "private": true, "default_branch": "main"}
	case "GET /api/v3/repos/example-org/open":
		out = map[string]any{"full_name": "example-org/open", "private": false, "default_branch": "main"}
	case "GET /api/v3/repos/example-org/app/contents/.github/workflows":
		out = []map[string]any{
			{"type": "file", "name": "ci.yml", "path": ".github/workflows/ci.yml"},
			{"type": "file", "name": "README.md", "path": ".github/workflows/README.md"},
			{"type": "file", "name": "nightly.yaml", "path": ".github/workflows/nightly.yaml"},
		}
	case "GET /api/v3/repos/example-org/app/contents/.github/workflows/ci.yml":
		out = file("jobs:\n  test:\n    runs-on: ubuntu-latest\n")
	case "GET /api/v3/repos/example-org/app/contents/.github/workflows/nightly.yaml":
		out = file("jobs:\n  mac:\n    runs-on: macos-latest\n")
	case "GET /api/v3/repos/example-org/app/git/ref/heads/main":
		out = map[string]any{"object": map[string]any{"sha": "c0"}}
	case "GET /api/v3/repos/example-org/app/git/commits/c0":
		out = map[string]any{"tree": map[string]any{"sha": "t0"}}
	case "POST /api/v3/repos/example-org/app/git/trees", "POST /api/v3/repos/example-org/app/git/commits",
		"POST /api/v3/repos/example-org/app/git/refs", "POST /api/v3/repos/example-org/app/pulls":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.writes[strings.TrimPrefix(r.URL.Path, "/api/v3/repos/example-org/app/")] = body
		out = map[string]any{"sha": "new", "html_url": "https://github.example/example-org/app/pull/1"}
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

func run(t *testing.T, o Options) (string, *fakeGitHub, error) {
	t.Helper()
	f := &fakeGitHub{writes: map[string]map[string]any{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	for i, r := range o.Repos {
		o.Repos[i] = srv.URL + "/" + r
	}
	o.HTTP = srv.Client()
	var out strings.Builder
	err := Run(context.Background(), o, &out)
	return out.String(), f, err
}

func TestRunListsWithoutRules(t *testing.T) {
	out, f, err := run(t, Options{Repos: []string{"example-org/app"}, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".github/workflows/ci.yml:3", "ubuntu-latest", ".github/workflows/nightly.yaml:3", "macos-latest"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "README") || len(f.writes) != 0 {
		t.Errorf("read a non-workflow or wrote:\n%s %v", out, f.writes)
	}
	if f.token != "Bearer tok" {
		t.Errorf("token %q", f.token)
	}
}

func TestRunShowsChangesWithoutWriting(t *testing.T) {
	out, f, err := run(t, Options{Repos: []string{"example-org/app"}, Rules: rules(t, "ubuntu-latest=self-hosted,linux,check")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ubuntu-latest -> [self-hosted, linux, check]") || !strings.Contains(out, "-open-pr") {
		t.Errorf("output:\n%s", out)
	}
	if len(f.writes) != 0 {
		t.Errorf("wrote without -open-pr: %v", f.writes)
	}
}

func TestRunOpensPullRequest(t *testing.T) {
	out, f, err := run(t, Options{Repos: []string{"example-org/app"}, Rules: rules(t, "ubuntu-latest=self-hosted,linux,check"), OpenPR: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pull request: https://github.example/example-org/app/pull/1") {
		t.Errorf("output:\n%s", out)
	}
	tree := f.writes["git/trees"]
	entries, _ := tree["tree"].([]any)
	if tree["base_tree"] != "t0" || len(entries) != 1 {
		t.Fatalf("tree %v", tree)
	}
	e := entries[0].(map[string]any)
	if e["path"] != ".github/workflows/ci.yml" || e["content"] != "jobs:\n  test:\n    runs-on: [self-hosted, linux, check]\n" {
		t.Errorf("entry %v", e)
	}
	if f.writes["git/refs"]["ref"] != "refs/heads/"+Branch {
		t.Errorf("ref %v", f.writes["git/refs"])
	}
	pr := f.writes["pulls"]
	if pr["head"] != Branch || pr["base"] != "main" || !strings.Contains(pr["body"].(string), "`ubuntu-latest` | `[self-hosted, linux, check]`") {
		t.Errorf("pull request %v", pr)
	}
}

func TestRunSkipsPublicRepository(t *testing.T) {
	out, f, err := run(t, Options{Repos: []string{"example-org/open"}, Rules: rules(t, "ubuntu-latest=check"), OpenPR: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "skipped, the repository is public") || len(f.writes) != 0 {
		t.Errorf("output:\n%s writes %v", out, f.writes)
	}
}

func TestRunReportsMissingRepository(t *testing.T) {
	out, _, err := run(t, Options{Repos: []string{"example-org/gone", "example-org/app"}})
	if err == nil || !strings.Contains(err.Error(), "example-org/gone") {
		t.Fatalf("err %v", err)
	}
	if !strings.Contains(out, "GITHUB_TOKEN") || !strings.Contains(out, "example-org/app (main)") {
		t.Errorf("output:\n%s", out)
	}
}

func TestPullRequestNeedsRule(t *testing.T) {
	if _, _, err := run(t, Options{Repos: []string{"example-org/app"}, OpenPR: true}); err == nil {
		t.Fatal("want an error")
	}
}
