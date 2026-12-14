// Command arsch-mcp is an MCP server for the arsch: it gives an
// AI assistant the state of the runner hosts and the time-limited priority overrides as tools.
//
// It is an example of a client of the overview's REST API (docs/api.md of the project).
// Everything it knows about the runners it asks there with the token of whoever calls it; it
// holds no secret of its own and imports nothing but the Go standard library. The files:
//
//	api.go    the REST client: five calls
//	tools.go  the tools: each is one such call, with the answer turned into text
//	mcp.go    the protocol: a JSON-RPC message in, its answer out
//	http.go   MCP over HTTP, for one service that many sessions share
//	main.go   the command line, and MCP over stdio for one session on one machine
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// version is set by the build (-ldflags "-X main.version=…").
var version = "dev"

const usage = `arsch-mcp -api URL [-listen ADDR]

Tools for an AI assistant: the state of the runner hosts and the priority overrides of a
arsch, read and changed through the REST API of its overview.

  -api URL      the overview, like https://runners.example.org
                (default: RUNNER_SCHEDULER_API_URL)
  -listen ADDR  serve MCP over HTTP at POST /mcp on ADDR, like :8080. Every request carries the
                API token of its sender: Authorization: Bearer <token>.
                Without -listen: serve MCP over stdio, with the API token from
                RUNNER_SCHEDULER_API_TOKEN.
  -probe URL    GET the URL and exit 0 when it answers 200 (health check of the container)
  -version      print the version and exit

An API token is printed by the overview: -api-token <client> [-api-level write].
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv, nil))
}

// run is the program. It writes MCP messages to stdout, and everything else to stderr. ready,
// when set, gets the address of the HTTP server once it listens.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, env func(string) string, ready func(net.Addr)) int {
	fs := flag.NewFlagSet("arsch-mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	apiURL := fs.String("api", env("RUNNER_SCHEDULER_API_URL"), "")
	listen := fs.String("listen", "", "")
	probe := fs.String("probe", "", "")
	showVersion := fs.Bool("version", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "arsch-mcp: "+format+"\n", a...)
		return 2
	}
	switch {
	case fs.NArg() > 0:
		return fail("unexpected argument %q", fs.Arg(0))
	case *showVersion:
		fmt.Fprintln(stdout, version)
		return 0
	case *probe != "":
		if err := probeURL(ctx, *probe); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case *apiURL == "":
		return fail("the URL of the overview is required: -api or RUNNER_SCHEDULER_API_URL")
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	api, err := newAPI(*apiURL, log)
	if err != nil {
		return fail("%v", err)
	}
	s := &server{api: api, log: log, now: time.Now}

	if *listen != "" {
		go func() {
			// Without a token there is one thing to ask: whether an API is there at all.
			if err := api.reachable(ctx); err != nil {
				log.Warn("the overview does not answer yet; requests fail until it does", "api", api.base, "error", err)
			}
		}()
		err := s.serveHTTP(ctx, *listen, func(a net.Addr) {
			log.Info("serving MCP over HTTP", "address", a.String(), "path", "/mcp", "api", api.base, "version", version)
			if ready != nil {
				ready(a)
			}
		})
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("stopped", "error", err)
			return 1
		}
		return 0
	}

	token := env("RUNNER_SCHEDULER_API_TOKEN")
	if token == "" {
		return fail("over stdio the API token comes from RUNNER_SCHEDULER_API_TOKEN, which is empty (-listen serves HTTP instead)")
	}
	// The greeting runs beside the stream and is waited for before run returns, so nothing
	// writes to stderr after the caller took it back.
	ctx, cancel := context.WithCancel(ctx)
	greeted := make(chan struct{})
	defer func() {
		cancel()
		<-greeted
	}()
	go func() {
		defer close(greeted)
		// Said early, where the user of the client finds it; the tools say it again when called.
		if i, err := s.who(ctx, token); ctx.Err() != nil {
			return
		} else if err != nil {
			log.Warn("the overview does not answer for the token in RUNNER_SCHEDULER_API_TOKEN", "api", api.base, "error", err)
		} else {
			log.Info("serving MCP over stdio", "api", api.base, "client", i.Client.Name, "level", i.Client.Level, "version", version)
		}
	}()
	done := make(chan error, 1)
	go func() { done <- s.serveStdio(ctx, token, stdin, stdout) }()
	select {
	case err := <-done:
		if err != nil {
			log.Error("stopped", "error", err)
			return 1
		}
	case <-ctx.Done():
	}
	return 0
}

// serveStdio serves MCP over stdio until in ends: one JSON-RPC message a line, and one line for
// each answer. Nothing else may be written to out.
func (s *server) serveStdio(ctx context.Context, token string, in io.Reader, out io.Writer) error {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 64<<10), maxMessage)
	enc := json.NewEncoder(out)
	for lines.Scan() {
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		a := s.handle(ctx, lines.Bytes(), caller{token: token}, nil)
		if a == nil {
			continue
		}
		if err := enc.Encode(a.body); err != nil {
			return err
		}
	}
	return lines.Err()
}

// probeURL is the health check of the image, which has neither curl nor wget.
func probeURL(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
