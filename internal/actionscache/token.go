// Package actionscache is a node's own Actions cache (docs/actions-cache.md): it answers the
// cache service of GitHub Actions (version 2, which actions/cache and the setup actions use)
// for the runners of the node, keeps the archives on the node's disk within a fixed limit, and
// passes every other request of the results service on to GitHub.
//
// Every request is checked against the job's runtime token, which GitHub signs: the repository
// and the cache scopes (branches) come from the token alone, never from the request, so a job
// sees only the caches of its own repository and the branches GitHub lets it read.
package actionscache

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHub's issuer of the runtime tokens of Actions jobs and where it publishes its keys.
const (
	Issuer  = "https://token.actions.githubusercontent.com"
	JWKSURL = Issuer + "/.well-known/jwks"
)

// The permission bits of a cache scope in the token.
const (
	permRead  = 1
	permWrite = 2
)

// Grant is one cache scope of a token: a ref such as refs/heads/main, and whether the job may
// read it, write it or both.
type Grant struct {
	Scope      string
	Permission int
}

// Principal is what a verified token allows: the repository and its cache scopes.
type Principal struct {
	Repo   string
	Grants []Grant
}

// WriteScope is the scope a job saves into (its own ref), "" when it may save nowhere.
func (p Principal) WriteScope() string {
	for _, g := range p.Grants {
		if g.Permission&permWrite != 0 {
			return g.Scope
		}
	}
	return ""
}

// ReadScopes are the scopes a job restores from, its own first, as GitHub searches them.
func (p Principal) ReadScopes() []string {
	gs := slices.Clone(p.Grants)
	slices.SortStableFunc(gs, func(a, b Grant) int { return b.Permission - a.Permission })
	var out []string
	for _, g := range gs {
		if g.Permission&permRead != 0 {
			out = append(out, g.Scope)
		}
	}
	return out
}

// Verifier checks runtime tokens against the issuer's published keys (RS256), with the
// standard library only.
type Verifier struct {
	Issuer, JWKSURL string
	Client          *http.Client
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu       sync.Mutex
	keys     map[string]*rsa.PublicKey
	fetched  time.Time
	lastTry  time.Time
	lastFail error
}

// NewVerifier verifies GitHub's runtime tokens.
func NewVerifier() *Verifier {
	return &Verifier{Issuer: Issuer, JWKSURL: JWKSURL, Client: &http.Client{Timeout: 10 * time.Second}}
}

var errToken = errors.New("invalid runtime token")

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// Verify checks a token's signature, issuer and time, and returns what it allows.
func (v *Verifier) Verify(ctx context.Context, raw string) (Principal, error) {
	if len(raw) == 0 || len(raw) > 16<<10 {
		return Principal{}, errToken
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return Principal{}, errToken
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := decodePart(parts[0], &header); err != nil || header.Alg != "RS256" {
		return Principal{}, errToken
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Principal{}, errToken
	}
	keys, err := v.keysFor(ctx, header.Kid)
	if err != nil {
		return Principal{}, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	ok := false
	for _, k := range keys {
		if rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig) == nil {
			ok = true
			break
		}
	}
	if !ok {
		return Principal{}, errToken
	}
	var claims struct {
		Iss    string          `json:"iss"`
		Exp    json.Number     `json:"exp"`
		Nbf    json.Number     `json:"nbf"`
		RepoID json.RawMessage `json:"repository_id"`
		AC     string          `json:"ac"`
	}
	if err := decodePart(parts[1], &claims); err != nil {
		return Principal{}, errToken
	}
	if strings.TrimSuffix(claims.Iss, "/") != strings.TrimSuffix(v.Issuer, "/") {
		return Principal{}, errToken
	}
	now := v.now().Unix()
	exp, err := claims.Exp.Int64()
	if err != nil || now >= exp+60 {
		return Principal{}, errToken
	}
	if nbf, err := claims.Nbf.Int64(); err == nil && now < nbf-60 {
		return Principal{}, errToken
	}
	return principal(claims.RepoID, claims.AC)
}

// principal reads the repository and the grants of a verified token.
func principal(rawRepo json.RawMessage, ac string) (Principal, error) {
	var repo string
	var s string
	var n json.Number
	switch {
	case json.Unmarshal(rawRepo, &s) == nil:
		repo = s
	case json.Unmarshal(rawRepo, &n) == nil:
		repo = n.String()
	}
	if id, err := strconv.ParseInt(repo, 10, 64); err != nil || id <= 0 {
		return Principal{}, fmt.Errorf("%w: no repository", errToken)
	}
	var grants []Grant
	if err := json.Unmarshal([]byte(ac), &grants); err != nil || len(grants) == 0 || len(grants) > 64 {
		return Principal{}, fmt.Errorf("%w: no cache scopes", errToken)
	}
	for _, g := range grants {
		if g.Scope == "" || len(g.Scope) > 512 || g.Permission < 1 || g.Permission > 3 {
			return Principal{}, fmt.Errorf("%w: bad cache scope", errToken)
		}
	}
	return Principal{Repo: repo, Grants: grants}, nil
}

func decodePart(part string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(part)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	return dec.Decode(v)
}

// keysFor returns the keys that may have signed a token with kid ("" = all). The keys are kept
// for an hour; an unknown kid fetches them again, at most every 30 seconds.
func (v *Verifier) keysFor(ctx context.Context, kid string) ([]*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	pick := func() []*rsa.PublicKey {
		if kid != "" {
			if k := v.keys[kid]; k != nil {
				return []*rsa.PublicKey{k}
			}
			return nil
		}
		var all []*rsa.PublicKey
		for _, k := range v.keys {
			all = append(all, k)
		}
		return all
	}
	now := v.now()
	if ks := pick(); len(ks) > 0 && now.Sub(v.fetched) < time.Hour {
		return ks, nil
	}
	if now.Sub(v.lastTry) < 30*time.Second {
		if ks := pick(); len(ks) > 0 {
			return ks, nil
		}
		if v.lastFail != nil {
			return nil, v.lastFail
		}
		return nil, errToken
	}
	v.lastTry = now
	keys, err := v.fetch(ctx)
	if err != nil {
		v.lastFail = err
		if ks := pick(); len(ks) > 0 {
			return ks, nil
		}
		return nil, err
	}
	v.keys, v.fetched, v.lastFail = keys, now, nil
	if ks := pick(); len(ks) > 0 {
		return ks, nil
	}
	return nil, errToken
}

// ErrKeys: the issuer's keys could not be fetched.
var ErrKeys = errors.New("token keys unavailable")

func (v *Verifier) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.JWKSURL, nil)
	if err != nil {
		return nil, err
	}
	client := v.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrKeys, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s", ErrKeys, resp.Status)
	}
	var set struct {
		Keys []struct{ Kty, Use, Alg, Kid, N, E string }
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrKeys, err)
	}
	keys := map[string]*rsa.PublicKey{}
	for i, k := range set.Keys {
		if k.Kty != "RSA" || (k.Use != "" && k.Use != "sig") || (k.Alg != "" && k.Alg != "RS256") {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(n) < 256 || len(e) == 0 || len(e) > 4 {
			continue
		}
		id := k.Kid
		if id == "" {
			id = "#" + strconv.Itoa(i)
		}
		keys[id] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: no RSA keys", ErrKeys)
	}
	return keys, nil
}
