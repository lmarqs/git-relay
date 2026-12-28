package gitrepo

import (
	"context"
	"maps"
	"slices"
	"strconv"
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

func (c commits) HasOctopus(ctx context.Context, r relay.Range) (bool, error) {
	out, err := c.repo.git(ctx, append([]string{"rev-list", "--min-parents=3", "--max-count=1"}, r.Revisions()...)...)
	return err == nil && out != "", err
}

func (c commits) Touches(ctx context.Context, r relay.Range, paths []string) (string, error) {
	changes, err := c.logChanges(ctx, r, unlikeCleanMerge...)
	return firstTouched(paths, pathsOf(changes)), err
}

// firstTouched returns the first of paths that a change of names changes.
func firstTouched(paths, names []string) string {
	for _, path := range paths {
		if slices.ContainsFunc(names, func(name string) bool {
			// A submodule or a link above path decides what is at path.
			return name == path || strings.HasPrefix(name, path+"/") || strings.HasPrefix(path, name+"/")
		}) {
			return path
		}
	}
	return ""
}

func (c commits) MergeTouches(ctx context.Context, m relay.Merge, paths []string) (string, error) {
	changes, err := c.mergeChanges(ctx, m)
	return firstTouched(paths, pathsOf(changes)), err
}

func pathsOf(changes []change) []string {
	var paths []string
	for _, change := range changes {
		paths = append(paths, change.path)
	}
	return paths
}

// mergeChanges returns what m changes in m.Into, except what comes from the
// upstream's own commits.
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
	upstream, err := c.mergeUpstream(ctx, m)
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
		if conflict := withoutCommit(change.path, m.New); merged.conflicted[conflict] {
			return upstream.conflicted[conflict]
		}
		return !differs[change.path]
	}), nil
}

// withConflicts adds to changes the conflicts at other paths.
func withConflicts(changes, conflicts []change) []change {
	changed := map[string]bool{}
	for _, change := range changes {
		changed[change.path] = true
	}
	for _, conflict := range conflicts {
		if !changed[conflict.path] {
			changes = append(changes, conflict)
		}
	}
	return changes
}

// mergeUpstream merges into m.Into only the upstream's commits that m.New builds
// on. As in m.New, they come together first: one alone may change a file so much
// that Git no longer sees where the next one's edit of it belongs.
func (c commits) mergeUpstream(ctx context.Context, m relay.Merge) (merge, error) {
	bases, err := c.upstreamBases(ctx, m)
	if err != nil {
		return merge{}, err
	}
	if len(bases) == 0 {
		return merge{tree: m.Into + "^{tree}"}, nil
	}
	together := bases[0]
	conflicted := map[string]bool{}
	for _, base := range bases[1:] {
		both, ok, err := c.merge(ctx, together, base)
		if err != nil {
			return merge{}, err
		}
		if !ok {
			continue
		}
		maps.Copy(conflicted, both.conflicted)
		commit, err := c.repo.git(ctx, "-c", "user.name=git-relay", "-c", "user.email=git-relay@localhost",
			"commit-tree", "-p", together, "-p", base, "-m", "merge", both.tree)
		if err != nil {
			return merge{}, err
		}
		together = strings.TrimSpace(commit)
	}
	upstream, ok, err := c.merge(ctx, m.Into, together)
	if err != nil {
		return merge{}, err
	}
	if !ok {
		return merge{tree: m.Into + "^{tree}"}, nil
	}
	maps.Copy(upstream.conflicted, conflicted)
	return upstream, nil
}

// merge is what Git makes of merging one commit into another. tree holds the files
// in conflict too, with or without conflict markers.
type merge struct {
	tree       string
	conflicts  []change
	conflicted map[string]bool // the paths of conflicts, withoutCommit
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
	merged = merge{tree: fields[0], conflicts: parseConflicts(fields[1:]), conflicted: map[string]bool{}}
	for _, conflict := range merged.conflicts {
		merged.conflicted[withoutCommit(conflict.path, commit)] = true
	}
	return merged, true, nil
}

// parseConflicts reads the "<mode> <object> <stage>\t<path>" of each side that has
// the path of a conflict. The last one counts: the side merged in, if it has it.
func parseConflicts(sides []string) []change {
	const baseStage = "1"
	var conflicts []change
	for _, side := range sides {
		entry, path, _ := strings.Cut(side, "\t")
		fields := strings.Fields(entry)
		conflict := change{path: path}
		if fields[2] != baseStage {
			conflict.blob = blobOf(fields[0], fields[1])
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
	list := c.repo.command(ctx, "rev-list", "--boundary", "--stdin")
	list.cmd.Stdin = strings.NewReader(m.New + "\n^" + strings.Join(m.Upstream, "\n^") + "\n")
	out, err := list.run()
	if err != nil {
		return nil, err
	}
	bases := []string{m.New}
	if out != "" {
		bases = slices.DeleteFunc(strings.Fields(out), func(line string) bool { return line[0] != '-' })
	}
	var missing []string
	for _, base := range bases {
		base = strings.TrimPrefix(base, "-")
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

func (c commits) BlobOver(ctx context.Context, r relay.Range, bytes int64) (string, error) {
	objects, err := c.objects(ctx, r)
	if err != nil {
		return "", err
	}
	sizes, err := c.describe(ctx, objects)
	if err != nil {
		return "", err
	}
	blob, err := firstBlobOver(sizes, bytes)
	if err != nil || blob == "" {
		return "", err
	}
	return c.nameOf(ctx, r, blob)
}

// firstBlobOver reads "<type> <size> <object>" lines and returns the object of
// the first blob larger than bytes.
func firstBlobOver(sizes string, bytes int64) (string, error) {
	for _, line := range strings.Split(sizes, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "blob" {
			continue
		}
		size, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return "", err
		}
		if size > bytes {
			return fields[2], nil
		}
	}
	return "", nil
}

// nameOf names blob by its path in a commit of r, and by its object when no
// commit shows one, so that a blob found is never "".
func (c commits) nameOf(ctx context.Context, r relay.Range, blob string) (string, error) {
	changes, err := c.logChanges(ctx, r, "--diff-merges=separate")
	if err != nil {
		return "", err
	}
	for _, change := range changes {
		if change.blob == blob {
			return quotedIfUnusual(change.path), nil
		}
	}
	return blob, nil
}

// quotedIfUnusual returns path in Go's quoted form when it holds what that form
// escapes: a character that does not print, a quote or a backslash.
func quotedIfUnusual(path string) string {
	if quoted := strconv.Quote(path); quoted != `"`+path+`"` {
		return quoted
	}
	return path
}
