package main

import (
	"context"

	"github.com/lmarqs/git-relay/internal/gitrepo"
)

// policyFlags reads --add PATTERN and --remove PATTERN pairs.
func policyFlags(args []string) (add, remove []string, ok bool) {
	if len(args)%2 != 0 {
		return nil, nil, false
	}
	for i := 0; i < len(args); i += 2 {
		switch args[i] {
		case "--add":
			add = append(add, args[i+1])
		case "--remove":
			remove = append(remove, args[i+1])
		default:
			return nil, nil, false
		}
	}
	return add, remove, true
}

// editPolicy adds and removes publish patterns, all of them or none.
func editPolicy(ctx context.Context, s settings, name string, add, remove []string) int {
	held, err := gitrepo.ChangeSettings(ctx, s.root, gitrepo.SettingsWait)
	if err != nil {
		say("git-relay policy: %s: %s", name, oneLine(err))
		return 1
	}
	defer held.Close()

	repo, err := gitrepo.Find(s.root, name)
	if err == nil {
		err = repo.EditPolicy(ctx, add, remove)
	}
	if err != nil {
		say("git-relay policy: %s: %s", name, oneLine(err))
		return 1
	}
	return 0
}
