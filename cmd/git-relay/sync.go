package main

import (
	"context"
	"strings"

	"github.com/lmarqs/git-relay/internal/gitrepo"
)

// syncRepos refreshes the repo that names holds, or every one without a name.
// One that fails does not stop the others.
func syncRepos(ctx context.Context, s settings, names []string) int {
	failed := 0
	report := func(name string, err error) {
		failed = 1
		say("git-relay sync: %s: %s", name, oneLine(err))
	}
	held, err := gitrepo.ShareSettings(ctx, s.root)
	if err != nil {
		report(s.root, err)
		return failed
	}
	defer held.Close()

	var repos []*gitrepo.Repo
	if len(names) == 0 {
		if repos, err = gitrepo.List(s.root); err != nil {
			report(s.root, err)
		}
	}
	for _, name := range names {
		repo, err := gitrepo.Find(s.root, name)
		if err != nil {
			report(name, err)
			continue
		}
		repos = append(repos, repo)
	}
	for _, repo := range repos {
		if ctx.Err() != nil {
			report(fullName(repo), ctx.Err())
			break
		}
		lock, err := refresh(ctx, s, repo)
		if err != nil {
			report(fullName(repo), err)
			continue
		}
		lock.Close()
	}
	return failed
}

func oneLine(err error) string { return strings.ReplaceAll(err.Error(), "\n", " ") }
