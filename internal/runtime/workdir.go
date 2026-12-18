package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coolcow/arsch/internal/config"
)

// A job with a container of its own (`container:`, services) asks its Docker daemon to mount the
// runner's work directory and externals (`/__w`, `/__e`). With runner.docker the daemon runs in
// a container of its own, so both live in two volumes per runner that the runner and its daemon
// mount at the same paths, as GitHub's Docker-in-Docker runners on Kubernetes do. The volumes
// carry DaemonLabel and go with the runner (Remove, RemoveOrphanDaemons).
//
// A rootless daemon's containers live in a user namespace: root there is the daemon's user
// outside, every other id one of its subordinate ids. The runner's uid and gid are mapped to
// themselves there (subIDs), so a container user of the runner's uid (a devcontainer adopts it)
// owns the checkout, and root there may write it as well: its capabilities count for files whose
// owner the namespace maps. The daemon keeps an unprivileged user of its own, never root and
// never the runner's (a runner of that uid makes the daemon take another one).

// WorkVolume and ExternalsVolume are the volumes a runner shares with its Docker daemon.
func WorkVolume(runner string) string      { return runner + "-work" }
func ExternalsVolume(runner string) string { return runner + "-externals" }

// runnerRoot is the runner's directory, where _work and externals are: the directory of its
// command (/home/runner/run.sh: /home/runner). Empty for a command without an absolute path.
func runnerRoot(class config.Class) string {
	c := class.Runner.Command
	if len(c) == 0 || !path.IsAbs(c[0]) {
		return ""
	}
	return path.Dir(c[0])
}

// sharesWork says whether a runner of the class shares its work directory with its daemon.
func sharesWork(class config.Class) bool {
	return class.Runner.Docker != nil && runnerRoot(class) != ""
}

// sharedMounts are the docker flags that mount the shared volumes; the first container that
// mounts them (the runner) creates them, with the label, and fills the externals from its image.
func sharedMounts(class config.Class, runner string) []string {
	if !sharesWork(class) {
		return nil
	}
	root := runnerRoot(class)
	mount := func(volume, dir string) []string {
		return []string{"--mount", "type=volume,src=" + volume + ",dst=" + path.Join(root, dir) +
			",volume-label=" + DaemonLabel + "=" + runner}
	}
	return append(mount(WorkVolume(runner), "_work"), mount(ExternalsVolume(runner), "externals")...)
}

// Owner is the user a runner runs as. The zero Owner is root, or not known.
type Owner struct{ UID, GID int }

// ParseOwner resolves a container's user (Config.User: name or uid, with an optional group)
// with the container's /etc/passwd. Empty is root.
func ParseOwner(user, passwd string) (Owner, error) {
	name, group, hasGroup := strings.Cut(user, ":")
	if name == "" {
		return Owner{}, nil
	}
	o := Owner{UID: -1, GID: -1}
	if n, err := strconv.Atoi(name); err == nil {
		o.UID = n
	}
	for _, line := range strings.Split(passwd, "\n") {
		f := strings.Split(line, ":")
		if len(f) < 4 {
			continue
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil || (f[0] != name && uid != o.UID) {
			continue
		}
		o = Owner{UID: uid, GID: gid}
		break
	}
	if o.UID < 0 {
		return Owner{}, fmt.Errorf("user %q is not in the runner image's /etc/passwd", name)
	}
	if o.GID < 0 {
		o.GID = o.UID
	}
	if hasGroup {
		g, err := strconv.Atoi(group)
		if err != nil {
			return Owner{}, fmt.Errorf("group %q of user %q is no number", group, user)
		}
		o.GID = g
	}
	return o, nil
}

// runnerOwner is the user of a created runner container. A user it cannot resolve counts as
// root: the daemon then keeps its own user, as before work directories were shared.
func (d Docker) runnerOwner(ctx context.Context, runner string) Owner {
	out, err := d.output(ctx, execTimeout, "inspect", "--format", "{{.Config.User}}", runner)
	if err != nil {
		return Owner{}
	}
	user := strings.TrimSpace(string(out))
	if user == "" {
		return Owner{}
	}
	passwd, _ := d.readFile(ctx, runner, "/etc/passwd")
	o, err := ParseOwner(user, passwd)
	if err != nil {
		return Owner{}
	}
	return o
}

// readFile reads one file of a container, created or running (`docker cp` writes a tar).
func (d Docker) readFile(ctx context.Context, container, file string) (string, error) {
	out, err := d.output(ctx, execTimeout, "cp", container+":"+file, "-")
	if err != nil {
		return "", err
	}
	r := tar.NewReader(bytes.NewReader(out))
	for {
		h, err := r.Next()
		if err != nil {
			return "", fmt.Errorf("%s of %s: %w", file, container, err)
		}
		if h.Typeflag == tar.TypeReg {
			b, err := io.ReadAll(r)
			return string(b), err
		}
	}
}

// entry is one file or directory written into a container.
type entry struct {
	name string // without a leading slash; directories end in /
	data string
	own  Owner
}

// copyIn writes entries into a created container (`docker cp -a`: with their owners).
func (d Docker) copyIn(ctx context.Context, container string, entries []entry) error {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	now := time.Now()
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Uid: e.own.UID, Gid: e.own.GID, ModTime: now}
		if strings.HasSuffix(e.name, "/") {
			h.Typeflag, h.Mode = tar.TypeDir, 0o755
		} else {
			h.Typeflag, h.Mode, h.Size = tar.TypeReg, 0o644, int64(len(e.data))
		}
		if err := w.WriteHeader(h); err != nil {
			return err
		}
		if _, err := w.Write([]byte(e.data)); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	cmd, cancel := d.command(ctx, execTimeout, "cp", "-a", "-", container+":/")
	defer cancel()
	cmd.Stdin = &b
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp into %s: %w: %s", container, err, lastLines(out, 4))
	}
	return nil
}

// giveWork hands the runner's work volume to its user: a fresh volume belongs to root unless the
// image has the directory.
func (d Docker) giveWork(ctx context.Context, class config.Class, runner string, o Owner) error {
	dir := strings.TrimPrefix(path.Join(runnerRoot(class), "_work"), "/") + "/"
	return d.copyIn(ctx, runner, []entry{{name: dir, own: o}})
}

// daemonHome is the home of the daemon's user in Docker's rootless image; its data
// (.local/share/docker) is one of the image's volumes.
const daemonHome = "home/rootless"

// rootlessUID is the uid of the user of Docker's rootless image.
const rootlessUID = 1000

// daemonUser is the uid of a rootless daemon for a runner of uid runner: the image's own user,
// or the next uid when the runner has that one.
func daemonUser(runner int) int {
	if runner == rootlessUID {
		return rootlessUID + 1
	}
	return rootlessUID
}

// subIDs are the lines of /etc/subuid (or subgid) for the daemon's user: 65536 ids for the
// containers of its jobs, with the runner's id (uid or gid) mapped to itself at its own place, so
// that id is the same inside a job's container and outside. Inside, the ids count from 1 through
// the ranges in their order. The range starts at 100000, or at 200000 when the runner's id is
// in there. Root's id and the daemon's own are never mapped to themselves.
func subIDs(daemon, id int) string {
	start := 100000
	if id >= start && id < start+65536 {
		start = 200000
	}
	d := strconv.Itoa(daemon)
	line := func(from, n int) string {
		if n <= 0 {
			return ""
		}
		return d + ":" + strconv.Itoa(from) + ":" + strconv.Itoa(n) + "\n"
	}
	if id <= 0 || id == daemon {
		// Never root's id, and never the daemon's own: that is root inside already.
		return line(start, 65536)
	}
	if id > 65536 {
		// Beyond the ids inside: it keeps an id of its own there, after the range.
		return line(start, 65536) + line(id, 1)
	}
	// Inside ids 1..id-1, then id itself, then the rest up to 65536.
	return line(start, id-1) + line(id, 1) + line(start+id, 65536-id)
}

// prepareDaemonUser makes a created rootless daemon container ready for a runner of owner o:
// ranges of ids that map o's ids to themselves, and, when the daemon cannot keep the image's
// own user (daemonUser), that user in /etc/passwd and /etc/group with a home and a runtime
// directory it owns.
func (d Docker) prepareDaemonUser(ctx context.Context, daemon string, o Owner) error {
	du := daemonUser(o.UID)
	es := []entry{{name: "etc/subgid", data: subIDs(du, o.GID)}, {name: "etc/subuid", data: subIDs(du, o.UID)}}
	if du != rootlessUID {
		own := Owner{UID: du, GID: du}
		id := strconv.Itoa(du)
		for _, f := range []string{"passwd", "group"} {
			s, err := d.readFile(ctx, daemon, "/etc/"+f)
			if err != nil {
				return err
			}
			if s != "" && !strings.HasSuffix(s, "\n") {
				s += "\n"
			}
			if f == "passwd" {
				s += "arsch-docker:x:" + id + ":" + id + ":arsch docker:/" + daemonHome + ":/bin/sh\n"
			} else {
				s += "arsch-docker:x:" + id + ":\n"
			}
			es = append(es, entry{name: "etc/" + f, data: s})
		}
		for _, dir := range []string{daemonHome + "/", daemonHome + "/.local/", daemonHome + "/.local/share/",
			daemonHome + "/.local/share/docker/", "run/user/" + id + "/"} {
			es = append(es, entry{name: dir, own: own})
		}
	}
	return d.copyIn(ctx, daemon, es)
}

// removeVolumes removes a runner's shared volumes; missing ones are no error.
func (d Docker) removeVolumes(ctx context.Context, runner string) error {
	cmd, cancel := d.command(ctx, removeTimeout, "volume", "rm", "-f", WorkVolume(runner), ExternalsVolume(runner))
	defer cancel()
	if out, err := cmd.CombinedOutput(); err != nil && !strings.Contains(string(out), "No such") {
		return fmt.Errorf("docker volume rm %s: %w: %s", runner, err, lastLines(out, 4))
	}
	return nil
}

// orphanVolumes removes the shared volumes whose runner is gone. vols are the labelled volumes
// listed before exists, the containers, was: a volume is created with its runner, so a listed
// volume whose runner is missing has none. One still in use stays (no -f).
func (d Docker) orphanVolumes(ctx context.Context, vols map[string]string, exists map[string]bool) error {
	var gone []string
	for v, runner := range vols {
		if !exists[runner] {
			gone = append(gone, v)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	sort.Strings(gone)
	cmd, cancel := d.command(ctx, removeTimeout, append([]string{"volume", "rm"}, gone...)...)
	defer cancel()
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New("docker volume rm: " + err.Error() + ": " + lastLines(out, 4))
	}
	return nil
}
