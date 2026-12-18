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
// Root in a job's container is the daemon's user outside it. A rootless daemon therefore runs as
// the runner's user (Owner): the job writes what the runner checked out, and the runner removes
// what the job wrote. Never as root: a runner that runs as root keeps the image's own user.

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

// prepareDaemonUser makes a created rootless daemon container ready to run as o: o in its
// /etc/passwd and /etc/group, a range of ids for its containers in /etc/subuid and /etc/subgid,
// and a home and a runtime directory it owns.
func (d Docker) prepareDaemonUser(ctx context.Context, daemon string, o Owner) error {
	files := map[string]string{}
	for _, f := range []string{"passwd", "group", "subuid", "subgid"} {
		s, err := d.readFile(ctx, daemon, "/etc/"+f)
		if err != nil {
			return err
		}
		if s != "" && !strings.HasSuffix(s, "\n") {
			s += "\n"
		}
		files[f] = s
	}
	uid, gid := strconv.Itoa(o.UID), strconv.Itoa(o.GID)
	has := func(file, field string) bool {
		for _, line := range strings.Split(files[file], "\n") {
			if f := strings.Split(line, ":"); len(f) > 2 && f[2] == field {
				return true
			}
		}
		return false
	}
	if !has("passwd", uid) {
		files["passwd"] += "arsch-runner:x:" + uid + ":" + gid + ":arsch runner:/" + daemonHome + ":/bin/sh\n"
	}
	if !has("group", gid) {
		files["group"] += "arsch-runner:x:" + gid + ":\n"
	}
	// The same range as the image's own user: ids of the job's containers, never the node's.
	files["subuid"] += uid + ":100000:65536\n"
	files["subgid"] += uid + ":100000:65536\n"
	var es []entry
	names := make([]string, 0, len(files))
	for f := range files {
		names = append(names, f)
	}
	sort.Strings(names)
	for _, f := range names {
		es = append(es, entry{name: "etc/" + f, data: files[f]})
	}
	for _, dir := range []string{daemonHome + "/", daemonHome + "/.local/", daemonHome + "/.local/share/",
		daemonHome + "/.local/share/docker/", "run/user/" + uid + "/"} {
		es = append(es, entry{name: dir, own: o})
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
