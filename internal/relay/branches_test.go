package relay

import (
	"maps"
	"testing"
)

func TestBranchPrefixSplitsAndMapsBack(t *testing.T) {
	all := []string{"agents/fix", "bot-", "bot--y", "bot-.topic", "bots/x", "main"}
	branches := map[string]string{}
	for _, name := range all {
		branches[name] = "object of " + name
	}
	for prefix, below := range map[BranchPrefix]map[string]string{
		"agents/": {"fix": "agents/fix"},
		"bots/":   {"x": "bots/x"},
		// "bot-" itself would be left with no name, "bot-.topic" with one Git refuses.
		"bot-": {"-y": "bot--y"},
		"":     {},
	} {
		wantOwn, wantPushed := maps.Clone(branches), map[string]string{}
		for shown, name := range below {
			delete(wantOwn, name)
			wantPushed[shown] = branches[name]
		}

		own, pushed := prefix.split(branches)

		if !maps.Equal(own, wantOwn) || !maps.Equal(pushed, wantPushed) {
			t.Errorf("under %q: split = %q and %q, want %q and %q", prefix, own, pushed, wantOwn, wantPushed)
		}
		for _, name := range all {
			shown, _ := prefix.shown(name)
			if got := prefix.upstream(shown, branches); got != name {
				t.Errorf("under %q: %q is shown as %q, which maps back to %q", prefix, name, shown, got)
			}
		}
	}
}

func TestBranchPrefixMapsWhatIsShownToTheUpstream(t *testing.T) {
	for name, c := range map[string]struct {
		prefix      BranchPrefix
		shown, want string
	}{
		"a new branch":                         {"agents/", "fix", "agents/fix"},
		"a new branch without a prefix":        {"", "fix", "fix"},
		"one of the upstream's own":            {"agents/", "main", "main"},
		"one of its own that hides an agent's": {"agents/", "both", "both"},
		"a name that has the prefix":           {"agents/", "agents/both", "agents/agents/both"},
	} {
		branches := map[string]string{"main": "m", "both": "b", "agents/both": "a"}
		if got := c.prefix.upstream(c.shown, branches); got != c.want {
			t.Errorf("%s: %q maps to %q, want %q", name, c.shown, got, c.want)
		}
	}
}
