// Package relay holds what git-relay decides: how a fetch or push is judged, how
// refs map to the upstream's, and what has to be vetted.
package relay

import (
	"context"
	"strings"
)

type Snapshot struct {
	Upstream                  string            // URL; "" when the repo has none
	Head                      string            // branch HEAD names, even if unborn
	Heads, Agents, Tags, Dolt map[string]string // upstream refs: short name -> object, which for a tag may be a tag object
	BranchPrefix              string            // the upstream's branches below it are Agents; "" for none
	// LocalHead is what Head holds in a repository without an upstream, which has
	// none of the upstream's refs above. "" when the branch is unborn or there is an upstream.
	LocalHead string
	// LocalRefs are the branches, tags and Dolt refs of a repository without an
	// upstream; nil when there is one.
	LocalRefs []string
}

// DefaultBranchPrefix keeps the branches pushed apart from the upstream's own.
const DefaultBranchPrefix = "agents/"

type View struct {
	Refs    map[string]string
	Head    string
	Skipped []string
}

type Update struct{ Ref, Old, New string } // "" means the ref does not exist

type Publication struct{ Ref, Old, New string } // Ref is the upstream's name

// Range is the commits of New that Except (object ids, refs or globs) does not reach.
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
	ID      string `json:"id"`
	Author  string `json:"author"`
	Message string `json:"message"`
	Parents int    `json:"parents"`
}

// File is a path that a push changes, with its size after the change, 0 when it is
// gone. Commit is "" for a change that only merging the branch would make.
// Path is the blob's ID for one that Git made by merging cleanly.
type File struct {
	Path   string `json:"path"`
	Commit string `json:"commit"`
	Size   int64  `json:"size"`
}

// Finding is one result of a check.
type Finding struct {
	ID      string `json:"id"`
	Rule    string `json:"rule"`
	Path    string `json:"path"`
	Commit  string `json:"commit"`
	Message string `json:"message"`
}

// Ask returns the reasons the policy's folder has to refuse input; none lets it
// go on.
type Ask func(ctx context.Context, folder string, input map[string]any) ([]string, error)

// RunChecks returns what each configured check found, by its name.
type RunChecks func(ctx context.Context, r Request) (map[string][]Finding, error)

// Request is what a check is told of the ref it looks at.
type Request struct{ Repo, Actor, Kind, Name, Target, Action, Revisions string }
