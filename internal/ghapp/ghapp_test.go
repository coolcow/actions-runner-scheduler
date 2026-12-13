package ghapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testKey(t *testing.T, pkcs8 bool) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if pkcs8 {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

// verify checks a JWT the way GitHub does: the signature with the app's public key, the issuer
// and the time window.
func verify(t *testing.T, key *rsa.PrivateKey, jwt string, now time.Time) {
	t.Helper()
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", jwt)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("signature: %v", err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iat, Exp int64
		Iss      string
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.Iss != "Iv1.abc" || c.Iat > now.Unix() || c.Exp <= now.Unix() || c.Exp-c.Iat > 600 {
		t.Fatalf("claims %+v at %d", c, now.Unix())
	}
}

func TestNewReadsBothKeyFormatsAndRefusesOthers(t *testing.T) {
	for _, pkcs8 := range []bool{false, true} {
		_, p := testKey(t, pkcs8)
		if _, err := New("Iv1.abc", 1, p); err != nil {
			t.Errorf("pkcs8 %v: %v", pkcs8, err)
		}
	}
	if _, err := New("Iv1.abc", 1, []byte("not a key")); err == nil {
		t.Error("garbage accepted")
	}
	_, p := testKey(t, false)
	if _, err := New(" ", 1, p); err == nil {
		t.Error("empty client id accepted")
	}
}

func TestResolveAndTokenAsGitHubWouldAnswer(t *testing.T) {
	key, p := testKey(t, false)
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	var issued atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verify(t, key, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), now)
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/example-org/web/installation":
			_, _ = w.Write([]byte(`{"id": 42}`))
		case r.Method == "GET" && r.URL.Path == "/orgs/example-org/installation":
			_, _ = w.Write([]byte(`{"id": 43}`))
		case r.Method == "POST" && r.URL.Path == "/app/installations/42/access_tokens":
			n := issued.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "ghs_" + string(rune('0'+n)), "expires_at": now.Add(time.Hour)})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	defer gh.Close()

	a, err := New("Iv1.abc", 0, p)
	if err != nil {
		t.Fatal(err)
	}
	a.API, a.Now = gh.URL, func() time.Time { return now }
	if _, err := a.Token(context.Background()); err == nil {
		t.Fatal("a token without an installation and without a repository to find it")
	}
	// Token finds the installation itself through Repo.
	lazy, _ := New("Iv1.abc", 0, p)
	lazy.API, lazy.Now, lazy.Repo = gh.URL, a.Now, "example-org/web"
	if tok, err := lazy.Token(context.Background()); err != nil || tok == "" || lazy.InstallationID != 42 {
		t.Fatalf("lazy token %q, %v, installation %d", tok, err, lazy.InstallationID)
	}
	issued.Store(0)
	if err := a.Resolve(context.Background(), "https://github.com/example-org/web"); err != nil || a.InstallationID != 42 {
		t.Fatalf("resolve: %v, %d", err, a.InstallationID)
	}
	org, _ := New("Iv1.abc", 0, p)
	org.API, org.Now = gh.URL, a.Now
	if err := org.Resolve(context.Background(), "https://github.com/example-org"); err != nil || org.InstallationID != 43 {
		t.Fatalf("resolve org: %v, %d", err, org.InstallationID)
	}
	other, _ := New("Iv1.abc", 0, p)
	other.API, other.Now = gh.URL, a.Now
	if err := other.Resolve(context.Background(), "https://github.com/someone/else"); err == nil || !strings.Contains(err.Error(), "installed") {
		t.Fatalf("resolve where the app is not installed: %v", err)
	}

	tok, err := a.Token(context.Background())
	if err != nil || tok != "ghs_1" {
		t.Fatalf("token %q, %v", tok, err)
	}
	// Kept while it lasts, renewed five minutes before it ends.
	now = now.Add(50 * time.Minute)
	if tok, _ := a.Token(context.Background()); tok != "ghs_1" {
		t.Fatalf("renewed too early: %q", tok)
	}
	now = now.Add(6 * time.Minute)
	if tok, _ := a.Token(context.Background()); tok != "ghs_2" {
		t.Fatalf("not renewed: %q", tok)
	}
}
