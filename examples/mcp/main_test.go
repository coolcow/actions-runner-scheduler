package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// program runs the command with args and env and returns its exit code and what it wrote.
func program(t *testing.T, env map[string]string, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out bytes.Buffer
	// Over stdio, run says who the token belongs to from a goroutine that can still write.
	var errs lockedBuffer
	code = run(context.Background(), args, strings.NewReader(stdin), &out, &errs, func(k string) string { return env[k] }, nil)
	return code, out.String(), errs.String()
}

func TestStdioIsOneMessageALine(t *testing.T) {
	_, f := newServer(t)
	env := map[string]string{"RUNNER_SCHEDULER_API_URL": f.srv.URL, "RUNNER_SCHEDULER_API_TOKEN": readToken}
	// A client that probes for the modern era first, as the specification recommends, and one
	// that shakes hands, on the same stream. Blank lines are nothing.
	in := strings.Join([]string{
		modernRequest("server/discover", nil),
		modernRequest("tools/list", nil),
		"",
		legacyRequest("initialize", map[string]any{"protocolVersion": "2025-11-25"}),
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		legacyRequest("tools/call", call("prio_list", nil)),
		`not JSON`,
	}, "\n") + "\n"
	code, out, errs := program(t, env, in)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	var answers []message
	lines := bufio.NewScanner(strings.NewReader(out))
	for lines.Scan() {
		var m message
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil {
			t.Fatalf("stdout has a line that is no message: %q", lines.Text())
		}
		m.raw = lines.Text()
		answers = append(answers, m)
	}
	if len(answers) != 5 {
		t.Fatalf("%d answers to 5 requests:\n%s", len(answers), out)
	}
	if answers[0].Result["resultType"] != "complete" || len(answers[1].names()) != 3 || answers[2].Result["protocolVersion"] != "2025-11-25" ||
		!strings.Contains(answers[3].text(), "release-build") || answers[4].Error == nil || answers[4].Error.Code != codeParse {
		t.Fatalf("answers:\n%s", out)
	}
	// The token of the environment is the one the overview sees.
	for _, c := range f.asked() {
		if !strings.HasSuffix(c, " as laptop") {
			t.Fatalf("a call with another token: %s", c)
		}
	}
}

func TestCommandLine(t *testing.T) {
	if code, out, _ := program(t, nil, "", "-version"); code != 0 || out != version+"\n" {
		t.Fatalf("-version: %d %q", code, out)
	}
	for name, c := range map[string]struct {
		env  map[string]string
		args []string
		want string
	}{
		"no overview":       {nil, nil, "the URL of the overview is required"},
		"no token":          {map[string]string{"RUNNER_SCHEDULER_API_URL": "https://runners.example.org"}, nil, "RUNNER_SCHEDULER_API_TOKEN"},
		"not a URL":         {nil, []string{"-api", "runners.example.org"}, "must look like https://runners.example.org"},
		"a URL with a user": {nil, []string{"-api", "https://ci:secret@runners.example.org"}, "must not carry a user or a password"},
		"an unknown flag":   {nil, []string{"-token", "x"}, "flag provided but not defined"},
		"a stray argument":  {nil, []string{"-api", "https://runners.example.org", "serve"}, `unexpected argument "serve"`},
	} {
		code, out, errs := program(t, c.env, "", c.args...)
		if code != 2 || out != "" || !strings.Contains(errs, c.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", name, code, out, errs)
		}
		if strings.Contains(errs, "secret") {
			t.Errorf("%s: the message repeats a password: %q", name, errs)
		}
	}
	if code, _, errs := program(t, nil, "", "-h"); code != 2 || !strings.Contains(errs, "RUNNER_SCHEDULER_API_TOKEN") {
		t.Fatalf("-h: %d %q", code, errs)
	}
}

func TestServeOverHTTPAndProbe(t *testing.T) {
	_, f := newServer(t)
	ctx, stop := context.WithCancel(context.Background())
	addr := make(chan net.Addr, 1)
	done := make(chan int, 1)
	var errs lockedBuffer
	go func() {
		done <- run(ctx, []string{"-api", f.srv.URL + "/api/v1/", "-listen", "127.0.0.1:0"}, strings.NewReader(""), io.Discard, &errs,
			func(string) string { return "" }, func(a net.Addr) { addr <- a })
	}()
	var url string
	select {
	case a := <-addr:
		url = "http://" + a.String()
	case code := <-done:
		t.Fatalf("the server stopped at once: exit %d: %s", code, errs.String())
	case <-time.After(10 * time.Second):
		t.Fatal("the server does not listen")
	}

	if code, _, errs := program(t, nil, "", "-probe", url+"/healthz"); code != 0 {
		t.Fatalf("-probe of a server that runs: %d %s", code, errs)
	}
	if code, _, _ := program(t, nil, "", "-probe", url+"/nothing"); code != 1 {
		t.Fatalf("-probe of a path that is not there: %d", code)
	}
	_, m := post(t, url, writeToken, legacyRequest("tools/list", nil))
	if m.status != http.StatusOK || len(m.names()) != 6 {
		t.Fatalf("tools/list: %d %s", m.status, m.raw)
	}

	stop()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d after a signal: %s", code, errs.String())
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the server does not stop")
	}
	if code, _, _ := program(t, nil, "", "-probe", url+"/healthz"); code != 1 {
		t.Fatalf("-probe of a server that stopped: %d", code)
	}
	if !strings.Contains(errs.String(), "serving MCP over HTTP") || strings.Contains(errs.String(), writeToken) {
		t.Fatalf("log: %s", errs.String())
	}
}
