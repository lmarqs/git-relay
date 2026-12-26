package main

import (
	"context"
	"strings"

	"github.com/lmarqs/worker/internal/gitrepo"
)

// syncRepos refreshes the repo that names holds or, when it is empty, every repo
// with an upstream. One that fails does not stop the others.
func syncRepos(ctx context.Context, s settings, names []string) int {
	failed := 0
	report := func(name string, err error) {
		failed = 1
		say("git-relay sync: %s: %s", name, strings.ReplaceAll(err.Error(), "\n", " "))
	}
	refreshOne := func(repo *gitrepo.Repo) {
		file, err := refresh(ctx, s, repo)
		if err != nil {
			report(fullName(repo), err)
			return
		}
		file.Close()
	}

	if len(names) > 0 {
		repo, err := gitrepo.Find(s.root, names[0])
		if err != nil {
			report(names[0], err)
			return failed
		}
		refreshOne(repo)
		return failed
	}

	repos, err := gitrepo.List(s.root)
	if err != nil {
		report(s.root, err)
		return failed
	}
	for _, repo := range repos {
		if ctx.Err() != nil {
			report(fullName(repo), ctx.Err())
			break
		}
		switch snapshot, err := repo.Snapshot(ctx); {
		case err != nil:
			report(fullName(repo), err)
		case snapshot.Upstream != "":
			refreshOne(repo)
		}
	}
	return failed
}
