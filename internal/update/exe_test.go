package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// releaseServer serves the release v1.2.0 with the Windows program and its SHA256SUMS.
func releaseServer(t *testing.T, program []byte, sums string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example-org/arsch/releases/tags/v1.2.0":
			_, _ = io.WriteString(w, `{"assets":[{"name":"arsch-windows-amd64.exe","url":"`+srv.URL+`/assets/1"},`+
				`{"name":"SHA256SUMS","url":"`+srv.URL+`/assets/2"}]}`)
		case "/assets/1", "/assets/2":
			if r.Header.Get("Accept") != "application/octet-stream" {
				t.Errorf("asset asked for as %q", r.Header.Get("Accept"))
			}
			if r.URL.Path == "/assets/1" {
				_, _ = w.Write(program)
			} else {
				_, _ = io.WriteString(w, sums)
			}
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchExeChecksTheSum(t *testing.T) {
	program := []byte("MZ new program")
	srv := releaseServer(t, program, sum([]byte("MZ other"))+"  arsch-windows-arm64.exe\n"+sum(program)+"  arsch-windows-amd64.exe\n")
	g := &GitHub{Repo: "example-org/arsch", API: srv.URL}
	dst := filepath.Join(t.TempDir(), "update", NewExe)
	if err := g.FetchExe(context.Background(), "v1.2.0", "amd64", dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != string(program) {
		t.Fatalf("got %q", got)
	}
}

func TestFetchExeRefusesAWrongSum(t *testing.T) {
	srv := releaseServer(t, []byte("MZ tampered"), sum([]byte("MZ new program"))+"  arsch-windows-amd64.exe\n")
	g := &GitHub{Repo: "example-org/arsch", API: srv.URL}
	dst := filepath.Join(t.TempDir(), NewExe)
	err := g.FetchExe(context.Background(), "v1.2.0", "amd64", dst)
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a program with a wrong sum stayed")
	}
	if _, err := os.Stat(dst + ".part"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the partial download stayed")
	}
}

func TestFetchExeNeedsARelease(t *testing.T) {
	srv := releaseServer(t, nil, "")
	g := &GitHub{Repo: "example-org/arsch", API: srv.URL}
	err := g.FetchExe(context.Background(), "abc1234", "amd64", filepath.Join(t.TempDir(), NewExe))
	if err == nil || !strings.Contains(err.Error(), "only to releases") {
		t.Fatalf("err %v", err)
	}
	// An arm64 node on a release without its program.
	g = &GitHub{Repo: "example-org/arsch", API: releaseServer(t, []byte("x"), sum([]byte("x"))+"  arsch-windows-amd64.exe\n").URL}
	if err := g.FetchExe(context.Background(), "v1.2.0", "arm64", filepath.Join(t.TempDir(), NewExe)); err == nil {
		t.Fatal("fetched a program the release does not have")
	}
}

func TestSumOf(t *testing.T) {
	h := strings.Repeat("a", 64)
	for _, line := range []string{h + "  arsch-windows-amd64.exe", h + " *arsch-windows-amd64.exe"} {
		if SumOf("junk\n"+line+"\n", "arsch-windows-amd64.exe") != h {
			t.Fatalf("not found in %q", line)
		}
	}
	if SumOf(h+"  arsch-windows-amd64.exe.sig", "arsch-windows-amd64.exe") != "" {
		t.Fatal("matched another file")
	}
}

// node is a fake Windows node for the helper: which process runs, and what Start does.
type node struct {
	mu      sync.Mutex
	running string
	starts  []string
	// onStart decides what a started program does: the process it runs as, "" when it ends at once.
	onStart func(exe string) string
	// after, when set, ends the node that runs after that many looks.
	looks, endAfter int
}

func (n *node) Node() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.looks++
	if n.endAfter > 0 && n.looks >= n.endAfter {
		n.running = ""
	}
	return n.running
}

func (n *node) Start(exe, _ string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	raw, _ := os.ReadFile(exe)
	n.starts = append(n.starts, string(raw))
	n.running = n.onStart(string(raw))
	n.looks, n.endAfter = 0, 0
	return nil
}

func newHelper(t *testing.T, n *node) (*ExeHelper, string) {
	t.Helper()
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, StageDir), 0o755)
	_ = os.WriteFile(filepath.Join(dir, ExeName), []byte("old"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, StageDir, NewExe), []byte("new"), 0o755)
	return &ExeHelper{Dir: dir, Config: filepath.Join(dir, "host.json"), Target: "v1.2.0", Request: "r1",
		Node: n.Node, Start: n.Start, Stop: time.Second, Begin: 50 * time.Millisecond, Settle: 50 * time.Millisecond, Poll: 5 * time.Millisecond,
		Out: io.Discard}, dir
}

func record(t *testing.T, dir string) *Record {
	t.Helper()
	r, err := ReadRecord(dir, time.Now())
	if err != nil || r == nil {
		t.Fatalf("record %v %v", r, err)
	}
	return r
}

func TestExeHelperPutsTheNewProgramInPlace(t *testing.T) {
	n := &node{running: "old-pid", endAfter: 3, onStart: func(exe string) string { return exe + "-pid" }}
	h, dir := newHelper(t, n)
	if err := h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, ExeName)); string(got) != "new" {
		t.Fatalf("installed %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, OldExe)); string(got) != "old" {
		t.Fatalf("kept %q", got)
	}
	if strings.Join(n.starts, ",") != "new" {
		t.Fatalf("started %v", n.starts)
	}
	if r := record(t, dir); r.Failed || r.Running || r.Target != "v1.2.0" || r.Request != "r1" {
		t.Fatalf("record %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, StageDir, NewExe)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the download stayed")
	}
}

func TestExeHelperGoesBackWhenTheNewNodeEnds(t *testing.T) {
	n := &node{onStart: func(exe string) string {
		if exe == "new" {
			return "" // the new node ends at once
		}
		return "old-pid-2"
	}}
	h, dir := newHelper(t, n)
	err := h.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "back on the previous version") {
		t.Fatalf("err %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, ExeName)); string(got) != "old" {
		t.Fatalf("installed %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, FailedExe)); string(got) != "new" {
		t.Fatalf("failed one %q", got)
	}
	if strings.Join(n.starts, ",") != "new,old" {
		t.Fatalf("started %v", n.starts)
	}
	if r := record(t, dir); !r.Failed || !strings.Contains(r.Message, "did not start") {
		t.Fatalf("record %+v", r)
	}
}

func TestExeHelperChangesNothingWhileTheNodeRuns(t *testing.T) {
	n := &node{running: "old-pid", onStart: func(string) string { return "x" }}
	h, dir := newHelper(t, n)
	h.Stop = 20 * time.Millisecond
	if err := h.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "nothing changed") {
		t.Fatalf("err %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, ExeName)); string(got) != "old" {
		t.Fatalf("installed %q", got)
	}
	if len(n.starts) != 0 {
		t.Fatalf("started %v while the node ran", n.starts)
	}
}

func TestReadRecordOfAHelperThatVanished(t *testing.T) {
	dir := t.TempDir()
	if r, err := ReadRecord(dir, time.Now()); r != nil || err != nil {
		t.Fatalf("no record: %v %v", r, err)
	}
	start := time.Date(2026, 12, 14, 22, 0, 0, 0, time.UTC)
	if err := WriteRecord(dir, Record{Target: "v1.2.0", Running: true, Time: start}); err != nil {
		t.Fatal(err)
	}
	if r, _ := ReadRecord(dir, start.Add(time.Minute)); !r.Running {
		t.Fatalf("record %+v", r)
	}
	if r, _ := ReadRecord(dir, start.Add(HelperGone+time.Minute)); r.Running || !r.Failed {
		t.Fatalf("record %+v", r)
	}
}

func TestAHandedOverUpdateStillRuns(t *testing.T) {
	f := &fake{apply: ErrHandedOver}
	u := newUpdater(false, f)
	u.Handle(context.Background(), Order{Version: "v1.2.0", Request: "r1"})
	u.Wait()
	if st := u.Status(); st.State != Running || st.Target != "v1.2.0" {
		t.Fatalf("status %+v", st)
	}
}

func TestExeHelperGoesBackWhenTheNewNodeEndsLater(t *testing.T) {
	n := &node{onStart: func(exe string) string { return exe + "-pid" }}
	h, dir := newHelper(t, n)
	h.Settle = 200 * time.Millisecond
	// The new node runs for a few looks, then its process ends.
	h.Node = func() string {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.looks++
		if n.running == "new-pid" && n.looks > 3 {
			n.running = ""
		}
		return n.running
	}
	err := h.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "ended soon after") {
		t.Fatalf("err %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, ExeName)); string(got) != "old" || strings.Join(n.starts, ",") != "new,old" {
		t.Fatalf("installed %q, started %v", got, n.starts)
	}
}

func TestAutoTriesAnIncompleteReleaseAgainLater(t *testing.T) {
	f := &fake{apply: fmt.Errorf("release has no program yet: %w", ErrNotYet)}
	u := newUpdater(true, f)
	now := time.Date(2026, 12, 14, 22, 0, 0, 0, time.UTC)
	u.Now = func() time.Time { return now }
	o := Order{Version: "v1.2.0", SchedulerVersion: "v1.2.0"}
	u.Handle(context.Background(), o)
	u.Wait()
	u.Handle(context.Background(), o)
	u.Wait()
	if len(f.applied) != 1 {
		t.Fatalf("tried again at once: %v", f.applied)
	}
	now = now.Add(notYetAgain + time.Second)
	f.apply = nil
	u.Handle(context.Background(), o)
	u.Wait()
	if len(f.applied) != 2 {
		t.Fatalf("not tried again later: %v", f.applied)
	}
}
