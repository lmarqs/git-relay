package gitrepo

import (
	"context"
	"fmt"
	"strings"

	"github.com/lmarqs/git-relay/internal/relay"
)

// change is a path that differs between two trees.
type change struct {
	commit string // "" for trees that are not those of a commit and its parent
	path   string
	blob   string // what is there after the change, "" for no file
	// Of a conflict: the "<mode> <object>" of the side merged in, "" when it has
	// no such path. Otherwise blob is that side's.
	mergedIn string
}

// unlikeCleanMerge has logChanges show a merge only where it differs from a clean
// one. For a merge of more than two parents Git prints a warning in its place.
var unlikeCleanMerge = []string{"--diff-merges=remerge", "--max-parents=2"}

// logChanges returns what the commits of r change, the newest first. options says
// which commits, and what a merge is compared with.
func (c commits) logChanges(ctx context.Context, r relay.Range, options ...string) ([]change, error) {
	args := []string{
		"-c", "log.showRoot=true",
		// It would print a signature's check before the commit's first name.
		"-c", "log.showSignature=false",
		// A security rule: with rename detection the clean merge carries an edit
		// or a new file of an old path into a directory the upstream moved it to,
		// so a worker could change paths with no commit or resolution that names it.
		"-c", "merge.renames=false",
		"log", "-z", "--format=%H", "--raw", "--no-abbrev", "--no-renames",
		// The server's own config could otherwise hide a changed submodule.
		"--ignore-submodules=none",
	}
	out, err := c.repo.git(ctx, append(append(args, options...), r.Revisions()...)...)
	if err != nil {
		return nil, err
	}
	return parseChanges(out)
}

// parseChanges reads what Git prints with --raw -z: each change is
// ":<mode> <mode> <object> <object> <status>", then its path. The id of a commit
// stands before its changes.
func parseChanges(out string) ([]change, error) {
	var changes []change
	commit := ""
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		field := strings.TrimPrefix(fields[i], "\n")
		if !strings.HasPrefix(field, ":") {
			commit = field
			continue
		}
		sides := strings.Fields(field)
		i++
		if len(sides) != 5 || i == len(fields) {
			return nil, fmt.Errorf("git printed a change that cannot be read: %q", field)
		}
		changes = append(changes, change{commit: commit, path: fields[i], blob: blobOf(sides[1], sides[3])})
	}
	return changes, nil
}

// blobOf returns object, or "" when mode is that of a missing file or a submodule.
func blobOf(mode, object string) string {
	if mode == "000000" || mode == "160000" {
		return ""
	}
	return object
}

// objects lists the objects that r reaches, one per line.
func (c commits) objects(ctx context.Context, r relay.Range) (string, error) {
	return c.repo.git(ctx, append([]string{"rev-list", "--objects", "--no-object-names"}, r.Revisions()...)...)
}

// describe returns a line "<type> <size> <object>" for each line of objects.
func (c commits) describe(ctx context.Context, objects string) (string, error) {
	describe := c.repo.command(ctx, "cat-file", "--buffer", "--batch-check=%(objecttype) %(objectsize) %(objectname)")
	describe.cmd.Stdin = strings.NewReader(objects)
	return describe.run()
}
