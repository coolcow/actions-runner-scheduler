package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coolcow/arsch/internal/config"
	"github.com/coolcow/arsch/internal/manager"
)

// What a node shows of itself on its own machine (docs/windows.md "Status page and icon"): a
// status page at its statusAddr, and on a Windows node also the last lines of its log there, a
// log file and an icon in the notification area instead of a console window.

//go:embed statuspage.html
var statusPageHTML []byte

// trayIcon is a Windows node's icon in the notification area (tray_windows.go).
type trayIcon interface {
	// setURL is the status page the icon opens; setStatus, where it reads what the node does.
	setURL(string)
	setStatus(func() manager.Status)
	close()
}

// The parts of a node process that outlive one run of the scheduler (run): nodeBase ends when
// the person quits the node from its icon; nodeTail is the log's tail for the status page (only
// on Windows nodes); nodeTray is the icon (nil with a console window).
var (
	nodeBase = context.Background()
	nodeTail *logTail
	nodeTray trayIcon
)

// defaultWindowsStatusAddr is where a Windows node serves its status page when host.json sets no
// statusAddr: only on the machine itself.
const defaultWindowsStatusAddr = "127.0.0.1:8095"

// logTail keeps the last lines of the log for the status page.
type logTail struct {
	mu    sync.Mutex
	lines []string
	next  int
	full  bool
}

func newLogTail(n int) *logTail { return &logTail{lines: make([]string, n)} }

// Write keeps each line of p; slog writes one record per call.
func (t *logTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		t.lines[t.next] = line
		t.next = (t.next + 1) % len(t.lines)
		if t.next == 0 {
			t.full = true
		}
	}
	return len(p), nil
}

// Lines returns the kept lines, oldest first.
func (t *logTail) Lines() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.full {
		return append([]string(nil), t.lines[:t.next]...)
	}
	return append(append([]string(nil), t.lines[t.next:]...), t.lines[:t.next]...)
}

// rotatingFile is a log file of at most two times max bytes: when it would grow past max, it
// becomes path.1 (replacing the one before) and a new file starts.
type rotatingFile struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

func openRotatingFile(path string, max int64) (*rotatingFile, error) {
	r := &rotatingFile{path: path, max: max}
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *rotatingFile) open() error {
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	r.f, r.size = f, st.Size()
	return nil
}

func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return 0, os.ErrClosed
	}
	if r.size > 0 && r.size+int64(len(p)) > r.max {
		r.f.Close()
		r.f = nil
		_ = os.Remove(r.path + ".1")
		_ = os.Rename(r.path, r.path+".1")
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// nodeLog is where a node writes its log: the console, or a log file without one, and on a
// Windows node also the tail the status page shows (nil elsewhere).
func nodeLog(console io.Writer, file io.Writer, tail *logTail) io.Writer {
	out := console
	if file != nil {
		out = file
	}
	if tail == nil {
		return out
	}
	return io.MultiWriter(out, tail)
}

// overviewLink is where the status page's button leads: this node in the overview that takes its
// reports, at its settings there when the coordinator keeps its configuration (the place to
// change it: a change on the node would be overwritten), else in the job flow. Without an
// overview there is no link, and edit says whether the link is for changing the node.
func overviewLink(h *config.Host) (link string, edit bool) {
	if h == nil || h.Report == nil || h.Report.URL == "" || h.Name == "" {
		return "", false
	}
	base, err := overviewURL(h.Report.URL, "/")
	if err != nil {
		return "", false
	}
	// Whatever report.url may carry for the node's own requests stays off the page.
	if u, err := url.Parse(base); err == nil {
		u.User = nil
		base = u.String()
	}
	name := url.PathEscape(h.Name)
	if h.Central != nil {
		return base + "#settings/nodes/" + name, true
	}
	return base + "#flow/" + name, false
}

// statusPage serves the page at /, the link to this node in the overview at /overview (link ""
// for none) and, with a tail, the log at /log; the rest goes to next (the node's /status,
// /api/state and /healthz).
func statusPage(next http.Handler, tail *logTail, link string, edit bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src 'self' data:")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = io.Copy(w, bytes.NewReader(statusPageHTML))
		case "/overview":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(struct {
				URL  string `json:"url,omitempty"`
				Edit bool   `json:"edit,omitempty"`
			}{link, edit})
		case "/log":
			// The log only to a browser on this machine that asks for it by a local name (not a
			// page that renamed itself to this address).
			if tail == nil || !localRequest(r) {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(struct {
				Lines []string `json:"lines"`
			}{tail.Lines()})
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// trayTip is the tooltip of a Windows node's icon: what it does now, in at most 127 characters.
func trayTip(s manager.Status, now time.Time) string {
	busy, waiting := 0, 0
	for _, c := range s.Classes {
		busy += c.Busy
		waiting += c.Waiting
	}
	var state string
	switch {
	case busy > 0 || waiting > 0:
		state = fmt.Sprintf("%s running, %d waiting", plural(busy, "job"), waiting)
	case !s.Accepting && s.Until != nil:
		state = "paused until " + untilText(*s.Until, now)
	case !s.Accepting:
		state = "paused"
	default:
		state = "idle"
	}
	tip := "Actions Runner Scheduler\n" + s.Host + ": " + state
	if r := []rune(tip); len(r) > 127 {
		tip = string(r[:127])
	}
	return tip
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// untilText is a time of the next days as the clock shows it, with the day when not today.
func untilText(t, now time.Time) string {
	t = t.In(now.Location())
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

// listenStatus opens the status server's address. A Windows node without statusAddr takes
// defaultWindowsStatusAddr, or any free port on the machine itself when another program has it.
func listenStatus(addr string) (net.Listener, error) {
	if addr != "" {
		return net.Listen("tcp", addr)
	}
	if !windowsNode {
		return nil, nil
	}
	ln, err := net.Listen("tcp", defaultWindowsStatusAddr)
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	return ln, err
}

// statusURL is the address of the status page a browser on this machine opens.
func statusURL(a net.Addr) string {
	tcp, ok := a.(*net.TCPAddr)
	if !ok {
		return ""
	}
	host := tcp.IP.String()
	if tcp.IP == nil || tcp.IP.IsUnspecified() {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(tcp.Port)) + "/"
}

// localRequest says whether r comes from this machine and names it as localhost or a loopback
// address.
func localRequest(r *http.Request) bool {
	from, _, err := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(from); err != nil || ip == nil || !ip.IsLoopback() {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
