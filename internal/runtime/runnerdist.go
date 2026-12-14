package runtime

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RunnerDist keeps the official runner (github.com/actions/runner) for process classes: it
// downloads a release once, checks its SHA-256 and unpacks it into Dir/<version>, from where
// every job gets a fresh copy. Only versions asked for in the last KeepFor stay on the disk.
type RunnerDist struct {
	// Dir holds one directory per version.
	Dir string
	// Platform is the part of the release file name, such as win-x64 or win-arm64.
	Platform string
	// API is GitHub's REST API (https://api.github.com); tests point it elsewhere.
	API  string
	HTTP *http.Client
	// LatestEvery is how often "latest" is looked up again (default six hours): GitHub refuses
	// runners that fall too far behind.
	LatestEvery time.Duration
	// KeepFor is how long a version nobody asked for stays (default a day).
	KeepFor time.Duration
	now     func() time.Time

	mu      sync.Mutex
	latest  release
	checked time.Time
}

// release is what RunnerDist needs of a GitHub release.
type release struct {
	Version string
	URL     string
	SHA256  string
}

// readyMarker marks a version that is unpacked completely; its time says when it was last used.
const readyMarker = ".arsch-ready"

func (d *RunnerDist) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

// Ensure returns the directory of the runner of version ("latest" or x.y.z), downloading it
// first if needed, and the version it is.
func (d *RunnerDist) Ensure(ctx context.Context, version string) (dir, ver string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	rel, err := d.resolve(ctx, version)
	if err != nil {
		switch {
		case version != "latest":
			return "", "", err
		case d.latest.Version != "":
			// GitHub cannot be asked right now: the version known so far still serves.
			rel = d.latest
		default:
			// Nor was it since the node started: the newest version on the disk serves.
			if rel.Version = d.newestReady(); rel.Version == "" {
				return "", "", err
			}
		}
	}
	dir = filepath.Join(d.Dir, rel.Version)
	marker := filepath.Join(dir, readyMarker)
	if _, err := os.Stat(marker); err != nil {
		if err := d.install(ctx, rel, dir); err != nil {
			return "", "", fmt.Errorf("runner %s: %w", rel.Version, err)
		}
	}
	now := d.clock()
	_ = os.Chtimes(marker, now, now)
	d.prune(rel.Version)
	return dir, rel.Version, nil
}

// newestReady is the highest version unpacked completely under Dir, or "".
func (d *RunnerDist) newestReady() string {
	entries, _ := os.ReadDir(d.Dir)
	best := ""
	for _, e := range entries {
		v := e.Name()
		if !runnerVersion.MatchString(v) {
			continue
		}
		if _, err := os.Stat(filepath.Join(d.Dir, v, readyMarker)); err == nil && (best == "" || newerVersion(v, best)) {
			best = v
		}
	}
	return best
}

var runnerVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// newerVersion says whether x.y.z a is higher than b.
func newerVersion(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range 3 {
		na, _ := strconv.Atoi(pa[i])
		nb, _ := strconv.Atoi(pb[i])
		if na != nb {
			return na > nb
		}
	}
	return false
}

func (d *RunnerDist) resolve(ctx context.Context, version string) (release, error) {
	if version != "latest" {
		if _, err := os.Stat(filepath.Join(d.Dir, version, readyMarker)); err == nil {
			return release{Version: version}, nil
		}
		return d.fetch(ctx, "/repos/actions/runner/releases/tags/v"+version)
	}
	every := d.LatestEvery
	if every <= 0 {
		every = 6 * time.Hour
	}
	if d.latest.Version != "" && d.clock().Sub(d.checked) < every {
		return d.latest, nil
	}
	rel, err := d.fetch(ctx, "/repos/actions/runner/releases/latest")
	if err != nil {
		return release{}, err
	}
	d.latest, d.checked = rel, d.clock()
	return rel, nil
}

// fetch reads a release from GitHub without a token: the runner's repository is public.
func (d *RunnerDist) fetch(ctx context.Context, path string) (release, error) {
	api := d.API
	if api == "" {
		api = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+path, nil)
	if err != nil {
		return release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := d.client().Do(req)
	if err != nil {
		return release{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return release{}, fmt.Errorf("GitHub %s: %s", path, resp.Status)
	}
	var doc releaseDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&doc); err != nil {
		return release{}, fmt.Errorf("GitHub %s: %w", path, err)
	}
	return doc.pick(d.Platform)
}

func (d *RunnerDist) client() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute}
}

// releaseDoc is the part of GitHub's release JSON that matters here.
type releaseDoc struct {
	TagName string `json:"tag_name"`
	Body    string `json:"body"`
	Assets  []struct {
		Name        string `json:"name"`
		DownloadURL string `json:"browser_download_url"`
		Digest      string `json:"digest"`
	} `json:"assets"`
}

var versionTag = regexp.MustCompile(`^v([0-9]+\.[0-9]+\.[0-9]+)$`)

// pick finds the runner of the platform in a release and its SHA-256: from the asset's digest
// or, for older releases, from the checksums in the release notes.
func (doc releaseDoc) pick(platform string) (release, error) {
	m := versionTag.FindStringSubmatch(doc.TagName)
	if m == nil {
		return release{}, fmt.Errorf("unexpected runner release tag %q", doc.TagName)
	}
	rel := release{Version: m[1]}
	name := "actions-runner-" + platform + "-" + rel.Version + ".zip"
	for _, a := range doc.Assets {
		if a.Name != name {
			continue
		}
		rel.URL = a.DownloadURL
		if h, ok := strings.CutPrefix(a.Digest, "sha256:"); ok {
			rel.SHA256 = strings.ToLower(h)
		}
	}
	if rel.URL == "" {
		return release{}, fmt.Errorf("runner %s has no %s", rel.Version, name)
	}
	if rel.SHA256 == "" {
		rel.SHA256 = notesSHA(doc.Body, platform, name)
	}
	if len(rel.SHA256) != 64 {
		return release{}, fmt.Errorf("runner %s: no SHA-256 of %s", rel.Version, name)
	}
	return rel, nil
}

var sha256Hex = regexp.MustCompile(`[0-9a-fA-F]{64}`)

// notesSHA finds the checksum of a file in the release notes, which carry it between
// <!-- BEGIN SHA <platform> --> markers and in a line "<file> <sha>".
func notesSHA(body, platform, name string) string {
	if _, rest, ok := strings.Cut(body, "<!-- BEGIN SHA "+platform+" -->"); ok {
		if h, _, ok := strings.Cut(rest, "<!-- END SHA "+platform+" -->"); ok && sha256Hex.MatchString(strings.TrimSpace(h)) {
			return strings.ToLower(strings.TrimSpace(h))
		}
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, name) {
			if h := sha256Hex.FindString(line); h != "" {
				return strings.ToLower(h)
			}
		}
	}
	return ""
}

// install downloads, checks and unpacks a release into dir.
func (d *RunnerDist) install(ctx context.Context, rel release, dir string) error {
	if rel.URL == "" {
		return errors.New("not on this node and not found at GitHub")
	}
	if err := os.MkdirAll(d.Dir, 0o755); err != nil {
		return err
	}
	zipFile, err := os.CreateTemp(d.Dir, "download-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(zipFile.Name())
	defer zipFile.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rel.URL, nil)
	if err != nil {
		return err
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", rel.URL, resp.Status)
	}
	sum := sha256.New()
	// The runner is some 200 MB; 1 GB bounds a download that never ends.
	if _, err := io.Copy(io.MultiWriter(zipFile, sum), io.LimitReader(resp.Body, 1<<30)); err != nil {
		return fmt.Errorf("download %s: %w", rel.URL, err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != rel.SHA256 {
		return fmt.Errorf("download %s: SHA-256 %s, release says %s", rel.URL, got, rel.SHA256)
	}
	part := dir + ".part"
	_ = os.RemoveAll(part)
	if err := unzip(zipFile.Name(), part); err != nil {
		_ = os.RemoveAll(part)
		return err
	}
	if err := os.WriteFile(filepath.Join(part, readyMarker), nil, 0o644); err != nil {
		return err
	}
	_ = os.RemoveAll(dir)
	return os.Rename(part, dir)
}

// unzip unpacks an archive into dir, refusing entries that would land outside it.
func unzip(file, dir string) error {
	r, err := zip.OpenReader(file)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		target := filepath.Join(dir, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(target, filepath.Clean(dir)+string(filepath.Separator)) {
			return fmt.Errorf("unzip: %q leaves the directory", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := unzipFile(f, target); err != nil {
			return err
		}
	}
	return nil
}

func unzipFile(f *zip.File, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// prune removes versions other than keep that nobody asked for within KeepFor, and what a
// download cut off left behind.
func (d *RunnerDist) prune(keep string) {
	keepFor := d.KeepFor
	if keepFor <= 0 {
		keepFor = 24 * time.Hour
	}
	entries, err := os.ReadDir(d.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if name == keep {
			continue
		}
		path := filepath.Join(d.Dir, name)
		if strings.HasSuffix(name, ".part") || strings.HasPrefix(name, "download-") {
			if info, err := e.Info(); err == nil && d.clock().Sub(info.ModTime()) > time.Hour {
				_ = os.RemoveAll(path)
			}
			continue
		}
		info, err := os.Stat(filepath.Join(path, readyMarker))
		if err != nil || d.clock().Sub(info.ModTime()) > keepFor {
			_ = os.RemoveAll(path)
		}
	}
}
