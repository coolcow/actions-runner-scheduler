// Package ghapp signs in to GitHub as a GitHub App (docs/configuration.md "GitHub App"): it signs the app's
// JWT with its private key, finds the installation of a repository, and keeps an installation
// access token, which GitHub issues for an hour, fresh for the calls that need a plain token.
package ghapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// App is one GitHub App with its private key. Use it through a pointer.
type App struct {
	// ClientID identifies the app (its client ID, or its numeric app ID).
	ClientID string
	// InstallationID is the app's installation that the tokens are for; Resolve finds it, and
	// Token finds it through Repo when it is not known yet.
	InstallationID int64
	// Repo is a repository (owner/repo or its URL) or an organization the app is installed on.
	Repo string
	// PEM is the private key as GitHub hands it out.
	PEM string
	// API is the GitHub API base URL (default https://api.github.com).
	API    string
	Client *http.Client
	// Now is the clock; tests replace it.
	Now func() time.Time

	key     *rsa.PrivateKey
	mu      sync.Mutex
	owners  map[string]int64 // installation per owner (Scoped)
	token   string
	expires time.Time
}

// New reads the private key. It accepts the PKCS #1 key GitHub creates and PKCS #8.
func New(clientID string, installationID int64, pemKey []byte) (*App, error) {
	if strings.TrimSpace(clientID) == "" {
		return nil, errors.New("github app: clientId is empty")
	}
	block, _ := pem.Decode(pemKey)
	if block == nil {
		return nil, errors.New("github app: the private key is not PEM")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = k
	} else if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("github app: the private key is no RSA key")
		}
		key = rk
	} else {
		return nil, errors.New("github app: the private key cannot be read (PKCS #1 or #8 RSA expected)")
	}
	return &App{ClientID: clientID, InstallationID: installationID, PEM: string(pemKey), key: key}, nil
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *App) api() string {
	if a.API != "" {
		return strings.TrimSuffix(a.API, "/")
	}
	return "https://api.github.com"
}

// JWT is the app's own token, signed with its key and valid for nine minutes (GitHub allows ten;
// the start lies a minute back against clock skew).
func (a *App) JWT() (string, error) {
	now := a.now()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": a.ClientID})
	if err != nil {
		return "", err
	}
	unsigned := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + enc.EncodeToString(sig), nil
}

// ErrNotInstalled says that the app is not installed where a token was asked for.
var ErrNotInstalled = errors.New("github app: not installed there")

// call sends one request as the app (its JWT), with in as its JSON body unless nil, and decodes
// a 2xx answer into out.
func (a *App) call(ctx context.Context, method, path string, in, out any) error {
	jwt, err := a.JWT()
	if err != nil {
		return err
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.api()+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", "Bearer "+jwt)
	c := a.Client
	if c == nil {
		c = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %s %s: HTTP 404 %s", ErrNotInstalled, method, path, e.Message)
		}
		// An installation on selected repositories answers 422 for a token of a repository it
		// does not include: for the caller the same as an app that is not installed there.
		if resp.StatusCode == http.StatusUnprocessableEntity && strings.HasSuffix(path, "/access_tokens") {
			return fmt.Errorf("%w: %s %s: HTTP 422 %s", ErrNotInstalled, method, path, e.Message)
		}
		return fmt.Errorf("github app: %s %s: HTTP %d %s", method, path, resp.StatusCode, e.Message)
	}
	return json.NewDecoder(bytes.NewReader(raw)).Decode(out)
}

// Resolve finds the installation of the app that covers repo (https://github.com/<owner>/<repo>,
// or an organization's https://github.com/<org>) when InstallationID is not set.
func (a *App) Resolve(ctx context.Context, repo string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.resolve(ctx, repo)
}

// Installation is the installation ID, found through Repo when it is not known yet.
func (a *App) Installation(ctx context.Context) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.resolve(ctx, a.Repo); err != nil {
		return 0, err
	}
	return a.InstallationID, nil
}

func (a *App) resolve(ctx context.Context, repo string) error {
	if a.InstallationID != 0 {
		return nil
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(strings.TrimPrefix(repo, "https://"), "github.com"), "/"), "/")
	var path string
	switch {
	case len(parts) == 2 && parts[0] != "" && parts[1] != "":
		path = "/repos/" + parts[0] + "/" + parts[1] + "/installation"
	case len(parts) == 1 && parts[0] != "":
		path = "/orgs/" + parts[0] + "/installation"
	default:
		return fmt.Errorf("github app: cannot find the installation for %q", repo)
	}
	var in struct {
		ID int64 `json:"id"`
	}
	if err := a.call(ctx, http.MethodGet, path, nil, &in); err != nil {
		return fmt.Errorf("%w (is the app installed there?)", err)
	}
	if in.ID == 0 {
		return fmt.Errorf("github app: no installation for %q", repo)
	}
	a.InstallationID = in.ID
	return nil
}

// Token returns an installation access token, a new one when the last expires within five
// minutes. It can read and change what the installation's permissions allow.
func (a *App) Token(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != "" && a.now().Add(5*time.Minute).Before(a.expires) {
		return a.token, nil
	}
	if err := a.resolve(ctx, a.Repo); err != nil {
		return "", err
	}
	var t struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := a.call(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", a.InstallationID), nil, &t); err != nil {
		return "", err
	}
	if t.Token == "" {
		return "", errors.New("github app: GitHub issued no token")
	}
	a.token, a.expires = t.Token, t.ExpiresAt
	return a.token, nil
}

// Scoped issues a token for some repositories of one owner (owner/repo each) with only the
// permissions perms ("administration": "write", "contents": "read"), for an hour. The overview
// hands such tokens to its machines, which never see the key (docs/configuration.md "Sign in through the overview").
// The installation is found per owner, unless InstallationID names one for all.
func (a *App) Scoped(ctx context.Context, repos []string, perms map[string]string) (string, time.Time, error) {
	if len(repos) == 0 {
		return "", time.Time{}, errors.New("github app: no repository")
	}
	owner, _, _ := strings.Cut(repos[0], "/")
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		o, name, ok := strings.Cut(r, "/")
		if !ok || !strings.EqualFold(o, owner) || name == "" {
			return "", time.Time{}, fmt.Errorf("github app: %q: all repositories of one token must be owner/repo of one owner", r)
		}
		names = append(names, name)
	}
	id, err := a.installationOf(ctx, repos[0])
	if err != nil {
		return "", time.Time{}, err
	}
	var t struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	in := map[string]any{"repositories": names, "permissions": perms}
	if err := a.call(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", id), in, &t); err != nil {
		return "", time.Time{}, err
	}
	if t.Token == "" {
		return "", time.Time{}, errors.New("github app: GitHub issued no token")
	}
	return t.Token, t.ExpiresAt, nil
}

// InstallationFor is the installation that covers repo (https://github.com/<owner>/<repo>,
// owner/repo, or an organization's https://github.com/<org>), remembered per owner. Unlike
// Installation it does not use Repo, so one App serves the repositories of every owner it is
// installed on (the coordinator holds one App for the classes of all machines).
func (a *App) InstallationFor(ctx context.Context, repo string) (int64, error) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(strings.TrimPrefix(repo, "https://"), "github.com"), "/"), "/")
	switch {
	case len(parts) == 2 && parts[0] != "" && parts[1] != "":
		return a.installationOf(ctx, parts[0]+"/"+parts[1])
	case len(parts) == 1 && parts[0] != "":
		return a.installation(ctx, parts[0], "/orgs/"+parts[0]+"/installation")
	}
	return 0, fmt.Errorf("github app: cannot find the installation for %q", repo)
}

// installationOf is the installation that covers repo (owner/repo), remembered per owner.
func (a *App) installationOf(ctx context.Context, repo string) (int64, error) {
	owner, _, _ := strings.Cut(repo, "/")
	return a.installation(ctx, owner, "/repos/"+repo+"/installation")
}

// installation asks GitHub at path for the installation of owner, unless it is known.
func (a *App) installation(ctx context.Context, owner, path string) (int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.InstallationID != 0 {
		return a.InstallationID, nil
	}
	owner = strings.ToLower(owner)
	if id, ok := a.owners[owner]; ok {
		return id, nil
	}
	var in struct {
		ID int64 `json:"id"`
	}
	if err := a.call(ctx, http.MethodGet, path, nil, &in); err != nil {
		return 0, err
	}
	if in.ID == 0 {
		return 0, fmt.Errorf("%w: %s", ErrNotInstalled, owner)
	}
	if a.owners == nil {
		a.owners = map[string]int64{}
	}
	a.owners[owner] = in.ID
	return in.ID, nil
}
