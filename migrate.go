package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coolcow/arsch/internal/migrate"
)

// mapFlag collects the repeated -map rules.
type mapFlag []migrate.Rule

func (m *mapFlag) String() string { return "" }

func (m *mapFlag) Set(s string) error {
	r, err := migrate.ParseRule(s)
	if err != nil {
		return err
	}
	*m = append(*m, r)
	return nil
}

// runMigrate is -migrate: it shows, and with -open-pr proposes, the move of the repositories'
// jobs to the labels of ARSch classes. It needs no host.json; the token comes from GITHUB_TOKEN.
func runMigrate(repos string, rules []migrate.Rule, openPR bool) error {
	var list []string
	for _, r := range strings.Split(repos, ",") {
		if r = strings.TrimSpace(r); r != "" {
			list = append(list, r)
		}
	}
	return migrate.Run(context.Background(), migrate.Options{
		Repos:  list,
		Rules:  rules,
		OpenPR: openPR,
		Token:  os.Getenv("GITHUB_TOKEN"),
		HTTP:   &http.Client{Timeout: 30 * time.Second},
	}, os.Stdout)
}
