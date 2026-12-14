package imagecache

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Upstream is Docker Hub's registry, the only one the cache mirrors: a daemon's
// registry-mirrors covers Docker Hub alone.
const Upstream = "https://registry-1.docker.io"

// maxManifest is the largest manifest the cache passes on, as Docker's own registry.
const maxManifest = 4 << 20

var (
	// namePattern is a repository on Docker Hub, as a daemon asks its mirror for it
	// (library/alpine, example-org/web).
	namePattern = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)+$`)
	tagPattern  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
)

// manifestTypes are what the cache asks Docker Hub for when the daemon names none.
var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

// Server is the mirror the Docker daemons of the jobs pull through. It serves only what
// anyone may pull: it signs in to Docker Hub anonymously and never passes on a job's
// credentials, so nothing private lands in the cache. What it cannot serve, the daemon pulls
// from Docker Hub itself.
type Server struct {
	store    *Store
	upstream *url.URL
	client   *http.Client
	log      *slog.Logger

	mu       sync.Mutex
	tokens   map[string]token // per repository, anonymous
	inflight map[string]bool  // digests being downloaded into the cache
	limited  string           // the pull limit Docker Hub last reported as used up, for the log
}

type token struct {
	value   string
	expires time.Time
}

// NewServer is a mirror of upstream (Upstream; a test server in tests) on store.
func NewServer(store *Store, upstream *url.URL, log *slog.Logger) *Server {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 30 * time.Second
	client := &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		// Layers come from a CDN by a signed address; the token is for Docker Hub alone.
		req.Header.Del("Authorization")
		return nil
	}}
	return &Server{store: store, upstream: upstream, log: log, client: client,
		tokens: map[string]token{}, inflight: map[string]bool{}}
}

// ServeHTTP answers the registry API (distribution v2) for pulls: the base check, manifests
// and blobs, GET and HEAD.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		regError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "this mirror only serves pulls")
		return
	}
	p := r.URL.Path
	if p == "/v2/" || p == "/v2" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
		return
	}
	rest, ok := strings.CutPrefix(p, "/v2/")
	if !ok {
		regError(w, http.StatusNotFound, "NAME_UNKNOWN", "not a registry path")
		return
	}
	for _, kind := range []string{"/manifests/", "/blobs/"} {
		i := strings.LastIndex(rest, kind)
		if i < 0 {
			continue
		}
		name, ref := rest[:i], rest[i+len(kind):]
		if !namePattern.MatchString(name) || len(name) > 255 {
			regError(w, http.StatusNotFound, "NAME_INVALID", "not a repository on Docker Hub")
			return
		}
		if kind == "/blobs/" {
			if !ValidDigest(ref) {
				regError(w, http.StatusNotFound, "DIGEST_INVALID", "not a sha256 digest")
				return
			}
			s.blob(w, r, name, ref)
			return
		}
		if !ValidDigest(ref) && !tagPattern.MatchString(ref) {
			regError(w, http.StatusNotFound, "MANIFEST_INVALID", "not a tag or digest")
			return
		}
		s.manifest(w, r, name, ref)
		return
	}
	regError(w, http.StatusNotFound, "UNSUPPORTED", "this mirror only serves pulls")
}

func regError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": code, "message": msg}}})
}

// accept is what the daemon accepts for a manifest, or manifestTypes.
func accept(r *http.Request) string {
	if a := r.Header.Values("Accept"); len(a) > 0 {
		return strings.Join(a, ", ")
	}
	return strings.Join(manifestTypes, ", ")
}

// manifest serves a manifest. A tag is resolved at Docker Hub with HEAD on every pull, which
// its pull limit does not count, so a moved tag is seen at once; only a digest the cache does
// not hold yet is fetched. When Docker Hub cannot be asked, the digest last seen for the tag
// serves.
func (s *Server) manifest(w http.ResponseWriter, r *http.Request, name, ref string) {
	digest := ref
	if !ValidDigest(ref) {
		resp, err := s.upstreamDo(r.Context(), http.MethodHead, name, "/manifests/"+ref, accept(r))
		switch {
		case err == nil && resp.StatusCode == http.StatusOK && ValidDigest(resp.Header.Get("Docker-Content-Digest")):
			digest = resp.Header.Get("Docker-Content-Digest")
			resp.Body.Close()
		case (err == nil && resp.StatusCode != http.StatusOK || errors.Is(err, errNotPublic)) && failStatus(resp, err) == http.StatusNotFound:
			// Not there, or private: the daemon asks Docker Hub itself and gets its answer.
			if resp != nil {
				resp.Body.Close()
			}
			regError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", upstreamError(resp, err))
			return
		default:
			if resp != nil {
				resp.Body.Close()
			}
			d, ok := s.store.Resolve(name, ref)
			if !ok {
				s.log.Warn("image cache: Docker Hub not reachable for a tag", "repository", logSafe(name), "tag", logSafe(ref), "error", upstreamError(resp, err))
				regError(w, http.StatusBadGateway, "UNAVAILABLE", "Docker Hub not reachable")
				return
			}
			digest = d
		}
		defer func() {
			if _, ok := s.store.Has(digest); ok {
				s.store.Tag(name, ref, digest)
			}
		}()
	}
	// Only what was fetched as a manifest serves as one: the same bytes kept through the blob
	// path have no media type, and a daemon refuses a manifest without one.
	if f, it, ok := s.store.Get(digest, r.Method == http.MethodGet); ok {
		defer f.Close()
		if it.MediaType != "" {
			w.Header().Set("Content-Type", it.MediaType)
			w.Header().Set("Docker-Content-Digest", digest)
			http.ServeContent(w, r, "", time.Time{}, f)
			return
		}
	}
	resp, err := s.upstreamDo(r.Context(), http.MethodGet, name, "/manifests/"+digest, accept(r))
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		regError(w, failStatus(resp, err), "MANIFEST_UNKNOWN", upstreamError(resp, err))
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifest+1))
	sum := sha256.Sum256(body)
	if err != nil || len(body) > maxManifest || "sha256:"+hex.EncodeToString(sum[:]) != digest {
		regError(w, http.StatusBadGateway, "MANIFEST_INVALID", "Docker Hub sent a manifest that does not match its digest")
		return
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt != "" {
		if err := s.store.Put(digest, mt, body); err != nil && !errors.Is(err, ErrFull) {
			s.log.Warn("image cache: manifest not kept", "repository", logSafe(name), "digest", logSafe(digest), "error", err)
		}
	}
	w.Header().Set("Content-Type", mt)
	w.Header().Set("Docker-Content-Digest", digest)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

// blob serves a layer or config. One it does not hold it fetches from Docker Hub and passes
// on while keeping it, when there is room and no other job is fetching it already. A daemon
// that goes away midway does not stop the download into the cache.
func (s *Server) blob(w http.ResponseWriter, r *http.Request, name, digest string) {
	if f, _, ok := s.store.Get(digest, r.Method == http.MethodGet); ok {
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Docker-Content-Digest", digest)
		http.ServeContent(w, r, "", time.Time{}, f)
		return
	}
	ctx := r.Context()
	keep := r.Method == http.MethodGet && r.Header.Get("Range") == "" && s.claim(digest)
	var progress func()
	if keep {
		defer s.release(digest)
		// The download goes on for the cache when the daemon leaves, until it stalls.
		var stop context.CancelFunc
		ctx, progress, stop = idleContext(context.WithoutCancel(ctx), stallTimeout)
		defer stop()
	}
	method := r.Method
	resp, err := s.upstreamDo(ctx, method, name, "/blobs/"+digest, "", r.Header.Get("Range"))
	if err != nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent) {
		if resp != nil {
			resp.Body.Close()
		}
		regError(w, failStatus(resp, err), "BLOB_UNKNOWN", upstreamError(resp, err))
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", digest)
	w.WriteHeader(resp.StatusCode)
	if method == http.MethodHead {
		return
	}
	var cw *Writer
	if keep && resp.StatusCode == http.StatusOK {
		if cw, err = s.store.Begin(resp.ContentLength); err != nil {
			cw = nil
			if !errors.Is(err, ErrFull) && !errors.Is(err, ErrSize) {
				s.log.Warn("image cache: layer not kept", "digest", logSafe(digest), "error", err)
			}
		}
	}
	var body io.Reader = resp.Body
	if progress != nil {
		body = &progressReader{r: resp.Body, progress: progress}
	}
	if cw == nil {
		_, _ = io.Copy(w, body)
		return
	}
	_, err = io.Copy(io.MultiWriter(cw, &lenient{w: w}), body)
	if err != nil {
		cw.Abort()
		s.log.Warn("image cache: download of a layer broke off", "digest", logSafe(digest), "error", err)
		return
	}
	if err := cw.Commit(digest, ""); err != nil {
		s.log.Warn("image cache: layer not kept", "digest", logSafe(digest), "error", err)
	}
}

// stallTimeout ends a download into the cache that gets no data for that long.
var stallTimeout = 2 * time.Minute

// idleContext is a context that ends when progress is not called for idle.
func idleContext(parent context.Context, idle time.Duration) (context.Context, func(), context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	t := time.AfterFunc(idle, cancel)
	return ctx, func() { t.Reset(idle) }, func() { t.Stop(); cancel() }
}

// progressReader calls progress whenever data arrives.
type progressReader struct {
	r        io.Reader
	progress func()
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.progress()
	}
	return n, err
}

// lenient writes to the daemon until it goes away, then drops the rest, so the download into
// the cache goes on.
type lenient struct {
	w    io.Writer
	gone bool
}

func (l *lenient) Write(p []byte) (int, error) {
	if !l.gone {
		if _, err := l.w.Write(p); err != nil {
			l.gone = true
		}
	}
	return len(p), nil
}

func (s *Server) claim(digest string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight[digest] {
		return false
	}
	s.inflight[digest] = true
	return true
}

func (s *Server) release(digest string) {
	s.mu.Lock()
	delete(s.inflight, digest)
	s.mu.Unlock()
}

// errNotPublic is a repository Docker Hub gives no anonymous token for: private, or not there.
var errNotPublic = errors.New("not a public repository on Docker Hub")

// failStatus is what the mirror answers when Docker Hub did not give what was asked: 404 for
// what is not there or not public (the daemon then asks Docker Hub itself), 502 when Docker
// Hub failed or limits the node's pulls.
func failStatus(resp *http.Response, err error) int {
	if errors.Is(err, errNotPublic) {
		return http.StatusNotFound
	}
	if err != nil || resp == nil || resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		return http.StatusBadGateway
	}
	return http.StatusNotFound
}

// logSafe keeps a value from a request on one line of the log. The names, tags and digests
// are checked against their patterns before, so this changes nothing but makes it plain.
func logSafe(v string) string {
	return strings.ReplaceAll(strings.ReplaceAll(v, "\n", ""), "\r", "")
}

func upstreamError(resp *http.Response, err error) string {
	if errors.Is(err, errNotPublic) {
		return err.Error()
	}
	if err != nil {
		return "Docker Hub: " + err.Error()
	}
	if resp == nil {
		return "Docker Hub: no answer"
	}
	return "Docker Hub answered " + resp.Status
}

// upstreamDo asks Docker Hub for a path of repository name, with the anonymous token of that
// repository; it gets one when Docker Hub asks for it. Redirects (layers come from a CDN) are
// followed without the token.
func (s *Server) upstreamDo(ctx context.Context, method, name, path, accept string, rng ...string) (*http.Response, error) {
	u := s.upstream.JoinPath("v2", name) // path comes from validated parts only
	u.Path += path
	try := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
		if err != nil {
			return nil, err
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if len(rng) > 0 && rng[0] != "" {
			req.Header.Set("Range", rng[0])
		}
		if t := s.token(name); t != "" {
			req.Header.Set("Authorization", "Bearer "+t)
		}
		return s.client.Do(req)
	}
	resp, err := try()
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		s.noteLimit(resp)
		return resp, err
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	resp.Body.Close()
	if err := s.signIn(ctx, name, challenge); err != nil {
		return nil, err
	}
	resp, err = try()
	s.noteLimit(resp)
	return resp, err
}

// noteLimit logs Docker Hub's pull limit once it runs low.
func (s *Server) noteLimit(resp *http.Response) {
	if resp == nil {
		return
	}
	left := resp.Header.Get("RateLimit-Remaining")
	if resp.StatusCode != http.StatusTooManyRequests && (left == "" || !strings.HasPrefix(left, "0;")) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limited != left {
		s.limited = left
		s.log.Warn("image cache: Docker Hub's pull limit for this node is used up; cached images still come from the node", "remaining", left, "limit", resp.Header.Get("RateLimit-Limit"))
	}
}

func (s *Server) token(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tokens[name]
	if time.Now().After(t.expires) {
		return ""
	}
	return t.value
}

// signIn gets an anonymous pull token for name from the realm of Docker Hub's challenge.
func (s *Server) signIn(ctx context.Context, name, challenge string) error {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return fmt.Errorf("sign-in %q asked by Docker Hub is not supported", scheme)
	}
	p := map[string]string{}
	for _, kv := range splitParams(params) {
		k, v, _ := strings.Cut(kv, "=")
		p[strings.ToLower(strings.TrimSpace(k))] = strings.Trim(strings.TrimSpace(v), `"`)
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Scheme != "https" && s.upstream.Scheme == "https" {
		return fmt.Errorf("sign-in of Docker Hub %q is not https", p["realm"])
	}
	q := realm.Query()
	if p["service"] != "" {
		q.Set("service", p["service"])
	}
	// Only pull, only this repository, whatever the challenge asks.
	q.Set("scope", "repository:"+name+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		return errNotPublic
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sign-in of Docker Hub answered %s", resp.Status)
	}
	var t struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&t); err != nil {
		return err
	}
	v := t.Token
	if v == "" {
		v = t.AccessToken
	}
	if t.ExpiresIn < 60 {
		t.ExpiresIn = 60
	}
	s.mu.Lock()
	for n, old := range s.tokens {
		if time.Now().After(old.expires) {
			delete(s.tokens, n)
		}
	}
	s.tokens[name] = token{value: v, expires: time.Now().Add(time.Duration(t.ExpiresIn-30) * time.Second)}
	s.mu.Unlock()
	return nil
}

// splitParams splits the parameters of a challenge at the commas outside quotes.
func splitParams(s string) []string {
	var out []string
	quoted, start := false, 0
	for i, c := range s {
		switch {
		case c == '"':
			quoted = !quoted
		case c == ',' && !quoted:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
