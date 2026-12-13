// Package version says which build is running. Set at build time with
//
//	go build -ldflags "-X github.com/coolcow/actions-runner-scheduler/internal/version.Version=v1.2.3"
//
// and, for a fork or a mirror, ProjectURL the same way.
package version

import "runtime/debug"

var (
	// Version is the release or commit; empty = read from the Go build info.
	Version = ""
	// Scheduler is the last commit that changed the scheduler itself rather than the overview
	// page (scripts/versions.sh); hosts on an older one need an update, newer pages alone do not.
	Scheduler = ""
	// ProjectURL is where the source lives; the overview page links to it.
	ProjectURL = "https://github.com/coolcow/actions-runner-scheduler"
)

// Get returns Version, else the VCS revision the binary was built from (short, "+dirty" for
// local changes), else "dev".
func Get() string {
	if Version != "" {
		return Version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	rev, dirty := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty {
		rev += "+dirty"
	}
	return rev
}
