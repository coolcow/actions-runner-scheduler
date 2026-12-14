package actionscache

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// cacheServer is a node's cache server with a test issuer and a fake GitHub behind it.
type cacheServer struct {
	*httptest.Server
	is       *issuer
	ts       *testStore
	upstream []string
}

func newCacheServer(t *testing.T, l Limits) *cacheServer {
	t.Helper()
	cs := &cacheServer{is: newIssuer(t), ts: newTestStore(t, l)}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cs.upstream = append(cs.upstream, r.URL.Path+" "+r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(gh.Close)
	up, _ := url.Parse(gh.URL + "/")
	v := cs.is.verifier(t0)
	cs.Server = httptest.NewUnstartedServer(nil)
	srv, err := NewServer(cs.ts.Store, v.Verify, "http://"+cs.Listener.Addr().String(), up, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	cs.Config.Handler = srv
	cs.Start()
	t.Cleanup(cs.Close)
	return cs
}

// call calls a method of the cache service as actions/cache does.
func (cs *cacheServer) call(t *testing.T, token, method string, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, cs.URL+twirpPrefix+method, strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func put(t *testing.T, u, body string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, u, strings.NewReader(body))
	req.Header.Set("x-ms-blob-type", "BlockBlob")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func get(t *testing.T, u string, header ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestSaveAndRestoreLikeActionsCache(t *testing.T) {
	cs := newCacheServer(t, Limits{MaxBytes: 1 << 20})
	tok := cs.is.token(t, jobClaims("42", "refs/heads/main"))

	// Save: reserve, upload in blocks as the Azure SDK does, commit the list, finalize.
	code, out := cs.call(t, tok, "CreateCacheEntry", map[string]any{"key": "npm-abc", "version": "v1",
		"metadata": map[string]any{"repository_id": "42"}})
	if code != 200 || out["ok"] != true {
		t.Fatalf("create: %d %v", code, out)
	}
	up := out["signed_upload_url"].(string)
	if put(t, up+"&comp=block&blockid=QUFB", "hello ") != 201 || put(t, up+"&comp=block&blockid=QkJC", "cache") != 201 {
		t.Fatal("put block")
	}
	list := `<?xml version="1.0" encoding="utf-8"?><BlockList><Latest>QUFB</Latest><Latest>QkJC</Latest></BlockList>`
	if code := put(t, up+"&comp=blocklist", list); code != 201 {
		t.Fatalf("block list: %d", code)
	}
	code, out = cs.call(t, tok, "FinalizeCacheEntryUpload", map[string]any{"key": "npm-abc", "version": "v1", "size_bytes": "11"})
	if code != 200 || out["ok"] != true || out["entry_id"] == "" {
		t.Fatalf("finalize: %d %v", code, out)
	}

	// Restore by a restore key, in camelCase as other clients send it.
	code, out = cs.call(t, tok, "GetCacheEntryDownloadURL", map[string]any{"key": "npm-xyz", "restoreKeys": []string{"npm-"}, "version": "v1"})
	if code != 200 || out["ok"] != true || out["matched_key"] != "npm-abc" {
		t.Fatalf("lookup: %d %v", code, out)
	}
	dl := out["signed_download_url"].(string)
	if code, body := get(t, dl); code != 200 || body != "hello cache" {
		t.Fatalf("download: %d %q", code, body)
	}
	if code, body := get(t, dl, "x-ms-range", "bytes=6-10"); code != 206 || body != "cache" {
		t.Fatalf("ranged download: %d %q", code, body)
	}

	// Another repository on the same node finds nothing.
	other := cs.is.token(t, jobClaims("43", "refs/heads/main"))
	if code, out := cs.call(t, other, "GetCacheEntryDownloadURL", map[string]any{"key": "npm-abc", "restore_keys": []string{"npm-"}, "version": "v1"}); code != 200 || out["ok"] == true {
		t.Fatalf("other repository: %d %v", code, out)
	}
	// The same key again: GitHub answers 409, which actions/cache reports as a warning.
	if code, _ := cs.call(t, tok, "CreateCacheEntry", map[string]any{"key": "npm-abc", "version": "v1"}); code != 409 {
		t.Fatalf("second save: %d", code)
	}
}

func TestSingleUploadAndItsChecks(t *testing.T) {
	cs := newCacheServer(t, Limits{MaxBytes: 8})
	tok := cs.is.token(t, jobClaims("42", "refs/heads/main"))
	_, out := cs.call(t, tok, "CreateCacheEntry", map[string]any{"key": "k", "version": "v1"})
	up := out["signed_upload_url"].(string)

	if code := put(t, strings.Replace(up, "sig=", "sig=x", 1), "abc"); code != 403 {
		t.Fatalf("forged upload address: %d", code)
	}
	if code := put(t, up, "123456789"); code != http.StatusInsufficientStorage {
		t.Fatalf("above the limit: %d", code)
	}
	if code := put(t, up, "abc"); code != 201 {
		t.Fatalf("single put: %d", code)
	}
	if code, _ := cs.call(t, tok, "FinalizeCacheEntryUpload", map[string]any{"key": "k", "version": "v1", "sizeBytes": 3}); code != 200 {
		t.Fatalf("finalize: %d", code)
	}
	_, out = cs.call(t, tok, "GetCacheEntryDownloadURL", map[string]any{"key": "k", "version": "v1"})
	dl := out["signed_download_url"].(string)
	u, _ := url.Parse(dl)
	q := u.Query()
	q.Set("exp", "99999999999")
	u.RawQuery = q.Encode()
	if code, _ := get(t, u.String()); code != 403 {
		t.Fatalf("download with a longer life than signed: %d", code)
	}
	cs.ts.now = cs.ts.now.Add(downloadValid + time.Minute)
	if code, _ := get(t, dl); code != 403 {
		t.Fatalf("expired download address: %d", code)
	}
}

func TestTheCacheServiceWantsAValidToken(t *testing.T) {
	cs := newCacheServer(t, Limits{MaxBytes: 1 << 20})
	body := map[string]any{"key": "k", "version": "v1"}
	if code, _ := cs.call(t, "", "CreateCacheEntry", body); code != 401 {
		t.Fatalf("without token: %d", code)
	}
	if code, _ := cs.call(t, newIssuer(t).token(t, jobClaims("1", "refs/heads/main")), "CreateCacheEntry", body); code != 401 {
		t.Fatalf("token of another issuer: %d", code)
	}
	if code, _ := cs.call(t, cs.is.token(t, jobClaims("1", "refs/heads/main")), "DeleteCacheEntry", body); code != 404 {
		t.Fatalf("unknown method: %d", code)
	}
	if len(cs.upstream) != 0 {
		t.Fatalf("cache calls must never reach GitHub: %v", cs.upstream)
	}
}

func TestEverythingElseGoesToGitHub(t *testing.T) {
	cs := newCacheServer(t, Limits{MaxBytes: 1 << 20})
	req, _ := http.NewRequest(http.MethodPost, cs.URL+"/twirp/github.actions.results.api.v1.ArtifactService/CreateArtifact", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer abc")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(cs.upstream) != 1 || cs.upstream[0] != "/twirp/github.actions.results.api.v1.ArtifactService/CreateArtifact Bearer abc" {
		t.Fatalf("artifact call: %d %v", resp.StatusCode, cs.upstream)
	}
	if code, _ := get(t, cs.URL+"/somewhere"); code != 404 {
		t.Fatalf("other paths: %d", code)
	}
}
