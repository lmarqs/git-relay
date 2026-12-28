package gitrepo

import (
	"context"
	"slices"
	"strings"

	"github.com/lmarqs/git-relay/internal/relay"
)

// The blob at the root of a tree that makes its commit a Dolt store.
const doltManifest = "manifest"

// Commits returns the repository as relay.Commits. Git reads a push's quarantined
// objects through the environment it inherits from the hook.
func (r *Repo) Commits() relay.Commits { return commits{r} }

type commits struct{ repo *Repo }

func (c commits) Kind(ctx context.Context, object string) (relay.Kind, error) {
	objectType, err := c.repo.git(ctx, "cat-file", "-t", object)
	if err != nil || objectType != "commit\n" {
		return relay.NotCommit, err
	}
	entry, err := c.repo.git(ctx, "ls-tree", object, "--", doltManifest)
	if err != nil {
		return relay.NotCommit, err
	}
	// ls-tree prints "<mode> <type> <object>\t<path>".
	if fields := strings.Fields(entry); len(fields) > 1 && fields[1] == "blob" {
		return relay.DoltStore, nil
	}
	return relay.PlainCommit, nil
}

func (c commits) IsAncestor(ctx context.Context, old, new string) (bool, error) {
	_, err := c.repo.git(ctx, "merge-base", "--is-ancestor", old, new)
	if saidNo(err) {
		return false, nil
	}
	return err == nil, err
}

// Resolve excludes the boundary of r: the commits it leaves out that are parents
// of one it selects.
func (c commits) Resolve(ctx context.Context, r relay.Range) (relay.Range, error) {
	boundary, selected, err := c.boundary(ctx, "", r.Revisions()...)
	if err != nil {
		return relay.Range{}, err
	}
	// Git prints no boundary both when it selects nothing and when it leaves out
	// nothing.
	if !selected {
		boundary = []string{r.New}
	}
	return relay.Range{New: r.New, Except: boundary}, nil
}

// boundary walks revisions, given as arguments or on stdin, and returns the
// commits left out that are parents of those selected, and whether any is.
func (c commits) boundary(ctx context.Context, stdin string, revisions ...string) ([]string, bool, error) {
	list := c.repo.command(ctx, append([]string{"rev-list", "--boundary"}, revisions...)...)
	list.cmd.Stdin = strings.NewReader(stdin)
	out, err := list.run()
	if err != nil {
		return nil, false, err
	}
	var boundary []string
	for _, line := range strings.Fields(out) {
		if id, left := strings.CutPrefix(line, "-"); left {
			boundary = append(boundary, id)
		}
	}
	return boundary, out != "", nil
}

// mergeChanges returns what m changes in m.Into, except what comes from the
// upstream's own commits. A conflict comes from them when the side merged in is
// that of one of their merges.
func (c commits) mergeChanges(ctx context.Context, m relay.Merge) ([]change, error) {
	merged, ok, err := c.merge(ctx, m.Into, m.New)
	if err != nil || !ok {
		return nil, err
	}
	changes, err := c.changed(ctx, m.Into, merged.tree)
	if err != nil {
		return nil, err
	}
	changes = withConflicts(changes, merged.conflicts)
	if len(changes) == 0 {
		return nil, nil
	}
	upstream, inherited, err := c.mergeUpstream(ctx, m)
	if err != nil {
		return nil, err
	}
	differ, err := c.changed(ctx, upstream.tree, merged.tree)
	if err != nil {
		return nil, err
	}
	differs := map[string]bool{}
	for _, change := range differ {
		differs[change.path] = true
	}
	return slices.DeleteFunc(changes, func(change change) bool {
		// The markers of a conflict may name the commit, so its two files differ.
		conflict := withoutCommit(change.path, m.New)
		if side, ok := merged.conflicted[conflict]; ok {
			return slices.ContainsFunc(inherited, func(theirs merge) bool {
				their, ok := theirs.conflicted[conflict]
				return ok && their == side
			})
		}
		return !differs[change.path]
	}), nil
}

// withConflicts adds to changes the conflicts at other paths. Where the side merged
// in has a file in conflict, that file counts, not one with conflict markers.
func withConflicts(changes, conflicts []change) []change {
	changed := map[string]int{}
	for i, change := range changes {
		changed[change.path] = i
	}
	for _, conflict := range conflicts {
		if i, ok := changed[conflict.path]; !ok {
			changes = append(changes, conflict)
		} else if conflict.mergedIn != "" {
			changes[i].blob = conflict.blob
		}
	}
	return changes
}

// mergeUpstream merges into m.Into only the upstream's commits that m.New builds
// on. As in m.New, they come together first: one alone may change a file so much
// that Git no longer sees where the next one's edit of it belongs.
//
// inherited adds to that merge one of each commit alone: where two of them
// conflict, what they come to together has markers, which no pushed side has.
func (c commits) mergeUpstream(ctx context.Context, m relay.Merge) (upstream merge, inherited []merge, err error) {
	bases, err := c.upstreamBases(ctx, m)
	if err != nil {
		return merge{}, nil, err
	}
	unchanged := merge{tree: m.Into + "^{tree}"}
	if len(bases) == 0 {
		return unchanged, nil, nil
	}
	together := bases[0]
	for _, base := range bases[1:] {
		both, ok, err := c.merge(ctx, together, base)
		if err != nil {
			return merge{}, nil, err
		}
		if !ok {
			continue
		}
		commit, err := c.repo.git(ctx, "-c", "user.name=git-relay", "-c", "user.email=git-relay@localhost",
			"commit-tree", "-p", together, "-p", base, "-m", "merge", both.tree)
		if err != nil {
			return merge{}, nil, err
		}
		together = strings.TrimSpace(commit)
	}
	upstream, ok, err := c.merge(ctx, m.Into, together)
	if err != nil {
		return merge{}, nil, err
	}
	if !ok {
		return unchanged, nil, nil
	}
	inherited = []merge{upstream}
	if len(bases) > 1 {
		for _, base := range bases {
			alone, ok, err := c.merge(ctx, m.Into, base)
			if err != nil {
				return merge{}, nil, err
			}
			if ok {
				inherited = append(inherited, alone)
			}
		}
	}
	return upstream, inherited, nil
}

// merge is what Git makes of merging one commit into another. tree holds the files
// in conflict too, with or without conflict markers.
type merge struct {
	tree      string
	conflicts []change
	// conflicted holds, for the path of each conflict, withoutCommit, what the
	// side merged in has there.
	conflicted map[string]string
}

// merge is not ok when the two commits share no history.
func (c commits) merge(ctx context.Context, into, commit string) (merged merge, ok bool, err error) {
	if _, err := c.repo.git(ctx, "merge-base", into, commit); err != nil {
		if saidNo(err) {
			err = nil
		}
		return merge{}, false, err
	}
	out, err := c.repo.git(ctx,
		// What the server's config says must not hide a move.
		"-c", "merge.renames=true", "-c", "merge.directoryRenames=true", "-c", "merge.renameLimit=0",
		"merge-tree", "--write-tree", "-z", "--no-messages", into, commit)
	// 1 means conflicts.
	if err != nil && !saidNo(err) {
		return merge{}, false, err
	}
	fields := strings.Split(strings.TrimRight(out, "\x00"), "\x00")
	merged = merge{tree: fields[0], conflicts: parseConflicts(fields[1:]), conflicted: map[string]string{}}
	for _, conflict := range merged.conflicts {
		merged.conflicted[withoutCommit(conflict.path, commit)] = conflict.mergedIn
	}
	return merged, true, nil
}

// parseConflicts reads the "<mode> <object> <stage>\t<path>" of each side that has
// the path of a conflict. The last one counts: the side merged in, if it has it.
func parseConflicts(sides []string) []change {
	const baseStage, mergedInStage = "1", "3"
	var conflicts []change
	for _, side := range sides {
		entry, path, _ := strings.Cut(side, "\t")
		fields := strings.Fields(entry)
		conflict := change{path: path}
		if fields[2] != baseStage {
			conflict.blob = blobOf(fields[0], fields[1])
		}
		if fields[2] == mergedInStage {
			conflict.mergedIn = fields[0] + " " + fields[1]
		}
		if last := len(conflicts) - 1; last >= 0 && conflicts[last].path == path {
			conflicts[last] = conflict
		} else {
			conflicts = append(conflicts, conflict)
		}
	}
	return conflicts
}

// withoutCommit makes the names of one conflict equal in two merges. Where one
// side has a directory, Git moves the other's file aside, to <name>~<commit>.
func withoutCommit(name, commit string) string { return strings.Replace(name, "~"+commit, "~", 1) }

// changed returns the files that differ between two trees.
func (c commits) changed(ctx context.Context, from, to string) ([]change, error) {
	out, err := c.repo.git(ctx, "diff-tree", "-r", "-z", "--raw", "--no-abbrev", "--no-renames", "--ignore-submodules=none", from, to)
	if err != nil {
		return nil, err
	}
	return parseChanges(out)
}

// upstreamBases returns the upstream's commits that m.New builds on, without those
// that m.Into has already.
func (c commits) upstreamBases(ctx context.Context, m relay.Merge) ([]string, error) {
	bases, selected, err := c.boundary(ctx, m.New+"\n^"+strings.Join(m.Upstream, "\n^")+"\n", "--stdin")
	if err != nil {
		return nil, err
	}
	if !selected {
		bases = []string{m.New}
	}
	var missing []string
	for _, base := range bases {
		has, err := c.IsAncestor(ctx, base, m.Into)
		if err != nil {
			return nil, err
		}
		if !has {
			missing = append(missing, base)
		}
	}
	return missing, nil
}
