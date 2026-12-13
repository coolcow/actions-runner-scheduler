package update

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// The overview updates itself too (docs/updates.md, "The overview's own update"): an
// updater beside it in its compose project finds the newest version at GitHub, reports it to
// the overview and updates the overview, the coordinator, the MCP server and itself together
// with the same helper container a node uses. The nodes then follow the overview's version.

// What the overview's updater follows.
const (
	// FollowReleases: the latest release of the source repository.
	FollowReleases = "releases"
	// FollowMain: the newest commit on main whose checks all passed.
	FollowMain = "main"
)

// Checks of the version found.
const (
	ChecksPassed  = "passed"  // every check of the commit passed
	ChecksUnknown = "unknown" // the token may not read the checks (Checks: read): not looked at
	ChecksRelease = "release" // a release: its tag is the check
)

// Available is the newest version the updater found.
type Available struct {
	// Version is the image tag: the release tag, or the commit's seven characters.
	Version string `json:"version"`
	// Commit is the full commit.
	Commit string `json:"commit"`
	// Checks says how the version was checked (ChecksPassed, ChecksUnknown, ChecksRelease).
	Checks  string    `json:"checks"`
	Checked time.Time `json:"checked"`
}

// Service is one service the updater keeps up to date.
type Service struct {
	Name string `json:"name"`
	// Image is the name the service runs; Version the commit its image was built from (seven
	// characters), "" when the image does not say.
	Image   string `json:"image"`
	Version string `json:"version,omitempty"`
}

// StackReport is what the overview's updater reports (POST /api/services/report).
type StackReport struct {
	// Version is the updater's own build: what the services run after its last update.
	Version string `json:"version"`
	// Services are the services it updates together.
	Services  []Service  `json:"services"`
	Available *Available `json:"available,omitempty"`
	// Problem says why the updater found no version at GitHub the last time it looked.
	Problem string `json:"problem,omitempty"`
	Update  Status `json:"update"`
}

// StackOrder is the overview's answer to the updater: what to follow, and a request from the
// page or the API.
type StackOrder struct {
	Auto   bool   `json:"auto"`
	Follow string `json:"follow"`
	// Repo is the source repository (owner/repo).
	Repo            string `json:"repo"`
	IntervalMinutes int    `json:"intervalMinutes"`
	Request         string `json:"request,omitempty"`
}

// passed are the conclusions of a check that let a commit through.
var passed = map[string]bool{"success": true, "neutral": true, "skipped": true}

// errNoChecks: the token may not read the checks of a commit.
var errNoChecks = errors.New("checks not readable")

// Latest finds the newest version to follow: the latest release, or with FollowMain the
// newest of the last commits on main whose checks all passed (the image workflow is one of
// them, so its images exist). When the token may not read checks, it is the newest commit.
func (g *GitHub) Latest(ctx context.Context, follow string, now time.Time) (*Available, error) {
	if follow != FollowMain {
		var rel struct {
			Tag string `json:"tag_name"`
		}
		if err := g.getJSON(ctx, "/repos/"+g.Repo+"/releases/latest", &rel); err != nil {
			return nil, fmt.Errorf("latest release of %s: %w", g.Repo, err)
		}
		var c struct {
			SHA string `json:"sha"`
		}
		if err := g.getJSON(ctx, "/repos/"+g.Repo+"/commits/"+url.PathEscape(rel.Tag), &c); err != nil || c.SHA == "" {
			return nil, fmt.Errorf("commit of the release %s: %w", rel.Tag, err)
		}
		return &Available{Version: rel.Tag, Commit: c.SHA, Checks: ChecksRelease, Checked: now}, nil
	}
	var commits []struct {
		SHA string `json:"sha"`
	}
	if err := g.getJSON(ctx, "/repos/"+g.Repo+"/commits?sha=main&per_page=10", &commits); err != nil {
		return nil, fmt.Errorf("commits on main of %s: %w", g.Repo, err)
	}
	for _, c := range commits {
		ok, err := g.green(ctx, c.SHA)
		switch {
		case errors.Is(err, errNoChecks):
			return &Available{Version: Short(c.SHA), Commit: c.SHA, Checks: ChecksUnknown, Checked: now}, nil
		case err != nil:
			return nil, err
		case ok:
			return &Available{Version: Short(c.SHA), Commit: c.SHA, Checks: ChecksPassed, Checked: now}, nil
		}
	}
	return nil, fmt.Errorf("none of the last %d commits on main of %s has passed all its checks", len(commits), g.Repo)
}

// green says whether every check of a commit is done and passed. A commit without checks is
// not green: its images were not built either.
func (g *GitHub) green(ctx context.Context, sha string) (bool, error) {
	var runs struct {
		Total int `json:"total_count"`
		Runs  []struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"check_runs"`
	}
	if err := g.getJSON(ctx, "/repos/"+g.Repo+"/commits/"+sha+"/check-runs?per_page=100", &runs); err != nil {
		if strings.Contains(err.Error(), "HTTP 403") || strings.Contains(err.Error(), "HTTP 404") {
			return false, errNoChecks
		}
		return false, fmt.Errorf("checks of %s: %w", Short(sha), err)
	}
	if runs.Total == 0 || runs.Total > len(runs.Runs) {
		return false, nil
	}
	for _, r := range runs.Runs {
		if r.Status != "completed" || !passed[r.Conclusion] {
			return false, nil
		}
	}
	return true, nil
}

// Short is a commit's seven characters, as the image tags and the page name it.
func Short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

var ownerRepo = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// ValidRepo says whether repo is owner/repo.
func ValidRepo(repo string) bool { return ownerRepo.MatchString(repo) && !strings.Contains(repo, "..") }
