package main

import (
	"context"

	"github.com/lmarqs/git-relay/internal/gitrepo"
)

// policyFlags reads pairs of a flag and its value.
func policyFlags(args []string) (edit gitrepo.PolicyEdit, ok bool) {
	if len(args)%2 != 0 {
		return edit, false
	}
	flags := map[string]*[]string{
		"--add": &edit.Add, "--remove": &edit.Remove, "--protect": &edit.Protect, "--unprotect": &edit.Unprotect,
	}
	for i := 0; i < len(args); i += 2 {
		values, known := flags[args[i]]
		if !known {
			return edit, false
		}
		*values = append(*values, args[i+1])
	}
	return edit, true
}

func editPolicy(ctx context.Context, s settings, name string, edit gitrepo.PolicyEdit) int {
	held, err := gitrepo.ChangeSettings(ctx, s.root, gitrepo.SettingsWait)
	if err != nil {
		say("git-relay policy: %s: %s", name, oneLine(err))
		return 1
	}
	defer held.Close()

	repo, err := gitrepo.Find(s.root, name)
	if err == nil {
		err = repo.EditPolicy(ctx, edit)
	}
	if err != nil {
		say("git-relay policy: %s: %s", name, oneLine(err))
		return 1
	}
	return 0
}
