package gitrepo

import (
	"context"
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
	// remerge shows a merge only where it differs from a clean one; -z keeps
	// names Git would otherwise quote.
	args := []string{
		"-c", "log.showRoot=true",
		// It would print a signature's check before the commit's first name.
		"-c", "log.showSignature=false",
		// A security rule: with rename detection the clean merge carries an edit
		// or a new file of an old path into a directory the upstream moved it to,
		// so a worker could change paths with no commit or resolution that names it.
		"-c", "merge.renames=false",
		"log", "-z", "--format=", "--name-only", "--no-renames", "--diff-merges=remerge",
		// The server's own config could otherwise hide a changed submodule.
		"--ignore-submodules=none",
	}
	out, err := c.repo.git(ctx, append(args, r.Revisions()...)...)
	if err != nil {
		return "", err
	}
	return firstTouched(paths, strings.Split(out, "\x00")), nil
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
	merged, ok, err := c.merge(ctx, m.Into, m.New)
	if err != nil || !ok {
		return "", err
	}
	changed, err := c.changed(ctx, m.Into, merged.tree)
	if err != nil {
		return "", err
	}
	names := append(changed, merged.conflicts...)
	if firstTouched(paths, names) == "" {
		return "", nil
	}
	upstream, err := c.mergeUpstream(ctx, m)
	if err != nil {
		return "", err
	}
	differ, err := c.changed(ctx, upstream.tree, merged.tree)
	if err != nil {
		return "", err
	}
	names = slices.DeleteFunc(names, func(name string) bool {
		// The markers of a conflict may name the commit, so its two files differ.
		if conflict := withoutCommit(name, m.New); slices.Contains(merged.conflicts, conflict) {
			return slices.Contains(upstream.conflicts, conflict)
		}
		return !slices.Contains(differ, name)
	})
	return firstTouched(paths, names), nil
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
	var conflicts []string
	for _, base := range bases[1:] {
		both, ok, err := c.merge(ctx, together, base)
		if err != nil {
			return merge{}, err
		}
		if !ok {
			continue
		}
		conflicts = append(conflicts, both.conflicts...)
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
	upstream.conflicts = append(upstream.conflicts, conflicts...)
	return upstream, nil
}

// merge is what Git makes of merging one commit into another. tree holds the files
// in conflict too, with or without conflict markers. conflicts is withoutCommit.
type merge struct {
	tree      string
	conflicts []string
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
		"merge-tree", "--write-tree", "-z", "--name-only", "--no-messages", into, commit)
	// 1 means conflicts.
	if err != nil && !saidNo(err) {
		return merge{}, false, err
	}
	fields := strings.Split(strings.TrimRight(out, "\x00"), "\x00")
	merged = merge{tree: fields[0]}
	for _, name := range fields[1:] {
		merged.conflicts = append(merged.conflicts, withoutCommit(name, commit))
	}
	return merged, true, nil
}

// withoutCommit makes the names of one conflict equal in two merges. Where one
// side has a directory, Git moves the other's file aside, to <name>~<commit>.
func withoutCommit(name, commit string) string { return strings.Replace(name, "~"+commit, "~", 1) }

// changed names the files that differ between two trees.
func (c commits) changed(ctx context.Context, from, to string) ([]string, error) {
	out, err := c.repo.git(ctx, "diff-tree", "-r", "-z", "--name-only", "--no-renames", "--ignore-submodules=none", from, to)
	return slices.DeleteFunc(strings.Split(out, "\x00"), func(name string) bool { return name == "" }), err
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
	objects, err := c.repo.git(ctx, append([]string{"rev-list", "--objects", "--no-object-names"}, r.Revisions()...)...)
	if err != nil {
		return "", err
	}
	describe := c.repo.command(ctx, "cat-file", "--batch-check=%(objecttype) %(objectsize) %(objectname)")
	describe.cmd.Stdin = strings.NewReader(objects)
	sizes, err := describe.run()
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
	// -z keeps a name whole, which rev-list cuts at a newline. A blob that only a
	// merge resolution adds is in no diff without --diff-merges.
	args := []string{
		"-c", "log.showRoot=true", "-c", "log.showSignature=false",
		"log", "-z", "--format=", "--raw", "--no-abbrev", "--no-renames", "--diff-merges=separate",
	}
	out, err := c.repo.git(ctx, append(args, r.Revisions()...)...)
	if err != nil {
		return "", err
	}
	// Each change is ":<mode> <mode> <object> <object> <status>", then its path.
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if strings.Fields(fields[i])[3] == blob {
			return quotedIfUnusual(fields[i+1]), nil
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
