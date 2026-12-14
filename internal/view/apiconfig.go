package view

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"strings"
)

// API is the optional REST API of the overview (docs/api.md): /api/v1 serves the state of every
// host that reports here, and the priority overrides, to clients with an API token.
type API struct {
	// Overrides names an override file in a GitHub repository that the API reads and changes.
	// Without it the coordinator keeps the overrides, when there is one (Config.OverridesAtCoordinator);
	// with neither, the API offers the hosts only.
	Overrides *APIOverrides `json:"overrides,omitempty"`
	// Revoked lists client names whose tokens are no longer accepted.
	Revoked []string `json:"revoked,omitempty"`
	// RequestsPerMinute bounds the requests of one client (default 120).
	RequestsPerMinute int `json:"requestsPerMinute,omitempty"`
	// PageOverrides lets the overview page set and end overrides with a form, through the same
	// rules as the API. Off by default: the page has no login of its own, so this belongs behind
	// one (docs/overview.md "Login"). Needs Overrides or the coordinator.
	PageOverrides bool `json:"pageOverrides,omitempty"`
	// PageConfig lets the overview page read and change the machines' configuration and issue
	// report tokens for new machines, like an admin token. Off by default, and only behind a
	// login (docs/overview.md "Login"). Needs coordinator in view.json.
	PageConfig bool `json:"pageConfig,omitempty"`
}

// APIOverrides is the override file in a GitHub repository, the same one the hosts read
// (`overrides` in host.json).
type APIOverrides struct {
	// Repo is owner/repo; Branch and Path default to priority and priority.json.
	Repo   string `json:"repo"`
	Branch string `json:"branch,omitempty"`
	Path   string `json:"path,omitempty"`
	// TokenEnv names the variable with a GitHub token for Repo (Contents: read and write).
	// Without a token the API reads the file of a public repository and changes nothing.
	TokenEnv string `json:"tokenEnv,omitempty"`
}

// Access levels of an API token.
const (
	// APIRead allows every GET.
	APIRead = "read"
	// APIWrite also allows changing overrides and asking hosts to update.
	APIWrite = "write"
	// APIAdmin also allows reading and changing the machines' configuration and issuing their
	// report tokens (coordinator in view.json). Whoever holds it decides what runs on the machines.
	APIAdmin = "admin"
)

// LevelAtLeast says whether level allows what min needs (read < write < admin).
func LevelAtLeast(level, min string) bool {
	rank := map[string]int{APIRead: 1, APIWrite: 2, APIAdmin: 3}
	return rank[level] >= rank[min] && rank[min] > 0
}

var (
	repoName   = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	branchName = regexp.MustCompile(`^[A-Za-z0-9_.-][A-Za-z0-9_./-]{0,99}$`)
	filePath   = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
)

func (a *API) check() error {
	if o := a.Overrides; o != nil {
		if o.Branch == "" {
			o.Branch = "priority"
		}
		if o.Path == "" {
			o.Path = "priority.json"
		}
		switch {
		case !repoName.MatchString(o.Repo):
			return errors.New("view config: api.overrides.repo must be owner/repo")
		case !branchName.MatchString(o.Branch) || strings.Contains(o.Branch, ".."):
			return errors.New("view config: api.overrides.branch is no branch name")
		case !filePath.MatchString(o.Path) || strings.Contains(o.Path, ".."):
			return errors.New("view config: api.overrides.path must be a path inside the repository")
		}
	}
	if a.RequestsPerMinute <= 0 {
		a.RequestsPerMinute = 120
	}
	return nil
}

// APIToken is the token of one API client: "<client>.<HMAC-SHA256 of level and client>", keyed
// with the overview's secret. The overview needs no list of tokens, a client cannot raise its
// own level, and a machine's report token (HostToken) never opens the API.
//
// The label inside the HMAC still reads "mcp-": the tokens were first issued for the MCP
// endpoint the overview had before the REST API, and keeping the label keeps them valid.
func APIToken(secret, client, level string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("mcp-" + level + ":" + client))
	return client + "." + hex.EncodeToString(m.Sum(nil))
}

// APIClient checks an Authorization header against the API tokens: the client's name and level,
// or ok false. Revoked clients count as known (revoked true) so the caller can say so.
func (c *Config) APIClient(secret, authorization string) (client, level string, revoked, ok bool) {
	token, found := strings.CutPrefix(authorization, "Bearer ")
	client, _, _ = strings.Cut(token, ".")
	if !found || secret == "" || !hostName.MatchString(client) {
		return "", "", false, false
	}
	// Compare with every level, always, so the time does not tell which one matched.
	read := subtle.ConstantTimeCompare([]byte(token), []byte(APIToken(secret, client, APIRead)))
	write := subtle.ConstantTimeCompare([]byte(token), []byte(APIToken(secret, client, APIWrite)))
	admin := subtle.ConstantTimeCompare([]byte(token), []byte(APIToken(secret, client, APIAdmin)))
	switch {
	case admin == 1:
		level = APIAdmin
	case write == 1:
		level = APIWrite
	case read == 1:
		level = APIRead
	default:
		return "", "", false, false
	}
	return client, level, c.API != nil && slices.Contains(c.API.Revoked, client), true
}
