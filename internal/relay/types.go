// Package relay holds what git-relay decides: who may push what, how refs map to
// the upstream's, and what has to be vetted.
package relay

import "strings"

type Snapshot struct {
	Upstream                  string            // URL; "" when the repo has none
	Head                      string            // branch HEAD names, even if unborn
	Heads, Agents, Tags, Dolt map[string]string // upstream refs: short name -> object, which for a tag may be a tag object
	DoltPolicy                []string          // patterns that opt Dolt refs in
	ProtectedPaths            []string          // files and directories, from the root, that a push may not change
}

type View struct {
	Refs    map[string]string
	Head    string
	Skipped []string
}

type Update struct{ Ref, Old, New string } // "" means the ref does not exist

type Publication struct{ Ref, Old, New string } // Ref is the upstream's name

// Range is the commits of New that Except (refs or globs) does not reach.
type Range struct {
	New    string
	Except []string
}

// Revisions returns r as the arguments that make Git walk it.
func (r Range) Revisions() []string {
	args := []string{r.New, "--not"}
	for _, except := range r.Except {
		// --glob matches nothing when given an exact ref.
		if strings.ContainsAny(except, "*?[") {
			except = "--glob=" + except
		}
		args = append(args, except)
	}
	return args
}

// Merge brings New into the commit Into, both of a repository whose upstream has
// the commits that Upstream reach.
type Merge struct {
	New, Into string
	Upstream  []string
}

// Commit is one commit of a push. Parents counts them.
type Commit struct {
	ID, Author, Message string
	Parents             int
}

// File is a path that a push changes, with its size after the change, 0 when it is
// gone. Commit is "" for a change that only merging the branch would make.
// Path is the blob's ID for one that Git made by merging cleanly.
type File struct {
	Path, Commit string
	Size         int64
}

// Finding is one result of a check.
type Finding struct {
	ID      string `json:"id"`
	Rule    string `json:"rule"`
	Path    string `json:"path"`
	Commit  string `json:"commit"`
	Message string `json:"message"`
}

type Decision struct {
	Refusal string
	Vet     bool
	Publish *Publication
}
