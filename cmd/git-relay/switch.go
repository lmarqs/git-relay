package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/publisher"
)

// switchRepo hands a repo to git-relay, or back to the Bash server.
func switchRepo(ctx context.Context, s settings, name string, on bool) int {
	held, err := gitrepo.ChangeSettings(ctx, s.root, gitrepo.SettingsWait)
	if err != nil {
		say("git-relay switch: %s: %s", name, oneLine(err))
		return 1
	}
	defer held.Close()

	var kept []gitrepo.Kept
	repo, err := gitrepo.Find(s.root, name)
	if err == nil {
		repo.LimitFetch(s.fetchTimeout)
		repo.UsePublisherState(s.bashPublisherState)
		client := publisher.Client{Socket: s.socket}
		if on {
			kept, err = repo.SwitchOn(ctx, client.ReadToken)
		} else {
			err = repo.SwitchOff(ctx, client.ReadToken)
		}
	}
	if err != nil {
		say("git-relay switch: %s: %s", name, oneLine(err))
		return 1
	}
	for _, k := range kept {
		fmt.Printf("%s: kept %s as %s\n", fullName(repo), k.Ref, k.Legacy)
	}
	if on {
		fmt.Println(fullName(repo), "is switched to git-relay")
	} else {
		fmt.Println(fullName(repo), "is served by the Bash server")
		warnOfLostProtection(ctx, repo)
	}
	return 0
}

func warnOfLostProtection(ctx context.Context, repo *gitrepo.Repo) {
	switch paths, err := repo.ProtectedBeyondDefault(ctx); {
	case err != nil:
		say("git-relay switch: %s: read the protected paths: %s", fullName(repo), oneLine(err))
	case len(paths) > 0:
		say("git-relay switch: %s: no longer protected, because the Bash server ignores the setting: %s",
			fullName(repo), strings.Join(paths, ", "))
	}
}
