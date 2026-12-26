package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/lmarqs/worker/internal/gitrepo"
	"github.com/lmarqs/worker/internal/publisher"
	"github.com/lmarqs/worker/internal/relay"
)

// status prints a switched repo's publish patterns, when it was last refreshed
// and how its refs compare with what the upstream has.
func status(ctx context.Context, s settings, name string) int {
	held, err := shareSettings(ctx, s)
	if err != nil {
		say("git-relay status: %s: %s", name, oneLine(err))
		return 1
	}
	defer held.Close()

	repo, err := gitrepo.Find(s.root, name)
	if err == nil {
		var relayed bool
		if relayed, err = repo.Relayed(ctx); err == nil && !relayed {
			say("%s is not switched to git-relay", fullName(repo))
			return 1
		}
	}
	if err == nil {
		err = printStatus(ctx, s, repo)
	}
	if err != nil {
		say("git-relay status: %s: %s", name, oneLine(err))
		return 1
	}
	return 0
}

func printStatus(ctx context.Context, s settings, repo *gitrepo.Repo) error {
	snapshot, err := repo.Snapshot(ctx)
	if err != nil {
		return err
	}
	for _, pattern := range snapshot.DoltPolicy {
		fmt.Println("allow", pattern)
	}
	last := "never"
	if at, ok := repo.RefreshedAt(); ok {
		last = at.UTC().Format(time.RFC3339)
	}
	fmt.Println("last refresh:", last)
	if snapshot.Upstream == "" {
		return nil
	}

	file, err := repo.OpenLock()
	if err != nil {
		return err
	}
	// Not before the lock is taken: once ctx has ended, lock's goroutine may
	// still be using the file, and the process is about to end.
	if err := lock(ctx, file); err != nil {
		return err
	}
	defer file.Close()
	repo.LimitFetch(s.fetchTimeout)
	client := publisher.Client{Socket: s.socket}
	snapshot, err = repo.Mirror(client.ReadToken).Fetch(ctx)
	if errors.Is(err, relay.ErrUnreachable) {
		say("git-relay status: %s: comparing with the last fetch: %s", fullName(repo), oneLine(err))
		snapshot, err = repo.Snapshot(ctx)
	}
	if err != nil {
		return err
	}
	same, err := repo.Compare(ctx, relay.ViewOf(snapshot))
	if err != nil {
		return err
	}
	for _, ref := range slices.Sorted(maps.Keys(same)) {
		verdict := "differs"
		if same[ref] {
			verdict = "same"
		}
		fmt.Println(verdict, ref)
	}
	return nil
}
