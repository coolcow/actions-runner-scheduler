package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// The Model Context Protocol comes in two eras, and this server speaks both at once:
//
//   - modern, revision 2026-07-28: stateless. Every request carries its protocol version and the
//     client's capabilities in params._meta; server/discover describes the server.
//   - legacy, the revisions before: a session that opens with an initialize handshake.
//
// A request says by itself which era it belongs to (modern below), so the server keeps nothing
// between two requests in either era. It has no sessions, asks its clients nothing and sends no
// notifications: every request gets exactly one answer.
const modernVersion = "2026-07-28"

// legacyVersions are the handshake-based revisions this server answers, newest first. Batches of
// messages, which only revision 2025-03-26 had, and the two-endpoint HTTP transport of 2024-11-05
// are not served.
var legacyVersions = []string{"2025-11-25", "2025-06-18"}

// versions is what server/discover and the error for an unknown version advertise.
var versions = append([]string{modernVersion}, legacyVersions...)

// Keys of params._meta and of a result's _meta in the modern era.
const (
	metaVersion      = "io.modelcontextprotocol/protocolVersion"
	metaCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServerInfo   = "io.modelcontextprotocol/serverInfo"
)

// Headers into which the Streamable HTTP transport of the modern era mirrors the body, so that
// proxies can route without reading it. A server that reads the body checks that both agree.
const (
	headerVersion = "MCP-Protocol-Version"
	headerMethod  = "Mcp-Method"
	headerName    = "Mcp-Name"
)

// JSON-RPC error codes: the standard ones and the two of the MCP specification used here.
const (
	codeParse              = -32700
	codeInvalidRequest     = -32600
	codeMethodNotFound     = -32601
	codeInvalidParams      = -32602
	codeHeaderMismatch     = -32020
	codeUnsupportedVersion = -32022
)

// How long a client may keep what it was told (modern era). The tools depend on the caller's
// token, so their list is private to it; what server/discover says is the same for everyone.
const (
	toolsTTL    = 5 * time.Minute
	discoverTTL = time.Hour
)

const instructions = "State, time-limited priority overrides and updates of self-hosted GitHub Actions runners. " +
	"A smaller priority starts first; exclusive pauses all other classes while the selected ones have " +
	"demand; pause starts no new runners of classes or of whole hosts. Look at status before and after " +
	"a change. Every override needs an end, at most 7 days ahead, and a reason. Running jobs are never " +
	"stopped. The tools that change overrides or ask for updates are offered only to a token with level write; " +
	"look at versions before an update."

// server answers MCP messages. Both transports use it: stdio (main.go) and HTTP (http.go).
type server struct {
	api *api
	log *slog.Logger
	now func() time.Time

	mu   sync.Mutex
	seen map[[sha256.Size]byte]known
}

// known is what the overview said about a token, and until when that is reused.
type known struct {
	info  *info
	until time.Time
}

// infoKeep is how long the overview's answer about a token is reused, so that one MCP request
// is one API request and not two. The overview stays the one that decides: every call of a tool
// goes to it with the caller's token, and a token it no longer accepts gets nothing here either.
const infoKeep = 30 * time.Second

// caller is who sent a message: the API token it acts with and, once the overview has answered
// for that token, what it may do.
type caller struct {
	token string
	info  *info
}

// who asks the overview who the owner of token is and what it may do (GET /api/v1).
func (s *server) who(ctx context.Context, token string) (*info, error) {
	key, now := sha256.Sum256([]byte(token)), s.now()
	s.mu.Lock()
	k, ok := s.seen[key]
	s.mu.Unlock()
	if ok && now.Before(k.until) {
		return k.info, nil
	}
	i, err := s.api.info(ctx, token)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[[sha256.Size]byte]known{}
	}
	for k, v := range s.seen {
		if !now.Before(v.until) {
			delete(s.seen, k)
		}
	}
	s.seen[key] = known{info: i, until: now.Add(infoKeep)}
	return i, nil
}

// answer is the reply to one message: the JSON-RPC response, and the HTTP status the Streamable
// HTTP transport sends it with. A message that gets no reply has a nil answer.
type answer struct {
	status int
	body   response
}

type response struct {
	JSONRPC string `json:"jsonrpc"`
	// ID is left out when the request was too broken to have one.
	ID     json.RawMessage `json:"id,omitempty"`
	Result any             `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// request is one JSON-RPC request, taken apart.
type request struct {
	id     json.RawMessage
	method string
	params params
	// raw are the params as sent; initialize reads its own fields from them.
	raw json.RawMessage
	// modern is the era (see the top of this file).
	modern bool
	// header holds the HTTP headers of the request; nil over stdio, which has no such layer.
	header http.Header
}

// params are the parts of a request's params this server reads.
type params struct {
	Meta      map[string]json.RawMessage `json:"_meta"`
	Name      *string                    `json:"name"`
	Arguments json.RawMessage            `json:"arguments"`
}

// handle answers one message of c. header holds the HTTP headers it came with, nil over stdio.
func (s *server) handle(ctx context.Context, raw []byte, c caller, header http.Header) *answer {
	refuse := func(id json.RawMessage, code int, msg string) *answer {
		return &answer{http.StatusBadRequest, response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}}
	}
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	switch err := json.Unmarshal(raw, &m); {
	case err != nil && !json.Valid(raw):
		return refuse(nil, codeParse, "Parse error: the message is not JSON")
	case err != nil:
		// JSON, but not one message: an array, for example, is a batch.
		return refuse(nil, codeInvalidRequest, "Invalid request: one JSON-RPC message at a time, an object with a method")
	case m.Method == "" && (m.Result != nil || m.Error != nil):
		return nil // a response: this server asks its clients nothing, so it answers no question
	case m.Method == "":
		return refuse(nil, codeInvalidRequest, "Invalid request: the message has no method")
	case m.ID == nil:
		return nil // a notification, like notifications/initialized: it gets no answer
	case !isID(m.ID):
		return refuse(nil, codeInvalidRequest, "Invalid request: the id must be a string or a number")
	}
	r := request{id: m.ID, method: m.Method, raw: m.Params, header: header}
	if len(m.Params) > 0 {
		if err := json.Unmarshal(m.Params, &r.params); err != nil {
			return refuse(m.ID, codeInvalidParams, "Invalid params: params must be an object, with _meta an object and name a string")
		}
	}
	_, hasVersion := r.params.Meta[metaVersion]
	r.modern = modern(r.method, hasVersion, header)

	result, rpcErr := s.serve(ctx, r, c)
	switch {
	case rpcErr != nil && r.modern:
		return &answer{statusOf(rpcErr.Code), response{JSONRPC: "2.0", ID: r.id, Error: rpcErr}}
	case rpcErr != nil:
		// Legacy: the HTTP request was fine, only the JSON-RPC request in it was not.
		return &answer{http.StatusOK, response{JSONRPC: "2.0", ID: r.id, Error: rpcErr}}
	case r.modern:
		result["resultType"] = "complete"
		result["_meta"] = map[string]any{metaServerInfo: serverInfo()}
	}
	return &answer{http.StatusOK, response{JSONRPC: "2.0", ID: r.id, Result: result}}
}

// isID says whether raw is a JSON string or number, the two kinds of id MCP allows.
func isID(raw json.RawMessage) bool {
	var id any
	if json.Unmarshal(raw, &id) != nil {
		return false
	}
	switch id.(type) {
	case string, float64:
		return true
	}
	return false
}

// modern says which era a request belongs to. initialize opens a legacy session whatever else it
// carries. A protocol version in params._meta and server/discover exist only in the modern era.
// Over HTTP a legacy client names its revision in the version header from its second request on
// (or sends no such header, before 2025-06-18); any other value there is not a legacy client's.
func modern(method string, hasVersion bool, header http.Header) bool {
	switch {
	case method == "initialize":
		return false
	case hasVersion, method == "server/discover":
		return true
	}
	v := header.Get(headerVersion)
	return v != "" && !slices.Contains(legacyVersions, v)
}

// statusOf is the HTTP status of a JSON-RPC error in the modern era.
func statusOf(code int) int {
	if code == codeMethodNotFound {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}

// serve runs one request and returns its result, or the error that answers it instead.
func (s *server) serve(ctx context.Context, r request, c caller) (map[string]any, *rpcError) {
	if r.modern {
		if err := r.check(); err != nil {
			return nil, err
		}
	}
	switch {
	case r.method == "initialize":
		// The handshake of the legacy era: the client names the revision it wants, and gets it
		// if this server speaks it and the newest legacy one otherwise.
		var in struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(r.raw, &in)
		v := legacyVersions[0]
		if slices.Contains(legacyVersions, in.ProtocolVersion) {
			v = in.ProtocolVersion
		}
		return map[string]any{"protocolVersion": v, "capabilities": capabilities(), "serverInfo": serverInfo(), "instructions": instructions}, nil

	case r.method == "ping" && !r.modern:
		return map[string]any{}, nil

	case r.method == "server/discover" && r.modern:
		return map[string]any{"supportedVersions": versions, "capabilities": capabilities(), "instructions": instructions,
			"ttlMs": discoverTTL.Milliseconds(), "cacheScope": "public"}, nil

	case r.method == "tools/list":
		result := map[string]any{"tools": s.tools(ctx, c)}
		if r.modern {
			result["ttlMs"], result["cacheScope"] = toolsTTL.Milliseconds(), "private"
		}
		return result, nil

	case r.method == "tools/call":
		if r.params.Name == nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: "Invalid params: tools/call needs params.name"}
		}
		name := *r.params.Name
		if r.modern && r.header != nil {
			if msg := mismatch(r.header, headerName, name); msg != "" {
				return nil, &rpcError{Code: codeHeaderMismatch, Message: msg}
			}
		}
		t := toolNamed(name)
		if t == nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: "Unknown tool: " + name}
		}
		// A tool that fails says so in its result, where the model reads it and can try again. A
		// JSON-RPC error would tell the client only that the protocol went wrong, which it did not.
		text, err := t.run(ctx, s, c, r.params.Arguments)
		if err != nil {
			text = err.Error()
		}
		s.log.Info("tool called", "tool", name, "client", c.client(), "failed", err != nil)
		return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": err != nil}, nil
	}
	return nil, &rpcError{Code: codeMethodNotFound, Message: "Method not found: " + r.method}
}

// client is the name the overview has for the caller's token, for the log; over stdio, where
// the caller is whoever started the program, it is "stdio".
func (c caller) client() string {
	if c.info == nil {
		return "stdio"
	}
	return c.info.Client.Name
}

// check applies the rules of the modern era that hold for every request: the metadata in
// params._meta and, over HTTP, the headers that mirror it.
func (r request) check() *rpcError {
	var version string
	if raw, ok := r.params.Meta[metaVersion]; !ok || json.Unmarshal(raw, &version) != nil || version == "" {
		return &rpcError{Code: codeInvalidParams, Message: "Invalid params: params._meta must carry " + metaVersion +
			"; this server speaks " + strings.Join(versions, ", ")}
	}
	if r.header != nil {
		if msg := mismatch(r.header, headerVersion, version); msg != "" {
			return &rpcError{Code: codeHeaderMismatch, Message: msg}
		}
	}
	if version != modernVersion {
		// Also for a legacy revision named here: those are spoken after an initialize handshake.
		return &rpcError{Code: codeUnsupportedVersion, Message: "Unsupported protocol version",
			Data: map[string]any{"supported": versions, "requested": version}}
	}
	var capabilities map[string]json.RawMessage
	if raw, ok := r.params.Meta[metaCapabilities]; !ok || json.Unmarshal(raw, &capabilities) != nil || capabilities == nil {
		return &rpcError{Code: codeInvalidParams, Message: "Invalid params: params._meta must carry " + metaCapabilities + ", an object ({} for none)"}
	}
	if r.header != nil {
		if msg := mismatch(r.header, headerMethod, r.method); msg != "" {
			return &rpcError{Code: codeHeaderMismatch, Message: msg}
		}
	}
	return nil
}

// mismatch compares a header with the value of the body it mirrors; "" when they agree. A value
// that does not fit into a header as it is comes as =?base64?…?=.
func mismatch(header http.Header, name, body string) string {
	got := header.Get(name)
	if got == "" {
		return "Header mismatch: the " + name + " header is missing"
	}
	if b64, ok := strings.CutPrefix(got, "=?base64?"); ok && strings.HasSuffix(b64, "?=") && name == headerName {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(b64, "?="))
		if err != nil {
			return "Header mismatch: the " + name + " header is not valid Base64"
		}
		got = string(decoded)
	}
	if got != body {
		return fmt.Sprintf("Header mismatch: %s header value %q does not match body value %q", name, got, body)
	}
	return ""
}

func capabilities() map[string]any {
	return map[string]any{"tools": map[string]any{}}
}

func serverInfo() map[string]any {
	return map[string]any{"name": "actions-runner-scheduler-mcp", "title": "Actions runner scheduler", "version": version}
}

// tools lists the tools c can use: all of them need a token, the ones for overrides an overview
// with an override file, and the ones that change it a token and an overview that may.
func (s *server) tools(ctx context.Context, c caller) []*tool {
	i := c.info
	if i == nil {
		// Over stdio nobody has asked the overview yet. When it does not answer, soon, every tool
		// is offered: called, it says what is wrong, which an empty list could not.
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		i, _ = s.who(ctx, c.token)
	}
	out := []*tool{}
	for _, t := range allTools {
		if i != nil && ((t.overrides && !i.Overrides.Enabled) || (t.write && !i.canWrite()) || (t.updates && !i.canUpdate())) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func toolNamed(name string) *tool {
	for _, t := range allTools {
		if t.Name == name {
			return t
		}
	}
	return nil
}
