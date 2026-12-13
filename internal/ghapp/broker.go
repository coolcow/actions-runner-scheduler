package ghapp

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// What a token from the overview is for. The overview grants each only the permissions it needs.
const (
	// PurposeRunners registers runners in the scale sets of the repositories (Administration: write).
	PurposeRunners = "runners"
	// PurposeRead reads files of the repositories: overrides, class catalog, update source
	// (Contents: read).
	PurposeRead = "read"
)

// Permissions is what a token of each purpose may do at GitHub.
var Permissions = map[string]map[string]string{
	PurposeRunners: {"administration": "write", "metadata": "read"},
	PurposeRead:    {"contents": "read", "metadata": "read"},
}

// TokenPath is where the overview hands out tokens, next to its report endpoint.
const TokenPath = "/api/host/token"

// TokenRequest is what a machine asks the overview for.
type TokenRequest struct {
	Purpose      string   `json:"purpose"`
	Repositories []string `json:"repositories"` // owner/repo, all of one owner
}

// TokenAnswer is a token from the overview.
type TokenAnswer struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// Broker gets installation tokens from the overview, which holds the GitHub App's key: the
// machine signs in to the overview with its report token and never sees the key (README.md
// "Sign in through the overview"). Use it through a pointer.
type Broker struct {
	// URL is the overview's token endpoint (TokenURL).
	URL string
	// HostToken is this machine's report token.
	HostToken string
	Client    *http.Client
	// Now is the clock; tests replace it.
	Now func() time.Time

	mu    sync.Mutex
	cache map[string]TokenAnswer
}

// TokenURL is the token endpoint of the overview that takes reports at reportURL.
func TokenURL(reportURL string) (string, error) {
	u, err := url.Parse(reportURL)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("report url %q is no URL", reportURL)
	}
	if base, ok := strings.CutSuffix(u.Path, "/api/report"); ok {
		u.Path = base + TokenPath
	} else {
		u.Path = TokenPath
	}
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

func (b *Broker) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// For returns what gives the token of one purpose for repos (owner/repo), for the parts that
// take a token function.
func (b *Broker) For(purpose string, repos ...string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) { return b.Token(ctx, purpose, repos) }
}

// Token returns a token of purpose for repos, a new one when the last expires within ten minutes.
// For PurposeRead it returns an empty token, and no error, when the app is not installed on the
// repositories: a public repository can then still be read without one.
func (b *Broker) Token(ctx context.Context, purpose string, repos []string) (string, error) {
	repos = slices.Clone(repos)
	for i, r := range repos {
		repos[i] = strings.ToLower(r)
	}
	slices.Sort(repos)
	repos = slices.Compact(repos)
	key := purpose + " " + strings.Join(repos, " ")
	b.mu.Lock()
	defer b.mu.Unlock()
	if t, ok := b.cache[key]; ok && b.now().Add(10*time.Minute).Before(t.ExpiresAt) {
		return t.Token, nil
	}
	t, err := b.ask(ctx, TokenRequest{Purpose: purpose, Repositories: repos})
	if errors.Is(err, ErrNotInstalled) && purpose == PurposeRead {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if b.cache == nil {
		b.cache = map[string]TokenAnswer{}
	}
	b.cache[key] = t
	return t.Token, nil
}

func (b *Broker) ask(ctx context.Context, in TokenRequest) (TokenAnswer, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return TokenAnswer{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.URL, bytes.NewReader(raw))
	if err != nil {
		return TokenAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+b.HostToken)
	c := b.Client
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return TokenAnswer{}, fmt.Errorf("token from the overview: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &e)
		err := fmt.Errorf("token from the overview: HTTP %d %s", resp.StatusCode, cmp.Or(e.Message, strings.TrimSpace(string(body))))
		if e.Error == "not_installed" {
			err = fmt.Errorf("%w (%s)", ErrNotInstalled, err)
		}
		return TokenAnswer{}, err
	}
	var t TokenAnswer
	if err := json.Unmarshal(body, &t); err != nil || t.Token == "" {
		return TokenAnswer{}, errors.New("token from the overview: no token in the answer")
	}
	return t, nil
}
