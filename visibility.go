package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// A runner runs the code of its repository on the node, and on a public repository anyone can
// open a pull request whose code then runs there (SECURITY.md, "Self-hosted runners and public
// repositories"). So the scheduler offers a class of a public repository only if the class says
// "allowPublicRepository": true.

// visibilityTTL is how long the answer about a repository counts; a repository made public
// while a class runs is refused within this time.
const visibilityTTL = time.Hour

// visibility tells whether repositories are public. It asks GitHub without a token: a public
// repository answers, a private one (or one that does not exist) is "not found", so no token
// can make a public repository look private.
type visibility struct {
	http *http.Client
	now  func() time.Time
	mu   sync.Mutex
	seen map[string]seenRepo
}

type seenRepo struct {
	public bool
	at     time.Time
}

// visibilityClient carries the questions to GitHub (a fake in the tests).
var visibilityClient = func() *http.Client { return &http.Client{Timeout: 30 * time.Second} }

func newVisibility(c *http.Client) *visibility {
	return &visibility{http: c, now: time.Now, seen: map[string]seenRepo{}}
}

// apiURL is GitHub's REST address of repo (https://<host>/<owner>/<repo>): api.github.com for
// github.com, /api/v3 on GitHub Enterprise Server.
func apiURL(repo string) (string, error) {
	u, err := url.Parse(repo)
	if err != nil {
		return "", err
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if u.Host == "" || len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("not a repository address: %q", repo)
	}
	path := "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1])
	if strings.EqualFold(u.Host, "github.com") || strings.EqualFold(u.Host, "www.github.com") {
		return "https://api.github.com" + path, nil
	}
	return u.Scheme + "://" + u.Host + "/api/v3" + path, nil
}

// public reports whether repo is public. An error means GitHub gave no clear answer.
func (v *visibility) public(ctx context.Context, repo string) (bool, error) {
	v.mu.Lock()
	s, ok := v.seen[repo]
	v.mu.Unlock()
	if ok && v.now().Sub(s.at) < visibilityTTL {
		return s.public, nil
	}
	api, err := apiURL(repo)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	// No Authorization header: the answer must not depend on what a token may read.
	resp, err := v.http.Do(req)
	if err != nil {
		return false, fmt.Errorf("is %s public: %w", repo, err)
	}
	defer resp.Body.Close()
	var public bool
	switch resp.StatusCode {
	case http.StatusOK:
		var r struct {
			Private    *bool  `json:"private"`
			Visibility string `json:"visibility"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || r.Private == nil {
			return false, fmt.Errorf("is %s public: unreadable answer from GitHub", repo)
		}
		public = !*r.Private || r.Visibility == "public"
	case http.StatusNotFound:
		public = false
	default:
		return false, fmt.Errorf("is %s public: GitHub answered %s", repo, resp.Status)
	}
	v.mu.Lock()
	v.seen[repo] = seenRepo{public: public, at: v.now()}
	v.mu.Unlock()
	return public, nil
}

// errPublic marks the refusal of a class of a public repository.
var errPublic = errors.New("public repository")

// errPublicRepository is the reason a class of a public repository is not offered.
func errPublicRepository(class, repo string) error {
	return fmt.Errorf("class %s: %s is a %w, and anyone could run code on this node "+
		"through a pull request; set \"allowPublicRepository\": true on the class only if you have "+
		"read SECURITY.md and accept that risk", class, repo, errPublic)
}

// allowed returns an error unless the class may run: its repository is private, or the class
// allows a public one. Without a clear answer from GitHub it refuses too.
func (v *visibility) allowed(ctx context.Context, class, repo string, allowPublic bool) error {
	if allowPublic {
		return nil
	}
	public, err := v.public(ctx, repo)
	if err != nil {
		return err
	}
	if public {
		return errPublicRepository(class, repo)
	}
	return nil
}
