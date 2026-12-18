package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/coolcow/arsch/internal/config"
)

// tarOf builds the tar stream `docker cp` writes for files, or reads.
func tarOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for n := range files {
			if !yield(n) {
				return
			}
		}
	}) {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name]))}); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(files[name]))
	}
	_ = w.Close()
	return b.Bytes()
}

// entries reads a tar stream into its headers and file contents.
func entries(t *testing.T, b []byte) (map[string]*tar.Header, map[string]string) {
	t.Helper()
	heads, files := map[string]*tar.Header{}, map[string]string{}
	r := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := r.Next()
		if err == io.EOF {
			return heads, files
		}
		if err != nil {
			t.Fatal(err)
		}
		heads[h.Name] = h
		data, _ := io.ReadAll(r)
		files[h.Name] = string(data)
	}
}

func runnerClass(t *testing.T, mode string) (c config.Class) {
	t.Helper()
	c = dockerClass(t, mode)
	c.Runner.Command = []string{"/home/runner/run.sh"}
	return c
}

// A job's own containers mount the runner's work directory and externals: the runner and its
// daemon have them at the same paths, in volumes of their own.
func TestTheRunnerAndItsDaemonShareWorkAndExternals(t *testing.T) {
	c := runnerClass(t, "")
	want := []string{
		"--mount type=volume,src=img-1-work,dst=/home/runner/_work,volume-label=" + DaemonLabel + "=img-1",
		"--mount type=volume,src=img-1-externals,dst=/home/runner/externals,volume-label=" + DaemonLabel + "=img-1",
	}
	for _, args := range [][]string{RunArgs(c, "img-1"), DaemonArgs(c, "img-1", Owner{})} {
		joined := strings.Join(args, " ")
		for _, w := range want {
			if !strings.Contains(joined, w) {
				t.Errorf("missing %q in %s", w, joined)
			}
		}
	}
	// Without a daemon of its own, a runner keeps its work directory in its container.
	plain := strings.Join(RunArgs(testClass, "check-1"), " ")
	if strings.Contains(plain, "_work") {
		t.Errorf("plain runner: %s", plain)
	}
	// A command without an absolute path names no directory to share.
	c.Runner.Command = []string{"run.sh"}
	if joined := strings.Join(RunArgs(c, "img-1"), " "); strings.Contains(joined, "_work") {
		t.Errorf("relative command: %s", joined)
	}
}

// Root in a job's container is the daemon's user outside: a rootless daemon runs as the
// runner's user, so the job writes the runner's checkout and the runner removes what it wrote.
func TestARootlessDaemonRunsAsTheRunnersUser(t *testing.T) {
	joined := strings.Join(DaemonArgs(runnerClass(t, ""), "img-1", Owner{UID: 1001, GID: 123}), " ")
	for _, want := range []string{"--user 1001:123", "-e HOME=/home/rootless"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if strings.Contains(joined, "--user rootless") {
		t.Errorf("still rootless' user: %s", joined)
	}
	// A runner that runs as root keeps the daemon's own unprivileged user: never root.
	if joined := strings.Join(DaemonArgs(runnerClass(t, ""), "img-1", Owner{}), " "); !strings.Contains(joined, "--user rootless") {
		t.Errorf("root runner: %s", joined)
	}
	// A privileged daemon is root anyway.
	if joined := strings.Join(DaemonArgs(runnerClass(t, "privileged"), "img-1", Owner{UID: 1001, GID: 1001}), " "); strings.Contains(joined, "--user") {
		t.Errorf("privileged: %s", joined)
	}
}

func TestParseOwner(t *testing.T) {
	passwd := "root:x:0:0:root:/root:/bin/bash\nrunner:x:1001:123:,,,:/home/runner:/bin/bash\n"
	for user, want := range map[string]Owner{
		"": {}, "root": {}, "runner": {UID: 1001, GID: 123}, "1001": {UID: 1001, GID: 123},
		"1001:1001": {UID: 1001, GID: 1001}, "runner:7": {UID: 1001, GID: 7}, "2000": {UID: 2000, GID: 2000},
	} {
		got, err := ParseOwner(user, passwd)
		if err != nil || got != want {
			t.Errorf("%q: %+v %v, want %+v", user, got, err, want)
		}
	}
	if _, err := ParseOwner("nobody-here", passwd); err == nil {
		t.Error("unknown user resolved")
	}
}

// The start of a rootless runner with its daemon: volumes made by the runner's creation, the
// runner's user read from it, the work volume given to that user, the daemon created as that
// user with the files it needs for it, then started.
func TestStartGivesTheDaemonTheRunnersUser(t *testing.T) {
	d, dir, calls := fakeDocker(t, `case "$1 $2" in
  "inspect --format"*) echo runner;;
  "cp img-1:/etc/passwd") cat "$DIR/runner-passwd.tar";;
  "cp img-1-docker:/etc/"*) cat "$DIR/daemon-$(basename "$2").tar";;
  "cp -a") c="$4"; cat > "$DIR/in-${c%%:*}.tar";;
esac`)
	write := func(name string, files map[string]string) {
		if err := os.WriteFile(filepath.Join(dir, name), tarOf(t, files), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("runner-passwd.tar", map[string]string{"passwd": "root:x:0:0::/root:/bin/sh\nrunner:x:1001:123::/home/runner:/bin/sh\n"})
	write("daemon-passwd.tar", map[string]string{"passwd": "root:x:0:0::/root:/bin/sh\nrootless:x:1000:1000::/home/rootless:/bin/sh\n"})
	write("daemon-group.tar", map[string]string{"group": "root:x:0:\nrootless:x:1000:\n"})
	write("daemon-subuid.tar", map[string]string{"subuid": "rootless:100000:65536\n"})
	write("daemon-subgid.tar", map[string]string{"subgid": "rootless:100000:65536\n"})
	if err := d.Start(context.Background(), runnerClass(t, ""), "img-1", "jit"); err != nil {
		t.Fatal(err)
	}
	var verbs []string
	for _, c := range calls() {
		f := strings.Fields(c)
		verbs = append(verbs, f[0])
		if f[0] == "create" && strings.Contains(c, "--name img-1-docker") && !strings.Contains(c, "--user 1001:123") {
			t.Errorf("daemon not as the runner's user: %s", c)
		}
	}
	if !slices.Equal(verbs, []string{"create", "inspect", "cp", "cp", "create", "cp", "cp", "cp", "cp", "cp", "start", "exec", "start"}) {
		t.Fatalf("calls %v", calls())
	}
	// The runner's work volume belongs to the runner's user.
	b, _ := os.ReadFile(filepath.Join(dir, "in-img-1.tar"))
	heads, _ := entries(t, b)
	if h := heads["home/runner/_work/"]; h == nil || h.Uid != 1001 || h.Gid != 123 {
		t.Fatalf("runner's work dir %+v", heads)
	}
	// The daemon knows the user and has a home and a runtime directory it owns.
	b, _ = os.ReadFile(filepath.Join(dir, "in-img-1-docker.tar"))
	heads, files := entries(t, b)
	for name, want := range map[string]string{
		"etc/passwd": "rootless:x:1000:1000::/home/rootless:/bin/sh\narsch-runner:x:1001:123:arsch runner:/home/rootless:/bin/sh\n",
		"etc/group":  "rootless:x:1000:\narsch-runner:x:123:\n",
		"etc/subuid": "rootless:100000:65536\n1001:100000:65536\n",
		"etc/subgid": "rootless:100000:65536\n1001:100000:65536\n",
	} {
		if !strings.HasSuffix(files[name], want) {
			t.Errorf("%s = %q, want it to end in %q", name, files[name], want)
		}
	}
	for _, dirName := range []string{"home/rootless/", "home/rootless/.local/share/docker/", "run/user/1001/"} {
		if h := heads[dirName]; h == nil || h.Uid != 1001 || h.Gid != 123 || h.Typeflag != tar.TypeDir {
			t.Errorf("%s: %+v", dirName, h)
		}
	}
}

func TestRemoveTakesTheSharedVolumesAlong(t *testing.T) {
	d, _, calls := fakeDocker(t, ``)
	if err := d.Remove(context.Background(), "img-1"); err != nil {
		t.Fatal(err)
	}
	if last := calls()[len(calls())-1]; last != "volume rm -f img-1-work img-1-externals" {
		t.Fatalf("calls %v", calls())
	}
}

func TestOnlyVolumesWithoutTheirRunnerAreRemoved(t *testing.T) {
	d, _, calls := fakeDocker(t, `case "$*" in
  "volume ls"*) echo "a-work a"; echo "a-externals a"; echo "c-work c"; echo "c-externals c";;
  "ps -a --format"*) echo "a"; echo "a-docker"; echo "other";;
esac`)
	if _, err := d.RemoveOrphanDaemons(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(calls(), "\n")
	if !strings.Contains(all, "volume rm c-externals c-work") || strings.Contains(all, "volume rm a") {
		t.Fatalf("calls:\n%s", all)
	}
}
