package main

import (
	"context"
	"fmt"

	"github.com/lmarqs/worker/internal/gitrepo"
	"github.com/lmarqs/worker/internal/publisher"
)

// switchRepo hands a repo to git-relay, or back to the Bash server.
func switchRepo(ctx context.Context, s settings, name string, on bool) int {
	held, err := changeSettings(ctx, s)
	if err != nil {
		say("git-relay switch: %s: %s", name, oneLine(err))
		return 1
	}
	defer held.Close()

	repo, err := gitrepo.Find(s.root, name)
	if err == nil {
		repo.LimitFetch(s.fetchTimeout)
		client := publisher.Client{Socket: s.socket}
		if on {
			err = repo.SwitchOn(ctx, client.ReadToken)
		} else {
			err = repo.SwitchOff(ctx, client.ReadToken)
		}
	}
	if err != nil {
		say("git-relay switch: %s: %s", name, oneLine(err))
		return 1
	}
	if on {
		fmt.Println(fullName(repo), "is switched to git-relay")
	} else {
		fmt.Println(fullName(repo), "is served by the Bash server")
	}
	return 0
}
