package gitrepo

import (
	"context"
	"fmt"
	"strings"

	"github.com/lmarqs/git-relay/internal/relay"
)

// change is a path that differs between two trees.
type change struct {
	commit        string // "" for trees that are not those of a commit and its parent
	merge         bool   // whether commit has more than one parent
	path          string
	before, after side
	conflict      bool
}

// side is what one tree has at a path; the zero side is no file.
type side struct{ mode, object string }

const submoduleMode = "160000"

func sideOf(mode, object string) side {
	if mode == "000000" {
		return side{}
	}
	return side{mode, object}
}

// blob is "" for no file and for a submodule, whose object is a commit.
func (s side) blob() string {
	if s.mode == submoduleMode {
		return ""
	}
	return s.object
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
		"log", "-z", "--format=%H %P", "--raw", "--no-abbrev", "--no-renames",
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
// ":<mode> <mode> <object> <object> <status>", then its path. The ids of a commit
// and its parents stand before its changes.
func parseChanges(out string) ([]change, error) {
	var changes []change
	commit, merge := "", false
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		field := strings.TrimPrefix(fields[i], "\n")
		if !strings.HasPrefix(field, ":") {
			if ids := strings.Fields(field); len(ids) > 0 {
				commit, merge = ids[0], len(ids) > 2
			}
			continue
		}
		sides := strings.Fields(field)
		i++
		if len(sides) != 5 || i == len(fields) {
			return nil, fmt.Errorf("git printed a change that cannot be read: %q", field)
		}
		changes = append(changes, change{
			commit: commit, merge: merge, path: fields[i],
			before: sideOf(strings.TrimPrefix(sides[0], ":"), sides[2]), after: sideOf(sides[1], sides[3]),
		})
	}
	return changes, nil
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
