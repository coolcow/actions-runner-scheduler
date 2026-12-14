package update

// Updates of a Windows node (docs/windows.md "Updates"): a Windows node runs arsch.exe as a
// process, not in a container, so there is no image to pull. The node downloads the program of
// the target release, checks it against the release's SHA256SUMS and asks it for its version,
// copies itself as the helper and ends; the helper, the program that ran so far and is known to
// work, puts the new program in place once the node has ended, starts it, watches it, and puts
// the previous program back when the new one does not stay up. Runners keep running throughout
// and the new node adopts them, as after any restart. The helper leaves its record in
// update.json, which the node that runs afterwards, new or old, reads (ReadRecord).

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrHandedOver is what Apply returns when the update goes on in a helper that outlives this
// process, which ends now: the update still runs.
var ErrHandedOver = errors.New("handed over to the helper; the node restarts")

// Files of a Windows node's update in its directory.
const (
	// ExeName is the installed program; OldExe the one it replaced, kept for the way back; FailedExe
	// a new program that did not stay up.
	ExeName   = "arsch.exe"
	OldExe    = "arsch.exe.old"
	FailedExe = "arsch.exe.failed"
	// StageDir holds the downloaded program (NewExe), the helper's copy of the running one
	// (HelperExe) and the helper's log.
	StageDir  = "update"
	NewExe    = "arsch-new.exe"
	HelperExe = "arsch-helper.exe"
	HelperLog = "helper.log"
	// RecordFile is the helper's record of the last update.
	RecordFile = "update.json"
)

// ExeAsset is the release file of the Windows program for an architecture (amd64, arm64).
func ExeAsset(arch string) string { return "arsch-windows-" + arch + ".exe" }

// sumsAsset lists the SHA-256 of the release's programs.
const sumsAsset = "SHA256SUMS"

// maxExe is the most a program download may be.
const maxExe = 256 << 20

// FetchExe downloads the Windows program of the release tag for arch to dst, and only leaves it
// there when its SHA-256 is the one the release's SHA256SUMS names. Only releases have the
// program: an overview built from another commit cannot update a Windows node.
func (g *GitHub) FetchExe(ctx context.Context, tag, arch, dst string) error {
	var rel struct {
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"assets"`
	}
	if err := g.getJSON(ctx, "/repos/"+g.Repo+"/releases/tags/"+url.PathEscape(tag), &rel); err != nil {
		return fmt.Errorf("release %s of %s (a Windows node updates only to releases): %w", tag, g.Repo, errors.Join(err, ErrNotYet))
	}
	urls := map[string]string{}
	for _, a := range rel.Assets {
		urls[a.Name] = a.URL
	}
	name := ExeAsset(arch)
	if urls[name] == "" || urls[sumsAsset] == "" {
		return fmt.Errorf("release %s has no %s with %s (yet): %w", tag, name, sumsAsset, ErrNotYet)
	}
	var sums strings.Builder
	if err := g.download(ctx, urls[sumsAsset], &sums, 1<<16); err != nil {
		return fmt.Errorf("%s of %s: %w", sumsAsset, tag, err)
	}
	want := SumOf(sums.String(), name)
	if want == "" {
		return fmt.Errorf("%s of %s does not list %s", sumsAsset, tag, name)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha256.New()
	err = g.download(ctx, urls[name], io.MultiWriter(f, h), maxExe)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != want {
		err = fmt.Errorf("its SHA-256 is not the one %s names: not installed", sumsAsset)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("%s of %s: %w", name, tag, err)
	}
	return os.Rename(tmp, dst)
}

// SumOf finds the SHA-256 of name in a SHA256SUMS file ("<hex>  <name>" or "<hex> *<name>").
func SumOf(sums, name string) string {
	s := bufio.NewScanner(strings.NewReader(sums))
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0])
		}
	}
	return ""
}

// download copies a release asset (its API URL) to w, at most limit bytes.
func (g *GitHub) download(ctx context.Context, assetURL string, w io.Writer, limit int64) error {
	if !strings.HasPrefix(assetURL, g.api()+"/") {
		return fmt.Errorf("asset %s is not at %s", assetURL, g.api())
	}
	resp, err := g.request(ctx, strings.TrimPrefix(assetURL, g.api()), "application/octet-stream", 10*time.Minute)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	n, err := io.Copy(w, io.LimitReader(resp.Body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("larger than %d bytes", limit)
	}
	return err
}

// Record is kept by a Windows node's helper as JSON; these are its fields.
type exeRecord struct {
	Target  string    `json:"target"`
	Request string    `json:"request,omitempty"`
	Running bool      `json:"running,omitempty"`
	Failed  bool      `json:"failed,omitempty"`
	Message string    `json:"message,omitempty"`
	Time    time.Time `json:"time"`
}

// WriteRecord keeps the record of an update in dir.
func WriteRecord(dir string, r Record) error {
	raw, err := json.Marshal(exeRecord(r))
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, RecordFile+".tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, RecordFile))
}

// HelperGone is how long a record may say that the helper runs: a helper takes a few minutes at
// most, so an older one ended without a word (the machine went down).
const HelperGone = 20 * time.Minute

// ReadRecord reads the record of the last update in dir; nil when there was none.
func ReadRecord(dir string, now time.Time) (*Record, error) {
	raw, err := os.ReadFile(filepath.Join(dir, RecordFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r exeRecord
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", RecordFile, err)
	}
	if r.Running && now.Sub(r.Time) > HelperGone {
		r.Running, r.Failed, r.Message = false, true, "the helper of the update ended without a word"
	}
	rec := Record(r)
	return &rec, nil
}

// ExeHelper puts a new program in place of a Windows node's (the helper started by the node,
// `arsch.exe update-exe`).
type ExeHelper struct {
	// Dir is the node's directory: ExeName, StageDir/NewExe and the record are there.
	Dir string
	// Config is the node's host.json, which the started node gets.
	Config string
	// Target and Request are the version and the page's request of the update (the record).
	Target, Request string
	// Node says which process runs the node now ("" when none does), from its node file.
	Node func() string
	// Start starts the program exe with the configuration as the node.
	Start func(exe, config string) error
	// Stop, how long the node may take to end; Begin, how long the new one may take to start
	// (default two minutes); Settle, how long it must run then; Poll, how often the helper looks.
	Stop, Begin, Settle, Poll time.Duration
	Out                       io.Writer
	Now                       func() time.Time
}

// Run waits for the node to end, puts the new program in place, starts it and watches it. When
// it does not stay up, the previous program goes back and starts again. Run keeps the record
// of how it ended; it returns an error when the update did not happen.
func (h *ExeHelper) Run(ctx context.Context) error {
	err := h.run(ctx)
	rec := Record{Target: h.Target, Request: h.Request, Time: h.now()}
	if err != nil {
		rec.Failed, rec.Message = true, err.Error()
	} else {
		rec.Message = "updated to " + h.Target
	}
	fmt.Fprintln(h.Out, rec.Message)
	if werr := WriteRecord(h.Dir, rec); werr != nil {
		return errors.Join(err, werr)
	}
	return err
}

func (h *ExeHelper) run(ctx context.Context) error {
	exe := filepath.Join(h.Dir, ExeName)
	staged := filepath.Join(h.Dir, StageDir, NewExe)
	if _, err := os.Stat(staged); err != nil {
		return fmt.Errorf("the new program: %w", err)
	}
	old := h.Node()
	if old != "" {
		fmt.Fprintf(h.Out, "waiting for the node (%s) to end\n", old)
		if err := h.wait(ctx, h.Stop, func() bool { return h.Node() != old }); err != nil {
			return fmt.Errorf("the node did not end within %s; nothing changed: %w", h.Stop, err)
		}
	}
	// The program that ran so far stays as OldExe for the way back.
	_ = os.Remove(filepath.Join(h.Dir, OldExe))
	if err := os.Rename(exe, filepath.Join(h.Dir, OldExe)); err != nil {
		return h.restart(fmt.Errorf("keep the previous program: %w", err), exe)
	}
	if err := copyFile(staged, exe); err != nil {
		return h.back(fmt.Errorf("put the new program in place: %w", err))
	}
	fmt.Fprintf(h.Out, "starting %s\n", h.Target)
	if err := h.Start(exe, h.Config); err != nil {
		return h.back(fmt.Errorf("start the new program: %w", err))
	}
	if err := h.settled(ctx); err != nil {
		return h.back(err)
	}
	_ = os.Remove(staged)
	return nil
}

// settled watches the new node: it must start within Begin (it writes its node file once it has
// its configuration) and then run for Settle without its process ending.
func (h *ExeHelper) settled(ctx context.Context) error {
	begin := h.Begin
	if begin <= 0 {
		begin = 2 * time.Minute
	}
	var first string
	if err := h.wait(ctx, begin, func() bool { first = h.Node(); return first != "" }); err != nil {
		return fmt.Errorf("the new node did not start within %s: %w", begin, err)
	}
	deadline := h.now().Add(h.Settle)
	for h.now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(h.poll()):
		}
		if h.Node() != first {
			return errors.New("the new node ended soon after its start; its window showed why")
		}
	}
	return nil
}

// back puts the previous program in place again and starts it.
func (h *ExeHelper) back(problem error) error {
	exe := filepath.Join(h.Dir, ExeName)
	fmt.Fprintf(h.Out, "%v: going back to the previous program\n", problem)
	_ = os.Remove(filepath.Join(h.Dir, FailedExe))
	if err := os.Rename(exe, filepath.Join(h.Dir, FailedExe)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w; going back failed too (%v): put %s back as %s and start it", problem, err, OldExe, ExeName)
	}
	if err := os.Rename(filepath.Join(h.Dir, OldExe), exe); err != nil {
		return fmt.Errorf("%w; going back failed too (%v): put %s back as %s and start it", problem, err, OldExe, ExeName)
	}
	return h.restart(problem, exe)
}

// restart starts the previous program again after problem.
func (h *ExeHelper) restart(problem error, exe string) error {
	if n := h.Node(); n != "" {
		// A node refuses to start beside another one, so starting the previous program now
		// would do nothing.
		return fmt.Errorf("%w; a node runs (%s), so the previous program was not started again", problem, n)
	}
	if err := h.Start(exe, h.Config); err != nil {
		return fmt.Errorf("%w; starting the previous program failed too (%v): start it from the Startup folder or log on again", problem, err)
	}
	return fmt.Errorf("%w: the node is back on the previous version", problem)
}

func (h *ExeHelper) wait(ctx context.Context, limit time.Duration, done func() bool) error {
	deadline := h.now().Add(limit)
	for !done() {
		if !h.now().Before(deadline) {
			return errors.New("timed out")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(h.poll()):
		}
	}
	return nil
}

func (h *ExeHelper) poll() time.Duration {
	if h.Poll > 0 {
		return h.Poll
	}
	return defaultPoll
}

func (h *ExeHelper) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
