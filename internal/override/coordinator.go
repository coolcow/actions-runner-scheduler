package override

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// HostPath is where a node reads the overrides the coordinator keeps, with its report token,
// at the overview that takes its reports.
const HostPath = "/api/host/overrides"

// ErrNotKept: the overview keeps no overrides (no coordinator, or the overrides live in a
// repository at GitHub). For the node that means none.
var ErrNotKept = errors.New("the overview keeps no overrides")

// NotKeptCode is the error code with which the overview says so (HTTP 404). Any other answer
// that is not the file, such as a 404 of a proxy, keeps the last overrides.
const NotKeptCode = "not_kept"

// Coordinator is the override file the coordinator keeps, as a node reads it through its
// overview. Use it through a pointer.
type Coordinator struct {
	URL   string // the overview's HostPath
	Token string // the node's report token
	// Client defaults to one with a 15-second timeout.
	Client *http.Client
	mu     sync.Mutex
	etag   string
	last   []byte
}

// Version is the version of the file last read (the coordinator's ETag without quotes), ""
// before the first read.
func (c *Coordinator) Version() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Trim(c.etag, `"`)
}

// Get reads the file; the version is unused. An overview that says it keeps no overrides
// answers ErrNotKept.
func (c *Coordinator) Get(ctx context.Context) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	c.mu.Lock()
	if c.etag != "" {
		req.Header.Set("If-None-Match", c.etag)
	}
	c.mu.Unlock()
	cl := c.Client
	if cl == nil {
		cl = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch {
	case err != nil:
		return nil, "", err
	case resp.StatusCode == http.StatusNotModified:
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.last == nil {
			return nil, "", fmt.Errorf("GET %s: HTTP 304 without an earlier answer", c.URL)
		}
		return c.last, "", nil
	case resp.StatusCode == http.StatusNotFound && bytes.Contains(raw, []byte(`"`+NotKeptCode+`"`)):
		c.mu.Lock()
		c.etag, c.last = "", nil
		c.mu.Unlock()
		return nil, "", ErrNotKept
	case resp.StatusCode != http.StatusOK:
		return nil, "", fmt.Errorf("GET %s: HTTP %d", c.URL, resp.StatusCode)
	}
	c.mu.Lock()
	c.etag, c.last = resp.Header.Get("ETag"), raw
	c.mu.Unlock()
	return raw, "", nil
}

func (c *Coordinator) String() string { return "the coordinator at " + c.URL }
