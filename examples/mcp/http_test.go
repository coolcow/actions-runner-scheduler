package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// overHTTP serves the MCP server over HTTP in front of a fake overview.
func overHTTP(t *testing.T) (url string, f *fakeAPI) {
	t.Helper()
	s, f := newServer(t)
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	return srv.URL, f
}

// post sends one message to /mcp. headers are added as "Name: value".
func post(t *testing.T, url, token, body string, headers ...string) (*http.Response, message) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for _, h := range headers {
		name, value, _ := strings.Cut(h, ": ")
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	m := message{status: resp.StatusCode, raw: string(raw)}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("the answer is not JSON: %s", raw)
		}
	}
	return resp, m
}

// modernHeaders are the headers a modern request mirrors its body into.
func modernHeaders(method, name string) []string {
	h := []string{"MCP-Protocol-Version: " + modernVersion, "Mcp-Method: " + method}
	if name != "" {
		h = append(h, "Mcp-Name: "+name)
	}
	return h
}

func TestModernEraOverHTTP(t *testing.T) {
	url, f := overHTTP(t)

	resp, d := post(t, url, readToken, modernRequest("server/discover", nil), modernHeaders("server/discover", "")...)
	if d.status != http.StatusOK || d.Result["resultType"] != "complete" || resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("Mcp-Session-Id") != "" {
		t.Fatalf("server/discover: %d %s", d.status, d.raw)
	}
	if _, l := post(t, url, readToken, modernRequest("tools/list", nil), modernHeaders("tools/list", "")...); !slices.Equal(l.names(), []string{"status", "prio_list", "versions"}) {
		t.Fatalf("tools/list: %d %s", l.status, l.raw)
	}
	_, c := post(t, url, readToken, modernRequest("tools/call", call("status", nil)), modernHeaders("tools/call", "status")...)
	if c.status != http.StatusOK || c.Result["isError"] != false || !strings.Contains(c.text(), "host build-1") {
		t.Fatalf("tools/call: %d %s", c.status, c.raw)
	}
	// Every request went to the overview with the token of its sender; who that is was asked once.
	if got := f.asked(); !slices.Equal(got, []string{"GET /api/v1 as laptop", "GET /api/v1/hosts as laptop"}) {
		t.Fatalf("calls of the API: %v", got)
	}
	// A notification is taken without an answer.
	if resp, m := post(t, url, readToken, `{"jsonrpc":"2.0","method":"notifications/cancelled"}`); m.status != http.StatusAccepted || m.raw != "" || resp.Header.Get("Content-Type") != "" {
		t.Fatalf("a notification: %d %q", m.status, m.raw)
	}
}

func TestHeadersMustSayWhatTheBodySays(t *testing.T) {
	url, f := overHTTP(t)
	listTools, callStatus := modernRequest("tools/list", nil), modernRequest("tools/call", call("status", nil))
	for name, c := range map[string]struct {
		body    string
		headers []string
		code    int // 0: accepted
	}{
		"all there":                {callStatus, modernHeaders("tools/call", "status"), 0},
		"lower-case header names":  {callStatus, []string{"mcp-protocol-version: 2026-07-28", "mcp-method: tools/call", "mcp-name: status"}, 0},
		"the name in Base64":       {callStatus, modernHeaders("tools/call", "=?base64?"+base64.StdEncoding.EncodeToString([]byte("status"))+"?="), 0},
		"no version header":        {listTools, []string{"Mcp-Method: tools/list"}, codeHeaderMismatch},
		"another version":          {listTools, []string{"MCP-Protocol-Version: 2025-11-25", "Mcp-Method: tools/list"}, codeHeaderMismatch},
		"no method header":         {listTools, []string{"MCP-Protocol-Version: 2026-07-28"}, codeHeaderMismatch},
		"another method":           {listTools, modernHeaders("tools/call", ""), codeHeaderMismatch},
		"the method in other case": {listTools, modernHeaders("Tools/List", ""), codeHeaderMismatch},
		"no name header":           {callStatus, modernHeaders("tools/call", ""), codeHeaderMismatch},
		"another name":             {callStatus, modernHeaders("tools/call", "prio_list"), codeHeaderMismatch},
		"a name in broken Base64":  {callStatus, modernHeaders("tools/call", "=?base64?%%%?="), codeHeaderMismatch},
		"another name in Base64":   {callStatus, modernHeaders("tools/call", "=?base64?"+base64.StdEncoding.EncodeToString([]byte("prio_set"))+"?="), codeHeaderMismatch},
	} {
		f.asked()
		_, m := post(t, url, readToken, c.body, c.headers...)
		switch {
		case c.code == 0 && (m.status != http.StatusOK || m.Error != nil):
			t.Errorf("%s: %d %s", name, m.status, m.raw)
		case c.code != 0 && (m.status != http.StatusBadRequest || m.Error == nil || m.Error.Code != c.code || !strings.HasPrefix(m.Error.Message, "Header mismatch: ")):
			t.Errorf("%s: %d %s", name, m.status, m.raw)
		case c.code != 0 && slices.Contains(f.asked(), "GET /api/v1/hosts as laptop"):
			t.Errorf("%s: the tool ran although the request was refused", name)
		}
	}
	// The other errors of the modern era have their HTTP status too.
	if _, m := post(t, url, readToken, modernRequest("resources/list", nil), modernHeaders("resources/list", "")...); m.status != http.StatusNotFound || m.Error.Code != codeMethodNotFound {
		t.Errorf("an unknown method: %d %s", m.status, m.raw)
	}
	future := strings.ReplaceAll(listTools, modernVersion, "2027-01-01")
	if _, m := post(t, url, readToken, future, "MCP-Protocol-Version: 2027-01-01", "Mcp-Method: tools/list"); m.status != http.StatusBadRequest || m.Error.Code != codeUnsupportedVersion {
		t.Errorf("a revision from the future: %d %s", m.status, m.raw)
	}
	if _, m := post(t, url, readToken, `{"jsonrpc":`); m.status != http.StatusBadRequest || m.Error.Code != codeParse {
		t.Errorf("a broken message: %d %s", m.status, m.raw)
	}
}

func TestLegacyEraOverHTTP(t *testing.T) {
	url, _ := overHTTP(t)
	// The handshake carries no headers of the protocol and opens no session.
	resp, i := post(t, url, writeToken, legacyRequest("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "test", "version": "1"}}))
	if i.status != http.StatusOK || i.Result["protocolVersion"] != "2025-06-18" || resp.Header.Get("Mcp-Session-Id") != "" {
		t.Fatalf("initialize: %d %s", i.status, i.raw)
	}
	if _, m := post(t, url, writeToken, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, "MCP-Protocol-Version: 2025-06-18"); m.status != http.StatusAccepted {
		t.Fatalf("notifications/initialized: %d %s", m.status, m.raw)
	}
	// From then on the client names the revision in a header, or, before 2025-06-18, not at all.
	for _, headers := range [][]string{{"MCP-Protocol-Version: 2025-06-18"}, {"MCP-Protocol-Version: 2025-11-25"}, nil} {
		_, l := post(t, url, writeToken, legacyRequest("tools/list", nil), headers...)
		if l.status != http.StatusOK || !slices.Equal(l.names(), everyTool) || l.Result["resultType"] != nil {
			t.Fatalf("tools/list with %v: %d %s", headers, l.status, l.raw)
		}
	}
	_, c := post(t, url, writeToken, legacyRequest("tools/call", call("prio_list", nil)), "MCP-Protocol-Version: 2025-06-18")
	if c.status != http.StatusOK || c.Result["isError"] != false || !strings.Contains(c.text(), "release-build") {
		t.Fatalf("tools/call: %d %s", c.status, c.raw)
	}
	if _, m := post(t, url, writeToken, legacyRequest("ping", nil), "MCP-Protocol-Version: 2025-11-25"); m.status != http.StatusOK || m.Error != nil {
		t.Fatalf("ping: %d %s", m.status, m.raw)
	}
	// An unknown method is an error inside an answer that is fine.
	if _, m := post(t, url, writeToken, legacyRequest("prompts/list", nil), "MCP-Protocol-Version: 2025-11-25"); m.status != http.StatusOK || m.Error == nil || m.Error.Code != codeMethodNotFound {
		t.Fatalf("an unknown method: %d %s", m.status, m.raw)
	}
	// A header that names a revision this server does not speak in the legacy way is refused.
	for _, v := range []string{"2026-07-28", "2025-03-26", "2024-11-05", "1999-01-01"} {
		if _, m := post(t, url, writeToken, legacyRequest("tools/list", nil), "MCP-Protocol-Version: "+v); m.status != http.StatusBadRequest || m.Error == nil {
			t.Fatalf("tools/list as %s without metadata: %d %s", v, m.status, m.raw)
		}
	}
}

func TestOnlyPOSTAndOnlyWithAToken(t *testing.T) {
	url, f := overHTTP(t)
	list := legacyRequest("tools/list", nil)

	for _, method := range []string{http.MethodGet, http.MethodDelete, http.MethodPut, http.MethodOptions} {
		req, _ := http.NewRequest(method, url+"/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+writeToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "POST" {
			t.Errorf("%s: %d, Allow %q", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	if resp, m := post(t, url, "", list); m.status != http.StatusUnauthorized || !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Bearer") {
		t.Errorf("without a token: %d %s", m.status, m.raw)
	}
	if len(f.asked()) != 0 {
		t.Error("the overview was asked about a request without a token")
	}
	if resp, m := post(t, url, "nobody.x", list); m.status != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "invalid_token") ||
		!strings.Contains(m.raw, "not an API token of this overview") {
		t.Errorf("with a token the overview does not know: %d %s", m.status, m.raw)
	}
	if _, m := post(t, url, revokedToken, list); m.status != http.StatusForbidden || !strings.Contains(m.raw, "revoked") {
		t.Errorf("with a revoked token: %d %s", m.status, m.raw)
	}
	if resp, m := post(t, url, busyToken, list); m.status != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "7" {
		t.Errorf("over the request rate: %d %s", m.status, m.raw)
	}
	// Basic authentication and a token in the URL are no way in.
	req, _ := http.NewRequest(http.MethodPost, url+"/mcp?token="+writeToken, strings.NewReader(list))
	req.SetBasicAuth("ci", writeToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("basic authentication: %d", resp.StatusCode)
	}

	// A page in a browser must not use the server: a request with a foreign origin is refused,
	// before the overview is asked anything.
	f.asked()
	if _, m := post(t, url, writeToken, list, "Origin: https://evil.example"); m.status != http.StatusForbidden || len(f.asked()) != 0 {
		t.Errorf("a foreign origin: %d %s", m.status, m.raw)
	}
	if _, m := post(t, url, writeToken, list, "Origin: "+url); m.status != http.StatusOK {
		t.Errorf("the server's own origin: %d %s", m.status, m.raw)
	}

	if _, m := post(t, url, writeToken, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"`+strings.Repeat("x", maxMessage)+`"}}`); m.status != http.StatusRequestEntityTooLarge {
		t.Errorf("a message over the limit: %d", m.status)
	}

	// Only /mcp and /healthz exist; the health check needs no token and asks the overview nothing.
	f.asked()
	for path, want := range map[string]int{"/healthz": http.StatusOK, "/": http.StatusNotFound, "/mcp/x": http.StatusNotFound, "/api/v1": http.StatusNotFound} {
		resp, err := http.Get(url + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s: %d", path, resp.StatusCode)
		}
	}
	if len(f.asked()) != 0 {
		t.Error("the health check asked the overview")
	}
}

func TestAnOverviewThatDoesNotAnswer(t *testing.T) {
	// Nothing listens there.
	var log bytes.Buffer
	down, err := newAPI("http://127.0.0.1:1", slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&server{api: down, log: quiet, now: time.Now}).handler())
	defer srv.Close()
	_, m := post(t, srv.URL, writeToken, legacyRequest("tools/list", nil))
	// The sender is nobody yet: it learns that the overview is away, not where it is. The log
	// of the server has the cause.
	if m.status != http.StatusBadGateway || strings.Contains(m.raw, "127.0.0.1") {
		t.Fatalf("without an overview: %d %s", m.status, m.raw)
	}
	if !strings.Contains(log.String(), "overview not reachable") || !strings.Contains(log.String(), "127.0.0.1:1") {
		t.Fatalf("the log does not say why: %s", log.String())
	}

	// Something else answers at the URL: a web server that knows no API.
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	a, err := newAPI(other.URL, quiet)
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer((&server{api: a, log: quiet, now: time.Now}).handler())
	defer srv2.Close()
	if _, m := post(t, srv2.URL, writeToken, legacyRequest("tools/list", nil)); m.status != http.StatusBadGateway {
		t.Fatalf("with something else at the URL: %d %s", m.status, m.raw)
	}
}
