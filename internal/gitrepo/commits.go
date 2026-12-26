package gitrepo

import (
	"context"
	"strconv"
	"strings"

	"github.com/lmarqs/worker/internal/relay"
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
	out, err := c.repo.git(ctx, append([]string{"rev-list", "--min-parents=3", "--max-count=1"}, revisions(r)...)...)
	return err == nil && out != "", err
}

func (c commits) Touches(ctx context.Context, r relay.Range, dir string) (bool, error) {
	// remerge shows a merge only where it differs from a clean one; -z keeps
	// names Git would otherwise quote.
	args := []string{
		"-c", "log.showRoot=true",
		// A security rule: with rename detection the clean merge carries an edit
		// or a new file of an old path into a directory the upstream moved it to,
		// so a worker could change dir with no commit or resolution that names it.
		"-c", "merge.renames=false",
		"log", "-z", "--format=", "--name-only", "--no-renames", "--diff-merges=remerge",
	}
	out, err := c.repo.git(ctx, append(args, revisions(r)...)...)
	if err != nil {
		return false, err
	}
	for _, name := range strings.Split(out, "\x00") {
		if strings.HasPrefix(name, dir+"/") {
			return true, nil
		}
	}
	return false, nil
}

func (c commits) BlobOver(ctx context.Context, r relay.Range, bytes int64) (string, error) {
	objects, err := c.repo.git(ctx, append([]string{"rev-list", "--objects"}, revisions(r)...)...)
	if err != nil {
		return "", err
	}
	describe := c.repo.command(ctx, "cat-file", "--batch-check=%(objecttype) %(objectsize) %(objectname) %(rest)")
	describe.cmd.Stdin = strings.NewReader(objects)
	sizes, err := describe.run()
	if err != nil {
		return "", err
	}
	return firstBlobOver(sizes, bytes)
}

// firstBlobOver reads "<type> <size> <object> <path>" lines and names the first
// blob larger than bytes, by its object when Git gave no path, so that a blob
// found is never "".
func firstBlobOver(sizes string, bytes int64) (string, error) {
	for _, line := range strings.Split(sizes, "\n") {
		fields := strings.SplitN(line, " ", 4)
		if fields[0] != "blob" {
			continue
		}
		size, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return "", err
		}
		if size <= bytes {
			continue
		}
		if fields[3] == "" {
			return fields[2], nil
		}
		return fields[3], nil
	}
	return "", nil
}

// revisions returns r as the arguments that make Git walk it.
func revisions(r relay.Range) []string {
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
