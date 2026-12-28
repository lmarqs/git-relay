package relay

import "strings"

// BranchPrefix is what the branches pushed here have before their name upstream,
// which clients do not see: relay.branchPrefix of the settings. "" is for none.
type BranchPrefix string

// DefaultBranchPrefix keeps the branches pushed apart from the upstream's own.
const DefaultBranchPrefix BranchPrefix = "agents/"

// split parts the upstream's branches, name to object, into its own and those
// pushed here, under the names that clients see.
func (p BranchPrefix) split(branches map[string]string) (own, pushed map[string]string) {
	own, pushed = map[string]string{}, map[string]string{}
	for name, object := range branches {
		if shown, below := p.shown(name); below {
			pushed[shown] = object
		} else {
			own[name] = object
		}
	}
	return own, pushed
}

// shown returns the name that clients see of the upstream's branch name, and whether
// it is one below the prefix. One that would be left with no name Git takes, as
// "bot-" and "bot-.x" would under the prefix "bot-", is not.
func (p BranchPrefix) shown(name string) (shown string, below bool) {
	shown, found := strings.CutPrefix(name, string(p))
	if !found || p == "" || shown == "" || strings.ContainsAny(shown[:1], "./") {
		return name, false
	}
	return shown, true
}

// upstream returns the name upstream of the branch that clients see as shown, which
// need not be among the upstream's branches yet. One of the upstream's own hides the
// one pushed here.
func (p BranchPrefix) upstream(shown string, branches map[string]string) string {
	_, exists := branches[shown]
	if _, below := p.shown(shown); exists && !below {
		return shown
	}
	return string(p) + shown
}
