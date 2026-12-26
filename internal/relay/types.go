// Package relay holds what git-relay decides: who may push what, how refs map to
// the upstream's, and what has to be vetted.
package relay

type Snapshot struct {
	Upstream                  string            // URL; "" when the repo has none
	Head                      string            // branch HEAD names, even if unborn
	Heads, Agents, Tags, Dolt map[string]string // upstream refs: short name -> object, which for a tag may be a tag object
	DoltPolicy                []string          // patterns that opt Dolt refs in
}

type View struct {
	Refs                map[string]string
	Head                string
	DoltPolicy, Skipped []string
}

type Update struct{ Ref, Old, New string } // "" means the ref does not exist

type Publication struct{ Ref, Old, New string } // Ref is the upstream's name

// Range is the commits of New that Except (refs or globs) does not reach.
type Range struct {
	New    string
	Except []string
}

type Decision struct {
	Refusal string
	Vet     bool
	Publish *Publication
}
