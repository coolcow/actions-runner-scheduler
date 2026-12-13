package view

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coolcow/actions-runner-scheduler/internal/ghapp"
)

// Issuer issues installation tokens of the GitHub App (*ghapp.App).
type Issuer interface {
	Scoped(ctx context.Context, repos []string, perms map[string]string) (string, time.Time, error)
}

// Broker serves POST /api/host/token: a machine signs in with its report token and gets an
// installation token of the overview's GitHub App, for the repositories it names and with only
// the permissions of the purpose it names (ghapp.Permissions). The key stays here.
type Broker struct {
	Hosts *Registry
	App   Issuer
	// Allowed, when set, decides whether a machine may get a token for these repositories
	// (owner/repo, lower case) and purpose; why says what is missing when it may not.
	Allowed func(host, purpose string, repos []string) (ok bool, why string)
	Log     *slog.Logger
	Now     func() time.Time
	mu      sync.Mutex
	cache   map[string]ghapp.TokenAnswer
	issued  map[string][]time.Time // per machine, the last hour
}

const (
	// maxTokenRepos bounds the repositories of one token.
	maxTokenRepos = 50
	// maxTokensPerHour bounds the tokens one machine gets from GitHub in an hour; answers from
	// the cache do not count.
	maxTokensPerHour = 60
)

var ownerRepo = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func (b *Broker) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func brokerError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
}

func (b *Broker) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		brokerError(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	host, status := b.Hosts.Authenticate(req)
	switch status {
	case http.StatusUnauthorized:
		brokerError(w, status, "unauthorized", "a machine's report token is needed")
		return
	case http.StatusForbidden:
		brokerError(w, status, "revoked", "this machine's token is revoked")
		return
	}
	var in ghapp.TokenRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		brokerError(w, http.StatusBadRequest, "bad_request", "the body must be {\"purpose\": ..., \"repositories\": [...]}")
		return
	}
	perms, ok := ghapp.Permissions[in.Purpose]
	if !ok {
		brokerError(w, http.StatusBadRequest, "bad_request", "purpose must be runners or read")
		return
	}
	if len(in.Repositories) == 0 || len(in.Repositories) > maxTokenRepos {
		brokerError(w, http.StatusBadRequest, "bad_request", "one to 50 repositories")
		return
	}
	repos := make([]string, len(in.Repositories))
	for i, r := range in.Repositories {
		if !ownerRepo.MatchString(r) || strings.Contains(r, "..") {
			brokerError(w, http.StatusBadRequest, "bad_request", "repositories are owner/repo")
			return
		}
		repos[i] = strings.ToLower(r)
	}
	slices.Sort(repos)
	repos = slices.Compact(repos)
	owner, _, _ := strings.Cut(repos[0], "/")
	for _, r := range repos {
		if o, _, _ := strings.Cut(r, "/"); o != owner {
			brokerError(w, http.StatusBadRequest, "bad_request", "all repositories of one token belong to one owner")
			return
		}
	}
	if b.Allowed != nil {
		if ok, why := b.Allowed(host, in.Purpose, repos); !ok {
			if b.Log != nil {
				b.Log.Warn("token refused to a node", "host", host, "purpose", in.Purpose, "repositories", repos, "why", why)
			}
			brokerError(w, http.StatusForbidden, "not_allowed", why)
			return
		}
	}
	key := host + " " + in.Purpose + " " + strings.Join(repos, " ")
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.cache[key]
	if !ok || !now.Add(15*time.Minute).Before(t.ExpiresAt) {
		recent := slices.DeleteFunc(b.issued[host], func(at time.Time) bool { return now.Sub(at) > time.Hour })
		if len(recent) >= maxTokensPerHour {
			b.issued[host] = recent
			brokerError(w, http.StatusTooManyRequests, "too_many_requests", "too many tokens for this machine in the last hour")
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 30*time.Second)
		defer cancel()
		token, expires, err := b.App.Scoped(ctx, repos, perms)
		if err != nil {
			if errors.Is(err, ghapp.ErrNotInstalled) {
				brokerError(w, http.StatusNotFound, "not_installed", "the GitHub App is not installed on "+strings.Join(repos, ", "))
				return
			}
			if b.Log != nil {
				b.Log.Warn("no token from GitHub for a machine", "host", host, "purpose", in.Purpose, "repositories", repos, "error", err)
			}
			brokerError(w, http.StatusBadGateway, "github", "GitHub issued no token: "+err.Error())
			return
		}
		t = ghapp.TokenAnswer{Token: token, ExpiresAt: expires}
		if b.cache == nil {
			b.cache, b.issued = map[string]ghapp.TokenAnswer{}, map[string][]time.Time{}
		}
		b.cache[key] = t
		b.issued[host] = append(recent, now)
		if b.Log != nil {
			b.Log.Info("token issued to a machine", "host", host, "purpose", in.Purpose, "repositories", repos, "expires", expires)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(t)
}
