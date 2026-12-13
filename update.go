package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/runtime"
	"github.com/coolcow/actions-runner-scheduler/internal/update"
	"github.com/coolcow/actions-runner-scheduler/internal/version"
)

// newUpdater wires the updates of this host (docs/updates.md): the overview names its
// version in the answer to every report; on request, or by itself with auto, the scheduler
// checks at GitHub that the version is newer and runs the helper container (runUpdateHelper)
// from its own image. The helper pulls the published image of that version, makes sure it was
// built from that commit, recreates the scheduler with Compose and goes back to the image that
// ran before when the new scheduler does not stay up.
func newUpdater(ctx context.Context, cfg *config.Update, auth *signIn, d runtime.Docker, log *slog.Logger) *update.Updater {
	token, tokenFunc := auth.reader(cfg.TokenEnv, cfg.Repo)
	gh := &update.GitHub{Repo: cfg.Repo, Token: token, TokenFunc: tokenFunc}
	u := &update.Updater{
		Auto: cfg.Auto, Current: version.Get(), CurrentScheduler: version.Scheduler, Log: log,
		Check: gh.Check, Newer: gh.Newer,
		Apply: func(ctx context.Context, j update.Job) error {
			self, err := d.FindSelf(ctx)
			if err != nil {
				return err
			}
			args := []string{"-image", update.ImageRef(cfg.Image, j.Version), "-revision", j.Commit,
				"-local", self.ImageName, "-previous", self.Image,
				"-dir", self.Dir, "-project", self.Project, "-service", self.Service, "-files", strings.Join(self.Files, ","), "-prune"}
			var token string
			if cfg.RegistryTokenEnv != "" {
				token = os.Getenv(cfg.RegistryTokenEnv)
			}
			// Detached from ctx: a stopping scheduler does not cut off the helper, and when the
			// update succeeds this process ends first anyway.
			return d.RunUpdate(context.WithoutCancel(ctx), self, update.TokenEnv, token, j.Version, j.Request, args)
		},
	}
	resumeUpdate(ctx, d, u, log)
	return u
}

// resumeUpdate tells the updater how the last update of this host ended, from the helper
// container it left behind. A scheduler that starts while the helper still watches it reports
// the update as running until the helper is done.
func resumeUpdate(ctx context.Context, d runtime.Docker, u *update.Updater, log *slog.Logger) {
	self, err := d.FindSelf(ctx)
	if err != nil {
		// Not started by Docker Compose: there is no update from here, and no record of one.
		log.Debug("no record of an earlier update", "reason", err)
		return
	}
	read := func() *runtime.UpdateRecord {
		rec, err := d.LastUpdate(ctx, self.Project)
		if err != nil {
			log.Warn("record of the last update not read", "error", err)
			return nil
		}
		return rec
	}
	resume := func(rec *runtime.UpdateRecord) {
		u.Resume(update.Record{Target: rec.Target, Request: rec.Request, Running: rec.Running,
			Failed: rec.ExitCode != 0, Message: rec.LastLine, Time: rec.Finished})
	}
	rec := read()
	if rec == nil {
		return
	}
	resume(rec)
	if !rec.Running {
		return
	}
	go func() {
		if err := d.WaitUpdate(ctx, self.Project); err != nil {
			if ctx.Err() == nil {
				log.Warn("waiting for the helper of the update failed", "error", err)
			}
			return
		}
		if rec := read(); rec != nil && !rec.Running {
			resume(rec)
			log.Info("update confirmed", "target", rec.Target, "failed", rec.ExitCode != 0)
		}
	}()
}

// runUpdateHelper is the helper container: `actions-runner-scheduler update -image … -dir …`.
// -service, -image, -local and -previous take one entry per service, separated by commas, when
// several services update together (the overview's updater, updater.go).
func runUpdateHelper(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	image := fs.String("image", "", "published images to update to, with tag (comma-separated, one per service)")
	revision := fs.String("revision", "", "full commit the images must be built from (their label "+update.RevisionLabel+")")
	local := fs.String("local", "", "image names the compose services run (comma-separated)")
	previous := fs.String("previous", "", "IDs of the images the services run now, to go back to when a new one does not stay up (comma-separated)")
	settle := fs.Duration("settle", update.DefaultSettle, "how long the new services must run without a restart")
	dir := fs.String("dir", "", "compose project directory (same path as on the host)")
	project := fs.String("project", "", "compose project name")
	service := fs.String("service", "", "compose services to update (comma-separated)")
	files := fs.String("files", "", "compose files, comma-separated")
	prune := fs.Bool("prune", false, "after a good update, remove the older images of the same repositories (all but the new and the previous one)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *image == "" || *local == "" || *dir == "" || *project == "" || *service == "" || *files == "" {
		return errors.New("update: -image, -local, -dir, -project, -service and -files are required")
	}
	services, images, locals := strings.Split(*service, ","), strings.Split(*image, ","), strings.Split(*local, ",")
	previouses := strings.Split(*previous, ",")
	if *previous == "" {
		previouses = make([]string, len(services))
	}
	if len(images) != len(services) || len(locals) != len(services) || len(previouses) != len(services) {
		return errors.New("update: -service, -image, -local and -previous need one entry per service")
	}
	h := &update.Helper{Dir: *dir, Revision: *revision, Settle: *settle, Prune: *prune,
		Registry: update.RegistryOf(images[0]), User: "token", Token: os.Getenv(update.TokenEnv),
		Project: *project, Files: strings.Split(*files, ","), Out: os.Stdout}
	for i := range services {
		h.Targets = append(h.Targets, update.Target{Service: services[i], Image: images[i], Local: locals[i], Previous: previouses[i]})
	}
	fmt.Printf("updating %s in %s to %s\n", *service, *dir, *image)
	if err := h.Run(ctx); err != nil {
		return err
	}
	// The last line of the helper is what the scheduler reports about the update.
	fmt.Printf("updated %s to %s\n", *service, *image)
	return nil
}
