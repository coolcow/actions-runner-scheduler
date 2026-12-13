package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAPI stands in for an overview. Its answers are the ones recorded from the real API:
// internal/api/fixtures_test.go of the project writes testdata/api and fails when an answer
// there is no longer what the API gives, so this client is tested against the API as it is.
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// calls are the requests that arrived: "METHOD path as client".
	calls []string
	// set holds the overrides that were set, to tell a replacement from an addition.
	set map[string]bool
	// features switches the info answer to an overview without an override file.
	noOverrides bool
}

// The tokens the fake knows. The client name is what the real API would derive it from.
const (
	writeToken   = "ci.token-with-level-write"
	readToken    = "laptop.token-with-level-read"
	revokedToken = "old.token"
	busyToken    = "busy.token"
)

func recorded(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/api/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{t: t, set: map[string]bool{"release": true}}
	reply := func(w http.ResponseWriter, status int, body []byte) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	problem := func(w http.ResponseWriter, status int, code, message string) {
		b, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": message}})
		reply(w, status, b)
	}
	mux := http.NewServeMux()
	// authenticated wraps an operation as the API does: token first, then the level.
	authenticated := func(write bool, do func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			client, _, _ := strings.Cut(token, ".")
			f.mu.Lock()
			f.calls = append(f.calls, r.Method+" "+r.URL.EscapedPath()+" as "+client)
			f.mu.Unlock()
			switch token {
			case writeToken:
			case readToken:
				if write {
					reply(w, http.StatusForbidden, recorded(t, "error-read-only.json"))
					return
				}
			case revokedToken:
				problem(w, http.StatusForbidden, "token_revoked", "the token of old was revoked")
				return
			case busyToken:
				w.Header().Set("Retry-After", "7")
				problem(w, http.StatusTooManyRequests, "rate_limited", "more than 120 requests a minute")
				return
			default:
				reply(w, http.StatusUnauthorized, recorded(t, "error-unauthorized.json"))
				return
			}
			do(w, r)
		}
	}
	mux.HandleFunc("GET /api/v1", authenticated(false, func(w http.ResponseWriter, r *http.Request) {
		name := "info.json"
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer laptop.") {
			name = "info-read.json"
		}
		body := recorded(t, name)
		if f.noOverrides {
			var i map[string]any
			_ = json.Unmarshal(body, &i)
			i["overrides"] = map[string]any{"enabled": false, "writable": false}
			body, _ = json.Marshal(i)
		}
		reply(w, http.StatusOK, body)
	}))
	mux.HandleFunc("GET /api/v1/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, []byte(`{"openapi":"3.1.0"}`))
	})
	mux.HandleFunc("GET /api/v1/hosts", authenticated(false, func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, recorded(t, "hosts.json"))
	}))
	mux.HandleFunc("GET /api/v1/overrides", authenticated(false, func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, recorded(t, "overrides.json"))
	}))
	mux.HandleFunc("PUT /api/v1/overrides/{id}", authenticated(true, func(w http.ResponseWriter, r *http.Request) {
		var got, want any
		body, _ := io.ReadAll(r.Body)
		if json.Unmarshal(body, &got) != nil || json.Unmarshal(recorded(t, "override-set.request.json"), &want) != nil ||
			r.Header.Get("Content-Type") != "application/json" {
			problem(w, http.StatusBadRequest, "invalid", "the body is not an override")
			return
		}
		// Only the recorded request gets the recorded answer; anything else breaks a rule.
		if r.PathValue("id") != "docs-later" || !reflect.DeepEqual(got, want) {
			reply(w, http.StatusUnprocessableEntity, recorded(t, "error-invalid.json"))
			return
		}
		f.mu.Lock()
		status := http.StatusCreated
		if f.set["docs-later"] {
			status = http.StatusOK
		}
		f.set["docs-later"] = true
		f.mu.Unlock()
		reply(w, status, recorded(t, "override-set.json"))
	}))
	mux.HandleFunc("DELETE /api/v1/overrides/{id}", authenticated(true, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		found := f.set[r.PathValue("id")]
		delete(f.set, r.PathValue("id"))
		f.mu.Unlock()
		if !found {
			reply(w, http.StatusNotFound, recorded(t, "error-not-found.json"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/v1/services", authenticated(false, func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, recorded(t, "services.json"))
	}))
	mux.HandleFunc("POST /api/v1/services/update", authenticated(true, func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusAccepted, recorded(t, "services-update.json"))
	}))
	mux.HandleFunc("POST /api/v1/hosts/{name}/update", authenticated(true, func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("name") {
		case "build-1":
			reply(w, http.StatusAccepted, recorded(t, "host-update.json"))
		case "gpu-1":
			reply(w, http.StatusConflict, recorded(t, "error-no-update.json"))
		default:
			reply(w, http.StatusNotFound, recorded(t, "error-not-found.json"))
		}
	}))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// asked returns the calls so far and forgets them.
func (f *fakeAPI) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// newServer returns an MCP server in front of a fake overview.
func newServer(t *testing.T) (*server, *fakeAPI) {
	t.Helper()
	f := newFakeAPI(t)
	a, err := newAPI(f.srv.URL, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return &server{api: a, log: quiet, now: time.Now}, f
}

// message is what a test gets back for one message.
type message struct {
	// status is the HTTP status the answer would be sent with; 0 when there is no answer.
	status int
	raw    string
	ID     any            `json:"id"`
	Result map[string]any `json:"result"`
	Error  *struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	} `json:"error"`
}

// text is the text of a tool's result.
func (m message) text() string {
	content, _ := m.Result["content"].([]any)
	if len(content) != 1 {
		return ""
	}
	first, _ := content[0].(map[string]any)
	s, _ := first["text"].(string)
	return s
}

// names are the tools of a tools/list result, in its order.
func (m message) names() []string {
	var out []string
	tools, _ := m.Result["tools"].([]any)
	for _, t := range tools {
		out = append(out, t.(map[string]any)["name"].(string))
	}
	return out
}

// send gives the server one message over stdio, as the owner of token.
func send(t *testing.T, s *server, token, raw string) message {
	t.Helper()
	return decodeAnswer(t, s.handle(context.Background(), []byte(raw), caller{token: token}, nil))
}

func decodeAnswer(t *testing.T, a *answer) message {
	t.Helper()
	if a == nil {
		return message{}
	}
	b, err := json.Marshal(a.body)
	if err != nil {
		t.Fatal(err)
	}
	m := message{status: a.status, raw: string(b)}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.raw, `"jsonrpc":"2.0"`) || (m.Result == nil) == (m.Error == nil) {
		t.Fatalf("not a JSON-RPC response: %s", m.raw)
	}
	return m
}

// modernRequest is a request of the modern era: with its protocol version and the client's
// capabilities in params._meta.
func modernRequest(method string, params map[string]any) string {
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{metaVersion: modernVersion, metaCapabilities: map[string]any{},
		"io.modelcontextprotocol/clientInfo": map[string]any{"name": "test", "version": "1"}}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	return string(b)
}

// legacyRequest is a request of the legacy era: nothing but method and params.
func legacyRequest(method string, params map[string]any) string {
	m := map[string]any{"jsonrpc": "2.0", "id": "a", "method": method}
	if params != nil {
		m["params"] = params
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func call(name string, arguments map[string]any) map[string]any {
	p := map[string]any{"name": name}
	if arguments != nil {
		p["arguments"] = arguments
	}
	return p
}

var everyTool = []string{"status", "prio_list", "prio_set", "prio_clear", "versions", "update"}

func TestModernEraNeedsNoHandshake(t *testing.T) {
	s, _ := newServer(t)

	d := send(t, s, writeToken, modernRequest("server/discover", nil))
	if d.Error != nil || d.Result["resultType"] != "complete" || d.Result["cacheScope"] != "public" || d.Result["ttlMs"] != float64(3600000) ||
		d.Result["instructions"] == "" || !reflect.DeepEqual(d.Result["supportedVersions"], []any{"2026-07-28", "2025-11-25", "2025-06-18"}) ||
		!reflect.DeepEqual(d.Result["capabilities"], map[string]any{"tools": map[string]any{}}) {
		t.Fatalf("server/discover: %s", d.raw)
	}
	who, _ := d.Result["_meta"].(map[string]any)[metaServerInfo].(map[string]any)
	if who["name"] != "actions-runner-scheduler-mcp" || who["version"] != version {
		t.Fatalf("the server does not say who it is: %s", d.raw)
	}

	l := send(t, s, writeToken, modernRequest("tools/list", nil))
	// The list depends on the token, so a cache must not share it between callers.
	if l.Error != nil || l.Result["resultType"] != "complete" || l.Result["cacheScope"] != "private" || l.Result["ttlMs"] != float64(300000) ||
		!slices.Equal(l.names(), everyTool) || l.Result["_meta"] == nil {
		t.Fatalf("tools/list: %s", l.raw)
	}

	c := send(t, s, writeToken, modernRequest("tools/call", call("prio_list", nil)))
	if c.Error != nil || c.Result["resultType"] != "complete" || c.Result["isError"] != false || !strings.Contains(c.text(), "release-build") {
		t.Fatalf("tools/call: %s", c.raw)
	}
	if c.ID != float64(1) {
		t.Fatalf("the answer has another id than the request: %s", c.raw)
	}
}

func TestLegacyEraStartsWithInitialize(t *testing.T) {
	s, _ := newServer(t)

	for asked, want := range map[string]string{
		"2025-11-25": "2025-11-25",
		"2025-06-18": "2025-06-18",
		"2025-03-26": "2025-11-25", // not spoken here: the newest legacy revision instead
		"2026-07-28": "2025-11-25", // the modern revision has no initialize
		"":           "2025-11-25",
	} {
		i := send(t, s, readToken, legacyRequest("initialize", map[string]any{"protocolVersion": asked, "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "test", "version": "1"}}))
		if i.Error != nil || i.Result["protocolVersion"] != want || i.Result["instructions"] == "" || i.Result["resultType"] != nil ||
			!reflect.DeepEqual(i.Result["capabilities"], map[string]any{"tools": map[string]any{}}) ||
			i.Result["serverInfo"].(map[string]any)["name"] != "actions-runner-scheduler-mcp" {
			t.Fatalf("initialize asking for %q: %s", asked, i.raw)
		}
	}
	if m := send(t, s, readToken, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); m.status != 0 {
		t.Fatalf("a notification got an answer: %s", m.raw)
	}
	if p := send(t, s, readToken, legacyRequest("ping", nil)); p.Error != nil || !strings.Contains(p.raw, `"result":{}`) {
		t.Fatalf("ping: %s", p.raw)
	}
	// Results of the legacy era carry none of the fields the modern one added.
	l := send(t, s, readToken, legacyRequest("tools/list", nil))
	if l.Error != nil || !slices.Equal(l.names(), []string{"status", "prio_list", "versions"}) || len(l.Result) != 1 {
		t.Fatalf("tools/list: %s", l.raw)
	}
	c := send(t, s, readToken, legacyRequest("tools/call", call("status", map[string]any{})))
	if c.Error != nil || c.Result["isError"] != false || !strings.Contains(c.text(), "host build-1") || len(c.Result) != 2 || c.ID != "a" {
		t.Fatalf("tools/call: %s", c.raw)
	}
	// A JSON-RPC error of this era travels in an HTTP answer that is itself fine.
	if m := send(t, s, readToken, legacyRequest("resources/list", nil)); m.Error == nil || m.Error.Code != codeMethodNotFound || m.status != http.StatusOK {
		t.Fatalf("an unknown method: %d %s", m.status, m.raw)
	}
}

func TestModernRequestsAreChecked(t *testing.T) {
	s, _ := newServer(t)
	with := func(method string, meta map[string]any, params map[string]any) string {
		if params == nil {
			params = map[string]any{}
		}
		if meta != nil {
			params["_meta"] = meta
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": method, "params": params})
		return string(b)
	}
	complete := map[string]any{metaVersion: modernVersion, metaCapabilities: map[string]any{}}
	for name, c := range map[string]struct {
		request string
		code    int
		status  int
	}{
		"server/discover without metadata": {with("server/discover", nil, nil), codeInvalidParams, http.StatusBadRequest},
		"a version that is not a string":   {with("tools/list", map[string]any{metaVersion: 20260728, metaCapabilities: map[string]any{}}, nil), codeInvalidParams, http.StatusBadRequest},
		"no capabilities":                  {with("tools/list", map[string]any{metaVersion: modernVersion}, nil), codeInvalidParams, http.StatusBadRequest},
		"capabilities that are no object":  {with("tools/list", map[string]any{metaVersion: modernVersion, metaCapabilities: "none"}, nil), codeInvalidParams, http.StatusBadRequest},
		"a revision from the future":       {with("tools/list", map[string]any{metaVersion: "2027-01-01", metaCapabilities: map[string]any{}}, nil), codeUnsupportedVersion, http.StatusBadRequest},
		"a legacy revision without handshake": {with("tools/list", map[string]any{metaVersion: "2025-11-25", metaCapabilities: map[string]any{}}, nil),
			codeUnsupportedVersion, http.StatusBadRequest},
		"an unknown method":         {with("resources/list", complete, nil), codeMethodNotFound, http.StatusNotFound},
		"ping, which is gone":       {with("ping", complete, nil), codeMethodNotFound, http.StatusNotFound},
		"an unknown tool":           {with("tools/call", complete, call("reboot", nil)), codeInvalidParams, http.StatusBadRequest},
		"a call without a tool":     {with("tools/call", complete, nil), codeInvalidParams, http.StatusBadRequest},
		"a tool name of any type":   {with("tools/call", complete, map[string]any{"name": 7}), codeInvalidParams, http.StatusBadRequest},
		"metadata that is a string": {`{"jsonrpc":"2.0","id":7,"method":"tools/list","params":{"_meta":"2026-07-28"}}`, codeInvalidParams, http.StatusBadRequest},
		"params that are a list":    {`{"jsonrpc":"2.0","id":7,"method":"tools/list","params":[1]}`, codeInvalidParams, http.StatusBadRequest},
	} {
		m := send(t, s, writeToken, c.request)
		if m.Error == nil || m.Error.Code != c.code || m.status != c.status || m.ID != float64(7) {
			t.Errorf("%s: status %d, %s", name, m.status, m.raw)
		}
	}
	// The error for an unknown version tells the client what to ask for instead.
	m := send(t, s, writeToken, with("tools/list", map[string]any{metaVersion: "2027-01-01", metaCapabilities: map[string]any{}}, nil))
	if m.Error.Message != "Unsupported protocol version" || m.Error.Data["requested"] != "2027-01-01" ||
		!reflect.DeepEqual(m.Error.Data["supported"], []any{"2026-07-28", "2025-11-25", "2025-06-18"}) {
		t.Fatalf("unsupported version: %s", m.raw)
	}
}

func TestMessagesThatAreNoRequests(t *testing.T) {
	s, _ := newServer(t)
	for name, c := range map[string]struct {
		raw  string
		code int // 0: no answer at all
	}{
		"not JSON":                {`{"jsonrpc":`, codeParse},
		"nothing":                 {``, codeParse},
		"a batch":                 {`[` + legacyRequest("ping", nil) + `]`, codeInvalidRequest},
		"a string":                {`"ping"`, codeInvalidRequest},
		"null":                    {`null`, codeInvalidRequest},
		"no method":               {`{"jsonrpc":"2.0","id":1}`, codeInvalidRequest},
		"a method of any type":    {`{"jsonrpc":"2.0","id":1,"method":5}`, codeInvalidRequest},
		"an id that is null":      {`{"jsonrpc":"2.0","id":null,"method":"ping"}`, codeInvalidRequest},
		"an id that is an object": {`{"jsonrpc":"2.0","id":{},"method":"ping"}`, codeInvalidRequest},
		"a notification":          {`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`, 0},
		"a response":              {`{"jsonrpc":"2.0","id":1,"result":{}}`, 0},
		"an error response":       {`{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"no"}}`, 0},
	} {
		m := send(t, s, writeToken, c.raw)
		switch {
		case c.code == 0 && m.status != 0:
			t.Errorf("%s got an answer: %s", name, m.raw)
		case c.code != 0 && (m.Error == nil || m.Error.Code != c.code || m.status != http.StatusBadRequest || strings.Contains(m.raw, `"id"`)):
			t.Errorf("%s: status %d, %s", name, m.status, m.raw)
		}
	}
}

func TestToolsAreOfferedByWhatTheTokenMayDo(t *testing.T) {
	s, _ := newServer(t)
	for _, era := range []func(string, map[string]any) string{modernRequest, legacyRequest} {
		if got := send(t, s, writeToken, era("tools/list", nil)).names(); !slices.Equal(got, everyTool) {
			t.Fatalf("level write: %v", got)
		}
		if got := send(t, s, readToken, era("tools/list", nil)).names(); !slices.Equal(got, []string{"status", "prio_list", "versions"}) {
			t.Fatalf("level read: %v", got)
		}
	}
	// What is not offered is still refused by the API when called: this server decides nothing.
	c := send(t, s, readToken, modernRequest("tools/call", call("prio_clear", map[string]any{"id": "release"})))
	if c.Result["isError"] != true || c.text() != "the token of laptop has level read; this needs level write" {
		t.Fatalf("a change with level read: %s", c.raw)
	}

	// An overview without an override file has only the hosts to show.
	s, f := newServer(t)
	f.noOverrides = true
	if got := send(t, s, writeToken, modernRequest("tools/list", nil)).names(); !slices.Equal(got, []string{"status", "versions", "update"}) {
		t.Fatalf("without an override file: %v", got)
	}

	// Over stdio the overview is asked when the list is; when it does not answer, every tool
	// is offered, and a call says what is wrong.
	down, err := newAPI("http://127.0.0.1:1", quiet)
	if err != nil {
		t.Fatal(err)
	}
	s = &server{api: down, log: quiet, now: time.Now}
	if got := send(t, s, writeToken, modernRequest("tools/list", nil)).names(); !slices.Equal(got, everyTool) {
		t.Fatalf("without an overview: %v", got)
	}
	c = send(t, s, writeToken, modernRequest("tools/call", call("status", nil)))
	if c.Result["isError"] != true || c.text() != errUnreachable.Error() || strings.Contains(c.raw, "127.0.0.1") {
		t.Fatalf("status without an overview: %s", c.raw)
	}
}

func TestTheOverviewIsAskedOncePerTokenAndHalfMinute(t *testing.T) {
	s, f := newServer(t)
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	ctx := context.Background()

	for range 3 {
		if i, err := s.who(ctx, readToken); err != nil || i.Client.Name != "laptop" || i.Client.Level != "read" || i.canWrite() {
			t.Fatalf("who: %+v %v", i, err)
		}
	}
	if i, err := s.who(ctx, writeToken); err != nil || i.Client.Name != "ci" || !i.canWrite() {
		t.Fatalf("who: %+v %v", i, err)
	}
	if got := f.asked(); !slices.Equal(got, []string{"GET /api/v1 as laptop", "GET /api/v1 as ci"}) {
		t.Fatalf("calls: %v", got)
	}
	now = now.Add(infoKeep)
	if _, err := s.who(ctx, readToken); err != nil || len(f.asked()) != 1 || len(s.seen) != 1 {
		t.Fatalf("after %s the overview is asked again and what ran out is dropped: %v, %d kept", infoKeep, err, len(s.seen))
	}
	// A token the overview refuses is asked about every time: nothing is kept for it.
	for range 2 {
		if _, err := s.who(ctx, "nobody.x"); errorCode(err) != "unauthorized" {
			t.Fatalf("an unknown token: %v", err)
		}
	}
	if len(f.asked()) != 2 || len(s.seen) != 1 {
		t.Fatalf("a refused token was kept: %d", len(s.seen))
	}
}

func TestToolDefinitions(t *testing.T) {
	seen := map[string]bool{}
	for _, tl := range allTools {
		if seen[tl.Name] || tl.Name == "" || len(tl.Name) > 128 || strings.Trim(tl.Name, "abcdefghijklmnopqrstuvwxyz_") != "" {
			t.Errorf("tool name %q", tl.Name)
		}
		seen[tl.Name] = true
		if tl.Title == "" || tl.Description == "" || tl.run == nil || tl.InputSchema["type"] != "object" ||
			tl.InputSchema["additionalProperties"] != false || tl.Annotations["readOnlyHint"] != !(tl.write || tl.updates) {
			t.Errorf("tool %s is incomplete", tl.Name)
		}
		if tl.write && !tl.overrides {
			t.Errorf("tool %s writes something that is no override", tl.Name)
		}
		properties, _ := tl.InputSchema["properties"].(map[string]any)
		required, _ := tl.InputSchema["required"].([]string)
		for _, r := range required {
			if properties[r] == nil {
				t.Errorf("tool %s requires %q, which it does not have", tl.Name, r)
			}
		}
	}
	// prio_set takes what PUT /overrides/{id} takes, and the id: schema and decoder say the same.
	var want []string
	fields := reflect.TypeFor[overrideInput]()
	for i := range fields.NumField() {
		name, _, _ := strings.Cut(fields.Field(i).Tag.Get("json"), ",")
		want = append(want, name)
	}
	want = append(want, "id")
	var got []string
	for name := range toolNamed("prio_set").InputSchema["properties"].(map[string]any) {
		got = append(got, name)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("prio_set offers %v, the API takes %v", got, want)
	}
	// The definitions are sent as they are.
	b, err := json.Marshal(allTools)
	if err != nil || strings.Contains(string(b), "overrides\":") || strings.Contains(string(b), "\"run\"") {
		t.Fatalf("definitions: %v %s", err, b)
	}
}
