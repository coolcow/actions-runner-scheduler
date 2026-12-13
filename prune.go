package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
)

// staleScaleSets picks the scale sets this host registered for classes it no longer has: names
// ending in "-<host>" that are not the scale set of a class in host.json (offered or not). The
// scale set of a class that is now coordinated is stale too: the coordinator's own one, named like
// the class, serves it.
func staleScaleSets(host *config.Host, names []string) []string {
	keep := map[string]bool{}
	for _, c := range host.Classes {
		if host.IsCoordinated(c) {
			keep[c.Name] = true // the coordinator's
		} else {
			keep[host.ScaleSetName(c)] = true
		}
	}
	var stale []string
	for _, n := range names {
		if strings.HasSuffix(n, "-"+host.Name) && !keep[n] {
			stale = append(stale, n)
		}
	}
	sort.Strings(stale)
	return stale
}

// prune deletes the stale scale sets of this host (staleScaleSets) in the repositories of its
// classes, after a class was renamed or removed. Scale sets of other hosts are left alone.
func prune(ctx context.Context, host *config.Host) error {
	if host.Catalog != nil || len(host.Classes) == 0 {
		// Classes from a catalog are not in host.json alone; pruning against an incomplete list
		// would delete scale sets still in use.
		return fmt.Errorf("prune needs the classes in host.json itself (no catalog)")
	}
	auth, err := newSignIn(host, true)
	if err != nil {
		return err
	}
	gh := newGitHub(host, auth)
	repos := map[string]bool{}
	for _, c := range host.Classes {
		repos[c.Repo] = true
	}
	deleted := 0
	for repo := range repos {
		client, err := gh.client(repo)
		if err != nil {
			return err
		}
		groupID, err := gh.groupID(ctx, client)
		if err != nil {
			return err
		}
		sets, err := client.ListRunnerScaleSets(ctx, groupID)
		if err != nil {
			return fmt.Errorf("%s: list scale sets: %w", repo, err)
		}
		byName := map[string]int{}
		names := make([]string, 0, len(sets))
		for _, s := range sets {
			byName[s.Name] = s.ID
			names = append(names, s.Name)
		}
		for _, n := range staleScaleSets(host, names) {
			if err := client.DeleteRunnerScaleSet(ctx, byName[n]); err != nil {
				return fmt.Errorf("%s: delete scale set %s: %w", repo, n, err)
			}
			fmt.Printf("deleted  %-24s %s\n", n, repo)
			deleted++
		}
	}
	if deleted == 0 {
		fmt.Println("no stale scale sets")
	}
	return nil
}
