package imagecache

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHub is Docker Hub as the mirror sees it: anonymous tokens per repository, manifests by
// tag and digest, layers behind a redirect to a CDN, one private repository.
type fakeHub struct {
	srv       *httptest.Server
	mu        sync.Mutex
	manifest  []byte
	layer     []byte
	gets      map[string]int // GET requests per path, the pulls Docker Hub counts
	heads     int
	down      bool
	authsSeen []string
}

const indexType = "application/vnd.oci.image.index.v1+json"

func newFakeHub(t *testing.T) *fakeHub {
	h := &fakeHub{manifest: []byte(`{"schemaVersion":2,"mediaType":"` + indexType + `","manifests":[]}`),
		layer: []byte(strings.Repeat("layer-bytes ", 1000)), gets: map[string]int{}}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *fakeHub) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down && strings.HasPrefix(r.URL.Path, "/v2/") {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	switch {
	case r.URL.Path == "/token":
		scope := r.URL.Query().Get("scope")
		if strings.Contains(scope, "private") {
			http.Error(w, "nope", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"token":"anon-`+scope+`","expires_in":300}`)
		return
	case strings.HasPrefix(r.URL.Path, "/cdn/"):
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "the CDN must not get the token", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(h.layer)))
		_, _ = w.Write(h.layer)
		return
	}
	h.authsSeen = append(h.authsSeen, r.Header.Get("Authorization"))
	name := strings.Split(strings.TrimPrefix(r.URL.Path, "/v2/"), "/manifests/")[0]
	name = strings.Split(name, "/blobs/")[0]
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer anon-repository:"+name+":pull") {
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+h.srv.URL+`/token",service="registry.docker.io",scope="repository:`+name+`:pull,push"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodGet {
		h.gets[r.URL.Path]++
	} else {
		h.heads++
	}
	md, ld := digestOf(h.manifest), digestOf(h.layer)
	switch r.URL.Path {
	case "/v2/library/alpine/manifests/latest", "/v2/library/alpine/manifests/" + md:
		w.Header().Set("Content-Type", indexType)
		w.Header().Set("Docker-Content-Digest", md)
		if r.Method == http.MethodGet {
			_, _ = w.Write(h.manifest)
		}
	case "/v2/library/alpine/blobs/" + ld:
		http.Redirect(w, r, h.srv.URL+"/cdn/"+ld, http.StatusTemporaryRedirect)
	default:
		http.Error(w, "unknown", http.StatusNotFound)
	}
}

func mirror(t *testing.T, hub *fakeHub, l Limits) (*httptest.Server, *Store) {
	t.Helper()
	store, _, _ := testStore(t, l)
	u, _ := url.Parse(hub.srv.URL)
	m := httptest.NewServer(NewServer(store, u, slog.New(slog.DiscardHandler)))
	t.Cleanup(m.Close)
	return m, store
}

func pull(t *testing.T, m *httptest.Server, method, path string, header ...string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, m.URL+path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, b
}

func TestTheMirrorPullsOnceAndServesFromTheNode(t *testing.T) {
	hub := newFakeHub(t)
	m, store := mirror(t, hub, Limits{MaxBytes: 1 << 20})
	if resp, _ := pull(t, m, "GET", "/v2/"); resp.StatusCode != 200 || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Fatalf("base: %v", resp.Status)
	}
	md, ld := digestOf(hub.manifest), digestOf(hub.layer)
	for i := range 3 {
		resp, b := pull(t, m, "GET", "/v2/library/alpine/manifests/latest", "Accept", indexType)
		if resp.StatusCode != 200 || string(b) != string(hub.manifest) || resp.Header.Get("Docker-Content-Digest") != md || resp.Header.Get("Content-Type") != indexType {
			t.Fatalf("manifest %d: %v %s", i, resp.Status, b)
		}
		resp, b = pull(t, m, "GET", "/v2/library/alpine/blobs/"+ld)
		if resp.StatusCode != 200 || string(b) != string(hub.layer) {
			t.Fatalf("layer %d: %v %d bytes", i, resp.Status, len(b))
		}
	}
	// The tag is asked for every time (HEAD, not counted), the content fetched once.
	if hub.gets["/v2/library/alpine/manifests/"+md] != 1 || hub.gets["/v2/library/alpine/blobs/"+ld] != 1 || hub.heads != 3 {
		t.Fatalf("Docker Hub saw %v GETs and %d HEADs", hub.gets, hub.heads)
	}
	if st := store.Stats(); st.Items != 2 || st.Hits != 4 || st.ServedBytes == 0 {
		t.Fatalf("stats: %+v", st)
	}
	// A range of a cached layer, as a daemon resumes.
	if resp, b := pull(t, m, "GET", "/v2/library/alpine/blobs/"+ld, "Range", "bytes=6-10"); resp.StatusCode != 206 || string(b) != "bytes" {
		t.Fatalf("range: %v %q", resp.Status, b)
	}
}

func TestTheMirrorNeverUsesTheJobsCredentials(t *testing.T) {
	hub := newFakeHub(t)
	m, store := mirror(t, hub, Limits{MaxBytes: 1 << 20})
	resp, _ := pull(t, m, "GET", "/v2/example-org/private/manifests/latest", "Authorization", "Bearer job-secret")
	if resp.StatusCode != 404 {
		t.Fatalf("a private image is the daemon's business with Docker Hub: %v", resp.Status)
	}
	pull(t, m, "GET", "/v2/library/alpine/manifests/latest", "Authorization", "Basic am9iOnNlY3JldA==")
	for _, a := range hub.authsSeen {
		if strings.Contains(a, "secret") {
			t.Fatalf("Docker Hub got the job's credentials: %q", a)
		}
	}
	if st := store.Stats(); st.Items != 1 {
		t.Fatalf("only the public manifest is kept: %+v", st)
	}
}

func TestTheMirrorServesKnownTagsWhenDockerHubIsDown(t *testing.T) {
	hub := newFakeHub(t)
	m, _ := mirror(t, hub, Limits{MaxBytes: 1 << 20})
	pull(t, m, "GET", "/v2/library/alpine/manifests/latest")
	hub.mu.Lock()
	hub.down = true
	hub.mu.Unlock()
	if resp, b := pull(t, m, "GET", "/v2/library/alpine/manifests/latest"); resp.StatusCode != 200 || string(b) != string(hub.manifest) {
		t.Fatalf("known tag while down: %v", resp.Status)
	}
	if resp, _ := pull(t, m, "GET", "/v2/library/alpine/manifests/edge"); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("unknown tag while down: %v", resp.Status)
	}
}

func TestTheMirrorPassesOnWhatDoesNotFit(t *testing.T) {
	hub := newFakeHub(t)
	m, store := mirror(t, hub, Limits{MaxBytes: 100})
	ld := digestOf(hub.layer)
	for range 2 {
		if resp, b := pull(t, m, "GET", "/v2/library/alpine/blobs/"+ld); resp.StatusCode != 200 || string(b) != string(hub.layer) {
			t.Fatalf("layer larger than the cache: %v %d bytes", resp.Status, len(b))
		}
	}
	if st := store.Stats(); st.Items != 0 || st.Refused != 2 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestTheMirrorRefusesAllButPulls(t *testing.T) {
	hub := newFakeHub(t)
	m, _ := mirror(t, hub, Limits{MaxBytes: 1 << 20})
	for _, c := range []struct{ method, path string }{
		{"PUT", "/v2/library/alpine/manifests/latest"},
		{"POST", "/v2/library/alpine/blobs/uploads/"},
		{"DELETE", "/v2/library/alpine/manifests/latest"},
		{"GET", "/v2/_catalog"},
		{"GET", "/v2/library/alpine/tags/list"},
		{"GET", "/v2/../../etc/manifests/latest"},
		{"GET", "/v2/library/alpine/blobs/sha512:abc"},
		{"GET", "/v2/alpine/manifests/latest"},
		{"GET", "/token"},
	} {
		if resp, _ := pull(t, m, c.method, c.path); resp.StatusCode < 400 {
			t.Errorf("%s %s: %v", c.method, c.path, resp.Status)
		}
	}
}

func TestALayerIsKeptWhenTheDaemonGoesAwayMidway(t *testing.T) {
	hub := newFakeHub(t)
	hub.layer = []byte(strings.Repeat("x", 4<<20))
	m, store := mirror(t, hub, Limits{MaxBytes: 1 << 30})
	ld := digestOf(hub.layer)
	resp, err := http.Get(m.URL + "/v2/library/alpine/blobs/" + ld)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadFull(resp.Body, make([]byte, 100))
	resp.Body.Close()
	for range 200 {
		if _, ok := store.Has(ld); ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the layer did not reach the cache")
}

func TestAManifestFetchedAsABlobDoesNotServeAsAManifest(t *testing.T) {
	hub := newFakeHub(t)
	m, store := mirror(t, hub, Limits{MaxBytes: 1 << 20})
	md := digestOf(hub.manifest)
	// Docker Hub serves a manifest on the blob path too; a job can ask for it there.
	store.Put(md, "", hub.manifest)
	resp, b := pull(t, m, "GET", "/v2/library/alpine/manifests/latest")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != indexType || string(b) != string(hub.manifest) {
		t.Fatalf("manifest: %v %q", resp.Status, resp.Header.Get("Content-Type"))
	}
	if it, _ := store.Has(md); it.MediaType != indexType {
		t.Fatalf("kept as %+v", it)
	}
}

func TestHeadIsNoPull(t *testing.T) {
	hub := newFakeHub(t)
	m, store := mirror(t, hub, Limits{MaxBytes: 1 << 20})
	ld := digestOf(hub.layer)
	pull(t, m, "GET", "/v2/library/alpine/blobs/"+ld)
	before := store.Stats()
	if resp, _ := pull(t, m, "HEAD", "/v2/library/alpine/blobs/"+ld); resp.StatusCode != 200 || resp.ContentLength != int64(len(hub.layer)) {
		t.Fatalf("head: %v %d", resp.Status, resp.ContentLength)
	}
	if after := store.Stats(); after.Hits != before.Hits || after.ServedBytes != before.ServedBytes {
		t.Fatalf("a HEAD counted: %+v → %+v", before, after)
	}
}

func TestAStalledDownloadEnds(t *testing.T) {
	defer func(was time.Duration) { stallTimeout = was }(stallTimeout)
	stallTimeout = 200 * time.Millisecond
	stall := make(chan struct{})
	t.Cleanup(func() { close(stall) })
	layer := []byte(strings.Repeat("y", 1000))
	ld := digestOf(layer)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(layer)))
		_, _ = w.Write(layer[:10])
		w.(http.Flusher).Flush()
		select {
		case <-stall:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(up.Close)
	store, _, _ := testStore(t, Limits{MaxBytes: 1 << 20})
	u, _ := url.Parse(up.URL)
	srv := NewServer(store, u, slog.New(slog.DiscardHandler))
	m := httptest.NewServer(srv)
	t.Cleanup(m.Close)
	resp, err := http.Get(m.URL + "/v2/library/alpine/blobs/" + ld)
	if err == nil {
		_, _ = io.ReadAll(resp.Body) // ends when the download is given up
		resp.Body.Close()
	}
	for range 100 {
		if srv.claim(ld) {
			if st := store.Stats(); st.Items != 0 || st.UsedBytes != 0 {
				t.Fatalf("a broken download stays: %+v", st)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the stalled download still holds the layer")
}
