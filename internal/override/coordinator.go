package override

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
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
}

// Get reads the file; the version is unused. An overview that says it keeps no overrides
// answers ErrNotKept.
func (c *Coordinator) Get(ctx context.Context) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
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
	case resp.StatusCode == http.StatusNotFound && bytes.Contains(raw, []byte(`"`+NotKeptCode+`"`)):
		return nil, "", ErrNotKept
	case resp.StatusCode != http.StatusOK:
		return nil, "", fmt.Errorf("GET %s: HTTP %d", c.URL, resp.StatusCode)
	}
	return raw, "", nil
}

func (c *Coordinator) String() string { return "the coordinator at " + c.URL }
