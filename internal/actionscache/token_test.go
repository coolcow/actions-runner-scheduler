package actionscache

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// issuer is a stand-in for GitHub's token issuer.
type issuer struct {
	key     *rsa.PrivateKey
	kid     string
	srv     *httptest.Server
	fetches atomic.Int32
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	is := &issuer{key: key, kid: "k1"}
	is.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		is.fetches.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": is.kid,
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(is.srv.Close)
	return is
}

func (is *issuer) verifier(now time.Time) *Verifier {
	return &Verifier{Issuer: Issuer, JWKSURL: is.srv.URL, Client: is.srv.Client(), Now: func() time.Time { return now }}
}

// token signs claims; ac is the job's cache scopes.
func (is *issuer) token(t *testing.T, claims map[string]any) string {
	t.Helper()
	enc := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	head := enc(map[string]string{"alg": "RS256", "typ": "JWT", "kid": is.kid})
	body := enc(claims)
	sum := sha256.Sum256([]byte(head + "." + body))
	sig, err := rsa.SignPKCS1v15(rand.Reader, is.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return head + "." + body + "." + base64.RawURLEncoding.EncodeToString(sig)
}

var t0 = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

// jobClaims are the claims of a job of repo on ref, which may also read main.
func jobClaims(repo any, ref string) map[string]any {
	ac := `[{"Scope":"` + ref + `","Permission":3},{"Scope":"refs/heads/main","Permission":1}]`
	return map[string]any{"iss": Issuer, "exp": t0.Add(time.Hour).Unix(), "nbf": t0.Add(-time.Minute).Unix(),
		"repository_id": repo, "ac": ac}
}

func TestVerifyAcceptsAGitHubToken(t *testing.T) {
	is := newIssuer(t)
	p, err := is.verifier(t0).Verify(context.Background(), is.token(t, jobClaims("1234", "refs/heads/feature")))
	if err != nil {
		t.Fatal(err)
	}
	if p.Repo != "1234" || p.WriteScope() != "refs/heads/feature" {
		t.Fatalf("principal %+v", p)
	}
	if got := p.ReadScopes(); len(got) != 2 || got[0] != "refs/heads/feature" || got[1] != "refs/heads/main" {
		t.Fatalf("read scopes %v: the job's own ref first", got)
	}
	// The repository id may come as a number too.
	if p, err := is.verifier(t0).Verify(context.Background(), is.token(t, jobClaims(1234, "refs/heads/x"))); err != nil || p.Repo != "1234" {
		t.Fatalf("numeric repository_id: %+v %v", p, err)
	}
}

func TestVerifyRefusesForgedAndOldTokens(t *testing.T) {
	is, other := newIssuer(t), newIssuer(t)
	v := is.verifier(t0)
	ctx := context.Background()
	good := jobClaims("1", "refs/heads/main")
	cases := map[string]string{
		"other key":    other.token(t, good),
		"garbage":      "a.b.c",
		"empty":        "",
		"wrong issuer": is.token(t, merge(good, map[string]any{"iss": "https://example.com"})),
		"expired":      is.token(t, merge(good, map[string]any{"exp": t0.Add(-2 * time.Minute).Unix()})),
		"not yet":      is.token(t, merge(good, map[string]any{"nbf": t0.Add(10 * time.Minute).Unix()})),
		"no repo":      is.token(t, merge(good, map[string]any{"repository_id": ""})),
		"no scopes":    is.token(t, merge(good, map[string]any{"ac": "[]"})),
		"bad scope":    is.token(t, merge(good, map[string]any{"ac": `[{"Scope":"x","Permission":9}]`})),
	}
	for name, tok := range cases {
		if _, err := v.Verify(ctx, tok); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A tampered body breaks the signature.
	tok := is.token(t, good)
	tampered := tok[:len(tok)-10] + "AAAAAAAAAA"
	if _, err := v.Verify(ctx, tampered); err == nil {
		t.Error("tampered signature accepted")
	}
}

func TestVerifierKeepsTheKeys(t *testing.T) {
	is := newIssuer(t)
	v := is.verifier(t0)
	now := t0
	v.Now = func() time.Time { return now }
	for range 5 {
		if _, err := v.Verify(context.Background(), is.token(t, jobClaims("1", "refs/heads/main"))); err != nil {
			t.Fatal(err)
		}
	}
	if n := is.fetches.Load(); n != 1 {
		t.Fatalf("keys fetched %d times, want once", n)
	}
	// An unknown key id fetches again, but not more than every 30 seconds.
	is.kid = "k2"
	now = now.Add(31 * time.Second)
	for range 3 {
		_, _ = v.Verify(context.Background(), is.token(t, jobClaims("1", "refs/heads/main")))
	}
	if n := is.fetches.Load(); n != 2 {
		t.Fatalf("keys fetched %d times, want 2", n)
	}
}

func merge(a, b map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
