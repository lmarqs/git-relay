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
	names := strings.Split(out, "\x00")
	for _, path := range paths {
		if slices.ContainsFunc(names, func(name string) bool {
			// A submodule or a link above path decides what is at path.
			return name == path || strings.HasPrefix(name, path+"/") || strings.HasPrefix(path, name+"/")
		}) {
			return path, nil
		}
	}
	return "", nil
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
