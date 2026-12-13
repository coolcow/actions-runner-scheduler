package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// api is a client of the overview's REST API (docs/api.md of the project, or
// GET /api/v1/openapi.json on any overview). It holds no token: every call is made with the
// token of whoever asks, so the overview knows each caller by name, applies the caller's level
// and request rate, and logs changes with the caller's name.
type api struct {
	// base is the overview's URL without /api/v1, for example https://runners.example.org.
	base   string
	client *http.Client
	log    *slog.Logger
}

// maxAnswer bounds what the client reads of one answer.
const maxAnswer = 8 << 20

// newAPI checks the overview's URL.
func newAPI(base string, log *slog.Logger) (*api, error) {
	u, err := url.Parse(base)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		return nil, errors.New("the URL of the overview must look like https://runners.example.org")
	case u.User != nil:
		// And it is not repeated here: this message goes to a log.
		return nil, errors.New("the URL of the overview must not carry a user or a password; the API token is all a call needs")
	case u.RawQuery != "" || u.Fragment != "":
		return nil, errors.New("the URL of the overview must not carry a query or a fragment")
	}
	return &api{
		base: strings.TrimSuffix(strings.TrimSuffix(base, "/"), "/api/v1"),
		log:  log,
		client: &http.Client{
			Timeout: 20 * time.Second,
			// An API answers; it does not send its clients elsewhere. A redirect here is
			// usually a login page in front of the overview, and the token must not follow it.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// errUnreachable stands for every failure to get an answer at all.
var errUnreachable = errors.New("the overview is not reachable; the log of this MCP server says why")

// apiError is an answer of the API that is not a success.
type apiError struct {
	// Status is the HTTP status; Code and Message come from the body
	// ({"error": {"code": ..., "message": ...}}).
	Status     int
	Code       string
	Message    string
	RetryAfter string
}

func (e *apiError) Error() string {
	if e.Code == "rate_limited" && e.RetryAfter != "" {
		return e.Message + "; try again in " + e.RetryAfter + " s"
	}
	return e.Message
}

// errorCode is the API's error code of err, "" for any other error.
func errorCode(err error) string {
	var e *apiError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// call sends one request with the caller's token and decodes the answer into out (unless nil).
func (a *api) call(ctx context.Context, token, method, path string, in, out any) (status int, err error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.base+"/api/v1"+path, body)
	if err != nil {
		return 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "actions-runner-scheduler-mcp/"+version)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err() // the caller gave up
		}
		// The cause names addresses of the network this server runs in: it goes to the log, not to
		// whoever called.
		a.log.Warn("overview not reachable", "error", err)
		return 0, errUnreachable
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("the overview's answer could not be read: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		e := &apiError{Status: resp.StatusCode, RetryAfter: resp.Header.Get("Retry-After")}
		var b struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		switch {
		case json.Unmarshal(raw, &b) == nil && b.Error.Code != "":
			e.Code, e.Message = b.Error.Code, b.Error.Message
		case resp.StatusCode/100 == 3:
			e.Code, e.Message = "http", fmt.Sprintf("the overview answered with a redirect (HTTP %d): is a login page in front of /api/v1?", resp.StatusCode)
		default:
			e.Code, e.Message = "http", fmt.Sprintf("the overview answered HTTP %d without an API error: is the URL right, and does its view.json have an api section?", resp.StatusCode)
		}
		return resp.StatusCode, e
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, fmt.Errorf("the overview's answer is not the expected JSON: %w", err)
		}
	}
	return resp.StatusCode, nil
}

// The types below are the parts of the API's answers this program uses. The API may add fields
// at any time; unknown ones are ignored.

// info is the answer of GET /api/v1.
type info struct {
	Version          string `json:"version"`
	SchedulerVersion string `json:"schedulerVersion"`
	Client           struct {
		Name  string `json:"name"`
		Level string `json:"level"`
	} `json:"client"`
	Overrides struct {
		Enabled  bool `json:"enabled"`
		Writable bool `json:"writable"`
	} `json:"overrides"`
	Updates struct {
		Enabled bool `json:"enabled"`
	} `json:"updates"`
}

// canUpdate says whether the caller can ask for updates: its token and the server allow it.
func (i *info) canUpdate() bool {
	return (i.Client.Level == "write" || i.Client.Level == "admin") && i.Updates.Enabled
}

// canWrite says whether the caller can change overrides: its token and the server allow it.
func (i *info) canWrite() bool {
	return i.Client.Level == "write" && i.Overrides.Enabled && i.Overrides.Writable
}

// hostList is the answer of GET /api/v1/hosts.
type hostList struct {
	Time  time.Time `json:"time"`
	Hosts []host    `json:"hosts"`
}

type host struct {
	Name     string    `json:"name"`
	Status   string    `json:"status"`
	LastSeen time.Time `json:"lastSeen"`
	State    *state    `json:"state"`
}

type state struct {
	Lifetime         string     `json:"lifetime"`
	Version          string     `json:"version"`
	SchedulerVersion string     `json:"schedulerVersion"`
	Accepting        bool       `json:"accepting"`
	Until            *time.Time `json:"until"`
	Capacity         struct {
		GPUs []string `json:"gpus"`
	} `json:"capacity"`
	Budget budget `json:"budget"`
	Used   budget `json:"used"`
	// Update is set when the host updates from the overview.
	Update    *updateStatus `json:"update"`
	Classes   []class       `json:"classes"`
	Overrides []override    `json:"overrides"`
}

// updateStatus is how an update went, of a host or of the overview's services.
type updateStatus struct {
	Auto     bool   `json:"auto"`
	State    string `json:"state"`
	Target   string `json:"target"`
	Message  string `json:"message"`
	Compared *struct {
		Version string `json:"version"`
		Newer   bool   `json:"newer"`
	} `json:"compared"`
}

// services is the answer of GET /api/v1/services.
type services struct {
	Overview    serviceVersion  `json:"overview"`
	Coordinator *serviceVersion `json:"coordinator"`
	Updater     *struct {
		Services []struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"services"`
		Available *struct {
			Version string `json:"version"`
			Checks  string `json:"checks"`
		} `json:"available"`
		Problem         string       `json:"problem"`
		Update          updateStatus `json:"update"`
		Status          string       `json:"status"`
		Auto            bool         `json:"auto"`
		Follow          string       `json:"follow"`
		Newer           bool         `json:"newer"`
		UpdateRequested bool         `json:"updateRequested"`
	} `json:"updater"`
}

type serviceVersion struct {
	Version   string `json:"version"`
	Reachable *bool  `json:"reachable"`
	Differs   bool   `json:"differs"`
}

type budget struct {
	CPU      int `json:"cpu"`
	MemoryMB int `json:"memoryMB"`
}

type class struct {
	Name      string     `json:"name"`
	Repo      string     `json:"repo"`
	Priority  int        `json:"priority"`
	Exclusive bool       `json:"exclusive"`
	Paused    bool       `json:"paused"`
	Overrides []string   `json:"overrides"`
	Busy      int        `json:"busy"`
	Waiting   int        `json:"waiting"`
	Expected  int        `json:"expected"`
	Failures  int        `json:"failures"`
	RetryAt   *time.Time `json:"retryAt"`
	Offline   *struct {
		Since  time.Time `json:"since"`
		Reason string    `json:"reason"`
	} `json:"offline"`
	Hold *struct {
		Reason  string `json:"reason"`
		Blocker string `json:"blocker"`
		Free    budget `json:"free"`
		Need    budget `json:"need"`
	} `json:"hold"`
	RunnerList []runner `json:"runnerList"`
}

type runner struct {
	Name    string    `json:"name"`
	Started time.Time `json:"started"`
	Busy    bool      `json:"busy"`
	Job     *struct {
		Repo  string `json:"repo"`
		Name  string `json:"name"`
		RunID int64  `json:"runId"`
	} `json:"job"`
	Usage *struct {
		CPUPercent    float64 `json:"cpuPercent"`
		CPUs          float64 `json:"cpus"`
		MemoryMB      int     `json:"memoryMB"`
		MemoryLimitMB int     `json:"memoryLimitMB"`
		Throttled     bool    `json:"throttled"`
	} `json:"usage"`
}

// override is one entry of GET /api/v1/overrides and the answer of PUT /api/v1/overrides/{id}.
type override struct {
	ID        string    `json:"id"`
	Classes   []string  `json:"classes"`
	Repos     []string  `json:"repos"`
	Hosts     []string  `json:"hosts"`
	Priority  *int      `json:"priority"`
	Exclusive bool      `json:"exclusive"`
	Pause     bool      `json:"pause"`
	Until     time.Time `json:"until"`
	By        string    `json:"by"`
	Why       string    `json:"why"`
}

// overrideList is the answer of GET /api/v1/overrides.
type overrideList struct {
	Time      time.Time  `json:"time"`
	Overrides []override `json:"overrides"`
	Invalid   []string   `json:"invalid"`
}

// overrideInput is the body of PUT /api/v1/overrides/{id}.
type overrideInput struct {
	Classes   []string `json:"classes,omitempty"`
	Repos     []string `json:"repos,omitempty"`
	Hosts     []string `json:"hosts,omitempty"`
	Priority  *int     `json:"priority,omitempty"`
	Exclusive bool     `json:"exclusive,omitempty"`
	Pause     bool     `json:"pause,omitempty"`
	Until     string   `json:"until,omitempty"`
	Duration  string   `json:"duration,omitempty"`
	By        string   `json:"by,omitempty"`
	Why       string   `json:"why"`
}

// reachable asks for the one thing the API gives without a token, its own description.
func (a *api) reachable(ctx context.Context) error {
	_, err := a.call(ctx, "", http.MethodGet, "/openapi.json", nil, nil)
	return err
}

func (a *api) info(ctx context.Context, token string) (*info, error) {
	var i info
	_, err := a.call(ctx, token, http.MethodGet, "", nil, &i)
	return &i, err
}

func (a *api) hosts(ctx context.Context, token string) (hostList, error) {
	var l hostList
	_, err := a.call(ctx, token, http.MethodGet, "/hosts", nil, &l)
	return l, err
}

func (a *api) overrides(ctx context.Context, token string) (overrideList, error) {
	var l overrideList
	_, err := a.call(ctx, token, http.MethodGet, "/overrides", nil, &l)
	return l, err
}

// setOverride adds or replaces the override id; replaced says which of the two happened.
func (a *api) setOverride(ctx context.Context, token, id string, in overrideInput) (o override, replaced bool, err error) {
	status, err := a.call(ctx, token, http.MethodPut, "/overrides/"+url.PathEscape(id), in, &o)
	return o, status == http.StatusOK, err
}

func (a *api) clearOverride(ctx context.Context, token, id string) error {
	_, err := a.call(ctx, token, http.MethodDelete, "/overrides/"+url.PathEscape(id), nil, nil)
	return err
}

func (a *api) services(ctx context.Context, token string) (services, error) {
	var sv services
	_, err := a.call(ctx, token, http.MethodGet, "/services", nil, &sv)
	return sv, err
}

// updateServices asks the updater to update the overview's services; target is the version.
func (a *api) updateServices(ctx context.Context, token string) (string, error) {
	var out struct {
		Target string `json:"target"`
	}
	_, err := a.call(ctx, token, http.MethodPost, "/services/update", nil, &out)
	return out.Target, err
}

// updateHost asks a host to update to the overview's version, which it returns.
func (a *api) updateHost(ctx context.Context, token, name string) (string, error) {
	var out struct {
		Target string `json:"target"`
	}
	_, err := a.call(ctx, token, http.MethodPost, "/hosts/"+url.PathEscape(name)+"/update", nil, &out)
	return out.Target, err
}
