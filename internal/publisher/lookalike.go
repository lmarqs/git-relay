package publisher

import (
	"cmp"
	"fmt"
	"maps"
	"slices"

	"github.com/lmarqs/git-relay/internal/relay"
)

// lookalikes are the other refs that ref can mean to git push. It guesses them as
// it does for a short name, even when ref is written in full.
func lookalikes(ref string) []string {
	return []string{
		"refs/" + ref, "refs/tags/" + ref, "refs/heads/" + ref,
		"refs/remotes/" + ref, "refs/remotes/" + ref + "/HEAD",
	}
}

// confusion says which of pubs git cannot tell from a ref that exists, "" if none.
func confusion(pubs []relay.Publication, exists func(ref string) bool) string {
	for _, pub := range pubs {
		for _, lookalike := range lookalikes(pub.Ref) {
			if exists(lookalike) {
				return fmt.Sprintf("git cannot tell %s from %s", pub.Ref, lookalike)
			}
		}
	}
	return ""
}

// leases are the arguments that hold each of pubs to its Old, and the lookalikes
// of a deleted ref to not existing: git deletes one of those when the ref is gone.
func leases(pubs []relay.Publication) []string {
	expected := map[string]string{}
	for _, pub := range pubs {
		expected[pub.Ref] = pub.Old
	}
	for _, pub := range deletions(pubs) {
		for _, lookalike := range lookalikes(pub.Ref) {
			expected[lookalike] = ""
		}
	}
	// Git takes the first lease that matches, and a lease also matches the
	// lookalikes of its ref, whose names are all longer.
	longestFirst := func(a, b string) int { return cmp.Or(len(b)-len(a), cmp.Compare(a, b)) }
	var args []string
	for _, ref := range slices.SortedFunc(maps.Keys(expected), longestFirst) {
		args = append(args, "--force-with-lease="+ref+":"+expected[ref])
	}
	return args
}
