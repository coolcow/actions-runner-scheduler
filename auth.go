package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/coolcow/actions-runner-scheduler/internal/config"
	"github.com/coolcow/actions-runner-scheduler/internal/ghapp"
)

// signIn is how the scheduler signs in to GitHub: as a GitHub App whose key is on this machine,
// as the overview's GitHub App with tokens the overview hands out, or with a personal access
// token. A nil signIn reads with the tokens of the variables only.
type signIn struct {
	token  string        // personal access token of the scale sets
	app    *ghapp.App    // the app's key is here
	broker *ghapp.Broker // the overview holds the key
}

// newSignIn reads how host.json signs in. Without key, as for -check without a catalog,
// nothing is read and nothing is checked.
func newSignIn(host *config.Host, key bool) (*signIn, error) {
	if !key {
		return &signIn{}, nil
	}
	a := host.GitHubApp
	switch {
	case a != nil && a.ViaOverview:
		u, err := ghapp.TokenURL(host.Report.URL)
		if err != nil {
			return nil, err
		}
		t := os.Getenv(host.Report.TokenEnv)
		if t == "" {
			return nil, fmt.Errorf("githubApp.viaOverview signs in with the report token: environment variable %s is empty", host.Report.TokenEnv)
		}
		return &signIn{broker: &ghapp.Broker{URL: u, HostToken: t}}, nil
	case a != nil:
		app, err := loadApp(host)
		if err != nil {
			return nil, err
		}
		return &signIn{app: app}, nil
	}
	token := os.Getenv(host.TokenEnv)
	if token == "" && host.AllCoordinated() {
		// The coordinator registers the runners; reads at GitHub (overrides, update) bring
		// their own token.
		return &signIn{}, nil
	}
	if token == "" {
		return nil, fmt.Errorf("environment variable %s is empty: set it to a token, or sign in as a GitHub App (githubApp in host.json)", host.TokenEnv)
	}
	return &signIn{token: token}, nil
}

// loadApp reads the GitHub App of host.json (docs/configuration.md "GitHub App"). It finds the app's
// installation later, through the first repository it needs.
func loadApp(host *config.Host) (*ghapp.App, error) {
	a := host.GitHubApp
	key, err := os.ReadFile(legacyPath(a.PrivateKeyFile))
	if err != nil {
		return nil, fmt.Errorf("githubApp.privateKeyFile: %w", err)
	}
	app, err := ghapp.New(a.ClientID, a.InstallationID, key)
	if err != nil {
		return nil, err
	}
	switch {
	case len(host.Classes) > 0:
		app.Repo = host.Classes[0].Repo
	case host.Catalog != nil:
		app.Repo = host.Catalog.Repo
	}
	return app, nil
}

// describe names the way of signing in, for the log.
func (s *signIn) describe() string {
	switch {
	case s.broker != nil:
		return "as the overview's GitHub App, with tokens from " + s.broker.URL
	case s.app != nil:
		return "as the GitHub App " + s.app.ClientID
	case s.token == "":
		return "not at all: the coordinator registers the runners"
	}
	return "with a personal access token"
}

// reader is what a read of repo (owner/repo) at GitHub signs in with (overrides, catalog,
// update source): the token in env when it is set, else the app's installation tokens or the
// overview's tokens for reading.
func (s *signIn) reader(env, repo string) (string, func(context.Context) (string, error)) {
	t := os.Getenv(env)
	switch {
	case t != "" || s == nil:
		return t, nil
	case s.broker != nil:
		return "", s.broker.For(ghapp.PurposeRead, repo)
	case s.app != nil:
		return "", s.app.Token
	}
	return t, nil
}

// brokered stands in the scale set clients for the overview's token, which freshToken puts in
// its place on the way out.
const brokered = "token-from-the-overview"

// freshToken puts a current token from the overview into each request to GitHub that carries
// the stand-in: the scale set clients take one fixed token, the overview's last an hour.
type freshToken struct {
	base   http.RoundTripper
	tokens func(context.Context) (string, error)
}

func (f *freshToken) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("Authorization") != "Bearer "+brokered {
		return f.base.RoundTrip(req)
	}
	t, err := f.tokens(req.Context())
	if err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+t)
	return f.base.RoundTrip(r)
}

// CloseIdleConnections passes on to the transport below (github.resumed).
func (f *freshToken) CloseIdleConnections() {
	if c, ok := f.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// classRepos are the repositories of the host's classes as owner/repo.
func classRepos(host *config.Host) []string {
	var repos []string
	for _, c := range host.Classes {
		repos = append(repos, strings.Trim(strings.TrimPrefix(c.Repo, "https://github.com"), "/"))
	}
	return repos
}
