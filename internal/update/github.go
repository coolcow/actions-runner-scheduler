package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GitHub reads the scheduler's source repository with the host's token (Contents: read).
type GitHub struct {
	Repo  string // owner/repo
	Token string
	// TokenFunc, when set and Token is empty, gives the token for each request (a GitHub App's
	// installation token, which expires).
	TokenFunc func(context.Context) (string, error)
	// API is the GitHub API base URL (default https://api.github.com).
	API    string
	Client *http.Client
}

func (g *GitHub) api() string {
	if g.API != "" {
		return strings.TrimSuffix(g.API, "/")
	}
	return "https://api.github.com"
}

func (g *GitHub) get(ctx context.Context, path string, timeout time.Duration) (*http.Response, error) {
	return g.request(ctx, path, "application/vnd.github+json", timeout)
}

// request GETs path of the API with the given Accept header. A release asset with
// application/octet-stream redirects to its storage; the client does not take the token there.
func (g *GitHub) request(ctx context.Context, path, accept string, timeout time.Duration) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.api()+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	token := g.Token
	if token == "" && g.TokenFunc != nil {
		if token, err = g.TokenFunc(ctx); err != nil {
			return nil, err
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	c := g.Client
	if c == nil {
		c = &http.Client{Timeout: timeout}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		var e struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&e)
		return nil, fmt.Errorf("GET %s: HTTP %d %s", path, resp.StatusCode, e.Message)
	}
	return resp, nil
}

func (g *GitHub) getJSON(ctx context.Context, path string, out any) error {
	resp, err := g.get(ctx, path, 30*time.Second)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// Newer says whether target is ahead of from in the repository: false when it is the same,
// older or on another branch.
func (g *GitHub) Newer(ctx context.Context, from, target string) (bool, error) {
	var cmp struct {
		Status string `json:"status"`
	}
	if err := g.getJSON(ctx, "/repos/"+g.Repo+"/compare/"+url.PathEscape(from)+"..."+url.PathEscape(target), &cmp); err != nil {
		return false, fmt.Errorf("compare %s with %s: %w", from, target, err)
	}
	return cmp.Status == "ahead", nil
}

// Check resolves target to its full commit and makes sure it is ahead of from (the running
// build): an update never goes back or sideways. It returns "" when from is target. An empty
// from (a local build) is not compared.
func (g *GitHub) Check(ctx context.Context, from, target string) (string, error) {
	var c struct {
		SHA string `json:"sha"`
	}
	if err := g.getJSON(ctx, "/repos/"+g.Repo+"/commits/"+url.PathEscape(target), &c); err != nil {
		return "", fmt.Errorf("find %s in %s: %w", target, g.Repo, err)
	}
	if c.SHA == "" {
		return "", fmt.Errorf("find %s in %s: no commit", target, g.Repo)
	}
	if from == "" {
		return c.SHA, nil
	}
	var cmp struct {
		Status string `json:"status"`
	}
	if err := g.getJSON(ctx, "/repos/"+g.Repo+"/compare/"+url.PathEscape(from)+"..."+c.SHA, &cmp); err != nil {
		return "", fmt.Errorf("compare %s with %s: %w", from, target, err)
	}
	switch cmp.Status {
	case "identical":
		return "", nil
	case "ahead":
		return c.SHA, nil
	case "behind":
		return "", fmt.Errorf("%s is older than the running %s: not going back", target, from)
	default:
		return "", fmt.Errorf("%s is not ahead of the running %s (%s): not updating", target, from, cmp.Status)
	}
}
