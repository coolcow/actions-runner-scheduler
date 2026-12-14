package override

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// Source is the override file in a GitHub repository, on its own branch so that changing it
// triggers no CI. Use it through a pointer.
type Source struct {
	Repo   string // owner/repo
	Branch string
	Path   string
	Token  string
	// TokenFunc, when set and Token is empty, gives the token for each request (a GitHub App's
	// installation token, which expires).
	TokenFunc func(context.Context) (string, error)
	// API is the GitHub API base URL (default https://api.github.com).
	API    string
	Client *http.Client
	// seen: GitHub showed the repository to this token at least once, so a missing file means
	// "no file yet" and not "wrong repository".
	seen atomic.Bool
}

// ErrConflict: the file changed between reading and writing it.
var ErrConflict = errors.New("someone changed the overrides at the same time, try again")

// ErrNoRepository: GitHub does not show the repository to this token. It answers the same for a
// repository that does not exist and for a private one the token may not read.
var ErrNoRepository = errors.New("repository not found: check its name and that the token may read it")

func (s *Source) api() string {
	if s.API != "" {
		return s.API
	}
	return "https://api.github.com"
}

func (s *Source) do(ctx context.Context, method, path string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.api()+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	token := s.Token
	if token == "" && s.TokenFunc != nil {
		if token, err = s.TokenFunc(ctx); err != nil {
			return 0, err
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	c := s.Client
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d %s", method, path, resp.StatusCode, e.Message)
	}
	if out != nil {
		return resp.StatusCode, json.Unmarshal(raw, out)
	}
	return resp.StatusCode, nil
}

func (s *Source) contentsPath() string {
	return "/repos/" + s.Repo + "/contents/" + s.Path
}

// Get reads the file and its blob SHA; a missing branch or file is an empty file. A repository
// GitHub does not show to the token is an error (ErrNoRepository): without this check a typo in
// the name, or a token without access, would look like "no overrides" for good.
func (s *Source) Get(ctx context.Context) ([]byte, string, error) {
	var c struct {
		Content string `json:"content"`
		SHA     string `json:"sha"`
	}
	code, err := s.do(ctx, http.MethodGet, s.contentsPath()+"?ref="+url.QueryEscape(s.Branch), nil, &c)
	if code == http.StatusNotFound {
		if s.seen.Load() {
			return nil, "", nil
		}
		switch code, err := s.do(ctx, http.MethodGet, "/repos/"+s.Repo, nil, nil); {
		case code == http.StatusNotFound:
			return nil, "", fmt.Errorf("%s: %w", s.Repo, ErrNoRepository)
		case err != nil:
			return nil, "", err
		}
		s.seen.Store(true)
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	s.seen.Store(true)
	raw, err := base64.StdEncoding.DecodeString(c.Content)
	return raw, c.SHA, err
}

// Put writes the file; sha is the SHA from Get ("" for a new file), so a concurrent change fails
// instead of being overwritten. The branch is created from the default branch when missing.
func (s *Source) Put(ctx context.Context, raw []byte, sha, message string) error {
	if err := s.ensureBranch(ctx); err != nil {
		return err
	}
	body := map[string]string{"message": message, "content": base64.StdEncoding.EncodeToString(raw), "branch": s.Branch}
	if sha != "" {
		body["sha"] = sha
	}
	code, err := s.do(ctx, http.MethodPut, s.contentsPath(), body, nil)
	if code == http.StatusConflict || code == http.StatusUnprocessableEntity {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return err
}

func (s *Source) ensureBranch(ctx context.Context) error {
	code, err := s.do(ctx, http.MethodGet, "/repos/"+s.Repo+"/git/ref/heads/"+s.Branch, nil, nil)
	if err == nil {
		return nil
	}
	if code != http.StatusNotFound {
		return err
	}
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if _, err := s.do(ctx, http.MethodGet, "/repos/"+s.Repo, nil, &repo); err != nil {
		return err
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if _, err := s.do(ctx, http.MethodGet, "/repos/"+s.Repo+"/git/ref/heads/"+repo.DefaultBranch, nil, &ref); err != nil {
		return err
	}
	_, err = s.do(ctx, http.MethodPost, "/repos/"+s.Repo+"/git/refs",
		map[string]string{"ref": "refs/heads/" + s.Branch, "sha": ref.Object.SHA}, nil)
	return err
}

// Reader reads an override file: at GitHub (Source) or at the coordinator (Coordinator).
type Reader interface {
	Get(ctx context.Context) (content []byte, version string, err error)
	String() string
}

func (s *Source) String() string {
	return "the repository " + s.Repo + ", branch " + s.Branch + ", file " + s.Path
}

// Watch reads the file every interval and hands each successfully read file to apply. A failed
// read keeps the last file (its overrides still end on time) and is logged once until it works.
// A source that keeps no overrides (ErrNotKept) means none. interval gives the time until the
// next read; wake, when not nil, asks for a read at once (the coordinator said they changed).
func Watch(ctx context.Context, src Reader, interval func() time.Duration, wake <-chan struct{}, apply func(File), log *slog.Logger) {
	failing, invalid, first, notKept := false, "", true, false
	for {
		raw, _, err := src.Get(ctx)
		if errors.Is(err, ErrNotKept) {
			if !notKept {
				log.Info("no overrides: the overview keeps none")
			}
			notKept, failing, first = true, false, true
			apply(File{})
		} else {
			notKept = false
			var f File
			if err == nil {
				f, err = Parse(raw)
			}
			switch {
			case err != nil && !errors.Is(err, context.Canceled):
				if !failing {
					log.Warn("reading the overrides failed, keeping the last ones", "error", err)
				}
				failing = true
			case err == nil:
				if failing {
					log.Info("reading the overrides works again")
				}
				failing = false
				if first {
					log.Info("reading the overrides works", "from", src.String(), "entries", len(f.Overrides))
					first = false
				}
				if got := strings.Join(f.Invalid, ", "); got != invalid && got != "" {
					log.Warn("override file has invalid entries, they are ignored", "entries", got)
					invalid = got
				}
				apply(f)
			}
		}
		t := time.NewTimer(interval())
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// Every is a fixed interval for Watch.
func Every(d time.Duration) func() time.Duration { return func() time.Duration { return d } }
