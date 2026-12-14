package migrate

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// errNotFound is GitHub's 404.
var errNotFound = errors.New("not found")

// github is the little of GitHub's REST API the migration needs.
type github struct {
	http  *http.Client
	api   string // https://api.github.com/repos/<owner>/<repo>
	token string
}

// RepoAPI turns "owner/repo" or a repository's address into its REST address: api.github.com for
// github.com, /api/v3 on GitHub Enterprise Server.
func RepoAPI(repo string) (string, error) {
	if !strings.Contains(repo, "://") {
		repo = "https://github.com/" + repo
	}
	u, err := url.Parse(repo)
	if err != nil {
		return "", err
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), "/")
	if u.Host == "" || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("not a repository: %q (want owner/repo or its address)", repo)
	}
	path := "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
	if strings.EqualFold(u.Host, "github.com") || strings.EqualFold(u.Host, "www.github.com") {
		return "https://api.github.com" + path, nil
	}
	return u.Scheme + "://" + u.Host + "/api/v3" + path, nil
}

func (g *github) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.api+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		return fmt.Errorf("%s %s: %s %s", method, g.api+path, resp.Status, e.Message)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

type repoInfo struct {
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	Visibility    string `json:"visibility"`
	DefaultBranch string `json:"default_branch"`
	HTMLURL       string `json:"html_url"`
}

func (g *github) repo(ctx context.Context) (repoInfo, error) {
	var r repoInfo
	err := g.do(ctx, http.MethodGet, "", nil, &r)
	return r, err
}

type workflow struct {
	Path    string
	Content string
}

// workflows reads the workflow files of ref; a repository without any has none.
func (g *github) workflows(ctx context.Context, ref string) ([]workflow, error) {
	var entries []struct {
		Type string `json:"type"`
		Name string `json:"name"`
		Path string `json:"path"`
	}
	err := g.do(ctx, http.MethodGet, "/contents/.github/workflows?ref="+url.QueryEscape(ref), nil, &entries)
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []workflow
	for _, e := range entries {
		if e.Type != "file" || !(strings.HasSuffix(e.Name, ".yml") || strings.HasSuffix(e.Name, ".yaml")) {
			continue
		}
		var f struct {
			Content  string `json:"content"`
			Encoding string `json:"encoding"`
		}
		if err := g.do(ctx, http.MethodGet, "/contents/"+escapePath(e.Path)+"?ref="+url.QueryEscape(ref), nil, &f); err != nil {
			return nil, err
		}
		if f.Encoding != "base64" {
			return nil, fmt.Errorf("%s: unexpected encoding %q", e.Path, f.Encoding)
		}
		b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Path, err)
		}
		out = append(out, workflow{Path: e.Path, Content: string(b)})
	}
	return out, nil
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// pullRequest commits files on a new branch from base in one commit and opens a pull request.
func (g *github) pullRequest(ctx context.Context, base, branch, title, body string, files []workflow) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := g.do(ctx, http.MethodGet, "/git/ref/heads/"+escapePath(base), nil, &ref); err != nil {
		return "", fmt.Errorf("branch %s: %w", base, err)
	}
	var parent struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
	}
	if err := g.do(ctx, http.MethodGet, "/git/commits/"+ref.Object.SHA, nil, &parent); err != nil {
		return "", err
	}
	type entry struct {
		Path    string `json:"path"`
		Mode    string `json:"mode"`
		Type    string `json:"type"`
		Content string `json:"content"`
	}
	entries := make([]entry, len(files))
	for i, f := range files {
		entries[i] = entry{Path: f.Path, Mode: "100644", Type: "blob", Content: f.Content}
	}
	var tree, commit struct {
		SHA string `json:"sha"`
	}
	if err := g.do(ctx, http.MethodPost, "/git/trees", map[string]any{"base_tree": parent.Tree.SHA, "tree": entries}, &tree); err != nil {
		return "", err
	}
	if err := g.do(ctx, http.MethodPost, "/git/commits", map[string]any{"message": title, "tree": tree.SHA, "parents": []string{ref.Object.SHA}}, &commit); err != nil {
		return "", err
	}
	if err := g.do(ctx, http.MethodPost, "/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit.SHA}, nil); err != nil {
		return "", fmt.Errorf("create branch %s (does it exist already?): %w", branch, err)
	}
	var pr struct {
		HTMLURL string `json:"html_url"`
	}
	if err := g.do(ctx, http.MethodPost, "/pulls", map[string]any{"title": title, "head": branch, "base": base, "body": body}, &pr); err != nil {
		return "", err
	}
	return pr.HTMLURL, nil
}
