package actionscache

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Upstream is GitHub's results service, which gets every request that is not about the cache
// (artifacts, for example).
const Upstream = "https://results-receiver.actions.githubusercontent.com/"

// twirpPrefix is the path of the cache service's methods.
const twirpPrefix = "/twirp/github.actions.results.api.v1.CacheService/"

// downloadValid is how long a download address works.
const downloadValid = time.Hour

// Server answers the runners of a node.
type Server struct {
	Store *Store
	// Verify checks a job's runtime token.
	Verify func(ctx context.Context, token string) (Principal, error)
	// Base is the address the runners reach this server at, e.g. http://arsch-cache:8096.
	Base string
	Log  *slog.Logger

	secret []byte
	proxy  http.Handler
}

// NewServer serves store at base; requests that are not about the cache go to upstream
// (nil = none, for tests). The secret that signs upload and download addresses is kept in
// the store's directory, so they survive a restart of the scheduler.
func NewServer(store *Store, verify func(context.Context, string) (Principal, error), base string, upstream *url.URL, log *slog.Logger) (*Server, error) {
	secret, err := loadSecret(filepath.Join(store.dir, "secret"))
	if err != nil {
		return nil, err
	}
	s := &Server{Store: store, Verify: verify, Base: strings.TrimSuffix(base, "/"), Log: log, secret: secret}
	if upstream != nil {
		rp := &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				r.SetURL(upstream)
				r.Out.Host = upstream.Host
			},
			ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		}
		s.proxy = rp
	}
	return s, nil
}

func loadSecret(name string) ([]byte, error) {
	raw, err := os.ReadFile(name)
	if err == nil && len(raw) == 32 {
		return raw, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	raw = make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	return raw, os.WriteFile(name, raw, 0o600)
}

func (s *Server) sign(parts ...string) string {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(strings.Join(parts, "\x00")))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Server) signed(sig string, parts ...string) bool {
	return hmac.Equal([]byte(sig), []byte(s.sign(parts...)))
}

// ServeHTTP routes the cache service, the uploads and downloads, and passes the rest on.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch p := r.URL.Path; {
	case strings.HasPrefix(p, twirpPrefix):
		s.twirp(w, r, strings.TrimPrefix(p, twirpPrefix))
	case strings.HasPrefix(p, "/upload/"):
		s.upload(w, r, strings.TrimPrefix(p, "/upload/"))
	case strings.HasPrefix(p, "/download/"):
		s.download(w, r, strings.TrimPrefix(p, "/download/"))
	case p == "/health":
		w.WriteHeader(http.StatusNoContent)
	case s.proxy != nil && strings.HasPrefix(p, "/twirp/"):
		// Artifacts and the rest of the results service stay with GitHub.
		s.proxy.ServeHTTP(w, r)
	default:
		http.NotFound(w, r)
	}
}

// twirpError answers in the Twirp format the clients read.
func twirpError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "msg": msg})
}

// request is the union of the cache service's requests. The clients send the protobuf field
// names (key, restore_keys, size_bytes) or their JSON names (restoreKeys, sizeBytes); int64
// travels as a string.
type request struct {
	Key         string
	Version     string
	RestoreKeys []string
	SizeBytes   int64
}

func readRequest(r io.Reader) (request, error) {
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&raw); err != nil {
		return request{}, err
	}
	var q request
	for k, v := range raw {
		var err error
		switch strings.ToLower(strings.ReplaceAll(k, "_", "")) {
		case "key":
			err = json.Unmarshal(v, &q.Key)
		case "version":
			err = json.Unmarshal(v, &q.Version)
		case "restorekeys":
			err = json.Unmarshal(v, &q.RestoreKeys)
		case "sizebytes":
			var s json.Number
			if err = json.Unmarshal(v, &s); err != nil {
				var str string
				if err = json.Unmarshal(v, &str); err == nil {
					s = json.Number(str)
				}
			}
			if err == nil {
				q.SizeBytes, err = s.Int64()
			}
		}
		if err != nil {
			return request{}, fmt.Errorf("%s: %w", k, err)
		}
	}
	if q.Key == "" || q.Version == "" || len(q.Key) > 512 || len(q.Version) > 512 || len(q.RestoreKeys) > 10 || q.SizeBytes < 0 {
		return request{}, errors.New("key and version are required")
	}
	return q, nil
}

func (s *Server) twirp(w http.ResponseWriter, r *http.Request, method string) {
	if r.Method != http.MethodPost {
		twirpError(w, http.StatusMethodNotAllowed, "bad_route", "POST only")
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		twirpError(w, http.StatusUnauthorized, "unauthenticated", "the job's runtime token is missing")
		return
	}
	p, err := s.Verify(r.Context(), token)
	if err != nil {
		if errors.Is(err, ErrKeys) {
			s.Log.Warn("actions cache: GitHub's token keys are unavailable", "error", err)
			twirpError(w, http.StatusServiceUnavailable, "unavailable", "cannot check the token now")
			return
		}
		twirpError(w, http.StatusUnauthorized, "unauthenticated", "the runtime token is not valid")
		return
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		twirpError(w, http.StatusUnsupportedMediaType, "bad_route", "JSON only")
		return
	}
	q, err := readRequest(r.Body)
	if err != nil {
		twirpError(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	var resp any
	switch method {
	case "CreateCacheEntry":
		id, err := s.Store.Reserve(p, q.Key, q.Version)
		if err != nil {
			s.storeError(w, err)
			return
		}
		resp = map[string]any{"ok": true, "signed_upload_url": s.uploadURL(id)}
	case "FinalizeCacheEntryUpload":
		e, err := s.Store.Finalize(p, q.Key, q.Version, q.SizeBytes)
		if err != nil {
			s.storeError(w, err)
			return
		}
		s.Log.Debug("actions cache saved", "repo", e.Repo, "scope", e.Scope, "key", e.Key, "bytes", e.Size)
		resp = map[string]any{"ok": true, "entry_id": strconv.FormatInt(e.ID, 10)}
	case "GetCacheEntryDownloadURL":
		e, ok := s.Store.Lookup(p, q.Key, q.RestoreKeys, q.Version)
		if !ok {
			resp = map[string]any{"ok": false}
			break
		}
		resp = map[string]any{"ok": true, "signed_download_url": s.downloadURL(e.ID), "matched_key": e.Key}
	default:
		twirpError(w, http.StatusNotFound, "bad_route", "no such method")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) storeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrExists):
		twirpError(w, http.StatusConflict, "already_exists", err.Error())
	case errors.Is(err, ErrScope):
		twirpError(w, http.StatusForbidden, "permission_denied", err.Error())
	case errors.Is(err, ErrNotFound):
		twirpError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrState):
		twirpError(w, http.StatusBadRequest, "failed_precondition", err.Error())
	case errors.Is(err, ErrFull):
		twirpError(w, http.StatusInsufficientStorage, "resource_exhausted", err.Error())
	default:
		s.Log.Warn("actions cache", "error", err)
		twirpError(w, http.StatusInternalServerError, "internal", "the node's cache failed")
	}
}

func (s *Server) uploadURL(id int64) string {
	ids := strconv.FormatInt(id, 10)
	return s.Base + "/upload/" + ids + "?sig=" + s.sign("upload", ids)
}

func (s *Server) downloadURL(id int64) string {
	ids := strconv.FormatInt(id, 10)
	exp := strconv.FormatInt(s.Store.Now().Add(downloadValid).Unix(), 10)
	return s.Base + "/download/" + ids + "?exp=" + exp + "&sig=" + s.sign("download", ids, exp)
}

// blobError answers the Azure blob calls of the clients.
func blobError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("x-ms-error-code", code)
	http.Error(w, code, status)
}

// maxBlock is the largest block or single upload taken (Azure takes 4000 MiB per block).
const maxBlock = 4000 << 20

// upload takes the Azure blob calls an upload consists of: the whole archive in one PUT, or
// blocks (comp=block) and then their list (comp=blocklist).
func (s *Server) upload(w http.ResponseWriter, r *http.Request, ids string) {
	q := r.URL.Query()
	if !s.signed(q.Get("sig"), "upload", ids) {
		blobError(w, http.StatusForbidden, "AuthenticationFailed")
		return
	}
	id, err := strconv.ParseInt(ids, 10, 64)
	if err != nil || r.Method != http.MethodPut {
		blobError(w, http.StatusBadRequest, "InvalidUri")
		return
	}
	switch q.Get("comp") {
	case "", "block":
		block := ""
		if q.Get("comp") == "block" {
			block = q.Get("blockid")
			if block == "" {
				blobError(w, http.StatusBadRequest, "InvalidQueryParameterValue")
				return
			}
		}
		if r.ContentLength < 0 || r.ContentLength > maxBlock {
			blobError(w, http.StatusLengthRequired, "MissingContentLengthHeader")
			return
		}
		err = s.Store.WriteBlock(id, block, r.Body, r.ContentLength)
	case "blocklist":
		var list struct {
			IDs []struct {
				ID string `xml:",chardata"`
			} `xml:",any"`
		}
		if err := xml.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&list); err != nil {
			blobError(w, http.StatusBadRequest, "InvalidXmlDocument")
			return
		}
		ids := make([]string, len(list.IDs))
		for i, b := range list.IDs {
			ids[i] = strings.TrimSpace(b.ID)
		}
		err = s.Store.Commit(id, ids)
	default:
		blobError(w, http.StatusBadRequest, "InvalidQueryParameterValue")
		return
	}
	switch {
	case err == nil:
	case errors.Is(err, ErrFull):
		blobError(w, http.StatusInsufficientStorage, "InsufficientStorage")
		return
	case errors.Is(err, ErrNotFound):
		blobError(w, http.StatusNotFound, "BlobNotFound")
		return
	case errors.Is(err, ErrState):
		blobError(w, http.StatusBadRequest, "InvalidBlockList")
		return
	default:
		s.Log.Warn("actions cache upload", "error", err)
		blobError(w, http.StatusInternalServerError, "InternalError")
		return
	}
	h := w.Header()
	h.Set("x-ms-request-id", strconv.FormatInt(newID(), 36))
	h.Set("x-ms-version", "2025-01-05")
	h.Set("x-ms-request-server-encrypted", "false")
	h.Set("ETag", `"0x`+strconv.FormatInt(id, 16)+`"`)
	h.Set("Last-Modified", s.Store.Now().UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusCreated)
}

// download serves an archive, in ranges when asked (Range or Azure's x-ms-range).
func (s *Server) download(w http.ResponseWriter, r *http.Request, ids string) {
	q := r.URL.Query()
	exp := q.Get("exp")
	if !s.signed(q.Get("sig"), "download", ids, exp) {
		blobError(w, http.StatusForbidden, "AuthenticationFailed")
		return
	}
	if t, err := strconv.ParseInt(exp, 10, 64); err != nil || s.Store.Now().Unix() > t {
		blobError(w, http.StatusForbidden, "AuthenticationFailed")
		return
	}
	id, err := strconv.ParseInt(ids, 10, 64)
	if err != nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		blobError(w, http.StatusBadRequest, "InvalidUri")
		return
	}
	a, e, err := s.Store.Open(id)
	if err != nil {
		blobError(w, http.StatusNotFound, "BlobNotFound")
		return
	}
	defer a.Close()
	if xr := r.Header.Get("x-ms-range"); xr != "" && r.Header.Get("Range") == "" {
		r.Header.Set("Range", xr)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("x-ms-blob-type", "BlockBlob")
	w.Header().Set("ETag", `"0x`+strconv.FormatInt(id, 16)+`"`)
	http.ServeContent(w, r, "", e.Created, io.NewSectionReader(a, 0, a.Size()))
}
