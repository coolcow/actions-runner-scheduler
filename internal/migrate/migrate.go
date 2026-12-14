package migrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// Branch is the branch the pull request comes from.
const Branch = "arsch/runs-on"

// Options says what Run looks at and does.
type Options struct {
	Repos  []string // owner/repo or the repository's address
	Rules  []Rule   // none: only list the runs-on of each workflow
	OpenPR bool     // open a pull request per repository with changes; otherwise only show them
	Token  string   // GitHub token: reads private repositories, and with OpenPR writes
	HTTP   *http.Client
}

// Run lists the runs-on of each repository's workflows and what the rules make of them, and with
// OpenPR opens one pull request per repository that changes. A public repository is skipped: the
// scheduler refuses its classes (SECURITY.md).
func Run(ctx context.Context, o Options, out io.Writer) error {
	if o.HTTP == nil {
		o.HTTP = http.DefaultClient
	}
	if o.OpenPR && len(o.Rules) == 0 {
		return errors.New("a pull request needs at least one rule (-map from=to)")
	}
	var failed []string
	for _, repo := range o.Repos {
		if err := runRepo(ctx, o, repo, out); err != nil {
			fmt.Fprintf(out, "%s: %v\n\n", repo, err)
			failed = append(failed, repo)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("failed: %s", strings.Join(failed, ", "))
	}
	return nil
}

func runRepo(ctx context.Context, o Options, repo string, out io.Writer) error {
	api, err := RepoAPI(repo)
	if err != nil {
		return err
	}
	g := &github{http: o.HTTP, api: api, token: o.Token}
	info, err := g.repo(ctx)
	if errors.Is(err, errNotFound) {
		return errors.New("not found (a private repository needs GITHUB_TOKEN)")
	}
	if err != nil {
		return err
	}
	if !info.Private {
		fmt.Fprintf(out, "%s: skipped, the repository is public. ARSch runs no jobs of public repositories: anyone could run code on your nodes with a pull request (SECURITY.md).\n\n", info.FullName)
		return nil
	}
	files, err := g.workflows(ctx, info.DefaultBranch)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s (%s)\n", info.FullName, info.DefaultBranch)
	if len(files) == 0 {
		fmt.Fprintf(out, "  no workflows\n\n")
		return nil
	}
	var changed []workflow
	moved := 0
	used := map[string]Rule{}
	for _, f := range files {
		newContent, uses := Rewrite(f.Content, o.Rules)
		for _, u := range uses {
			loc := fmt.Sprintf("%s:%d", f.Path, u.Line)
			switch {
			case u.Skip != "":
				fmt.Fprintf(out, "  %-44s left alone (%s)\n", loc, u.Skip)
			case u.To != nil:
				fmt.Fprintf(out, "  %-44s %s -> %s\n", loc, Describe(u.Labels), Describe(u.To))
				moved++
				used[Describe(u.Labels)+" -> "+Describe(u.To)] = Rule{From: u.Labels, To: u.To}
			default:
				fmt.Fprintf(out, "  %-44s %s\n", loc, Describe(u.Labels))
			}
		}
		if newContent != f.Content {
			changed = append(changed, workflow{Path: f.Path, Content: newContent})
		}
	}
	switch {
	case len(o.Rules) == 0:
		fmt.Fprintln(out)
		return nil
	case len(changed) == 0:
		fmt.Fprintf(out, "  nothing to change\n\n")
		return nil
	case !o.OpenPR:
		fmt.Fprintf(out, "  %d job(s) in %d file(s) would move; -open-pr opens a pull request\n\n", moved, len(changed))
		return nil
	}
	title := "ci: run jobs on self-hosted runners of ARSch"
	url, err := g.pullRequest(ctx, info.DefaultBranch, Branch, title, prBody(used, changed), changed)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "  pull request: %s\n\n", url)
	return nil
}

func prBody(moves map[string]Rule, files []workflow) string {
	keys := make([]string, 0, len(moves))
	for k := range moves {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("Moves jobs to self-hosted runners started by [Actions Runner Scheduler](https://arsch.dev) (ARSch).\n\n")
	b.WriteString("| `runs-on` before | after |\n|---|---|\n")
	for _, k := range keys {
		r := moves[k]
		fmt.Fprintf(&b, "| `%s` | `%s` |\n", Describe(r.From), Describe(r.To))
	}
	b.WriteString("\nFiles:\n\n")
	for _, f := range files {
		fmt.Fprintf(&b, "- `%s`\n", f.Path)
	}
	b.WriteString("\nMerge this once a node offers a class with these labels for this repository; until then the jobs wait in the queue.\n")
	b.WriteString("\n_Opened by `arsch -migrate`._\n")
	return b.String()
}
