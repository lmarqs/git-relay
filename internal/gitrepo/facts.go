package gitrepo

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/lmarqs/git-relay/internal/relay"
)

// List returns the commits of r, the newest first.
func (c commits) List(ctx context.Context, r relay.Range) ([]relay.Commit, error) {
	const format = "%H%x00%P%x00%an%x00%ae%x00%B"
	args := []string{"-c", "log.showSignature=false", "log", "-z", "--encoding=UTF-8", "--format=" + format}
	out, err := c.repo.git(ctx, append(args, r.Revisions()...)...)
	if err != nil || out == "" {
		return nil, err
	}
	fieldsPerCommit := strings.Count(format, "%x00") + 1
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(fields)%fieldsPerCommit != 0 {
		return nil, fmt.Errorf("git log printed %d fields, not %d for each commit", len(fields), fieldsPerCommit)
	}
	var list []relay.Commit
	for commit := range slices.Chunk(fields, fieldsPerCommit) {
		parents := []relay.CommitRef{}
		for _, parent := range strings.Fields(commit[1]) {
			parents = append(parents, relay.CommitRef{ID: parent})
		}
		list = append(list, relay.Commit{
			ID:      commit[0],
			Parents: parents,
			Author:  relay.Person{Name: validUTF8(commit[2]), Email: validUTF8(commit[3])},
			Message: validUTF8(strings.TrimRight(commit[4], "\n")),
		})
	}
	return list, nil
}

// Files returns the paths that the commits of r change, a merge only where it
// differs from a clean one. A blob that r adds in no such place, as when Git joins
// two edits of a file, has no path: its real one would say that the merge changed
// it.
func (c commits) Files(ctx context.Context, r relay.Range) ([]relay.File, error) {
	changes, err := c.logChanges(ctx, r, unlikeCleanMerge...)
	if err != nil {
		return nil, err
	}
	octopuses, err := c.logChanges(ctx, r, "--diff-merges=separate", "--min-parents=3")
	if err != nil {
		return nil, err
	}
	if changes, err = c.sinceFirstParent(ctx, r, append(changes, octopuses...)); err != nil {
		return nil, err
	}
	objects, err := c.objects(ctx, r)
	if err != nil {
		return nil, err
	}
	sizes, err := c.blobSizes(ctx, objects+blobsOf(changes))
	if err != nil {
		return nil, err
	}
	unlisted, err := c.unlisted(ctx, r, strings.Fields(objects), changes, sizes)
	if err != nil {
		return nil, err
	}
	files, err := filesOf(changes, relay.FromCommit, sizes)
	return append(files, unlisted...), err
}

// sinceFirstParent has the merges among changes start from what their first parent
// has. What Git compared a merge with may be gone, or be another parent, which
// gives a path once for each.
func (c commits) sinceFirstParent(ctx context.Context, r relay.Range, changes []change) ([]change, error) {
	if !slices.ContainsFunc(changes, func(change change) bool { return change.merge }) {
		return changes, nil
	}
	differ, err := c.logChanges(ctx, r, "--diff-merges=first-parent", "--merges")
	if err != nil {
		return nil, err
	}
	type place struct{ commit, path string }
	before := map[place]side{}
	for _, change := range differ {
		before[place{change.commit, change.path}] = change.before
	}
	seen := map[place]bool{}
	var since []change
	for _, change := range changes {
		if at := (place{change.commit, change.path}); change.merge {
			if seen[at] {
				continue
			}
			seen[at] = true
			var differs bool
			if change.before, differs = before[at]; !differs {
				change.before = change.after
			}
		}
		since = append(since, change)
	}
	return since, nil
}

// MergeFiles tries m and returns the paths it changes in m.Into, except for what
// comes from the upstream's own commits.
func (c commits) MergeFiles(ctx context.Context, m relay.Merge) (relay.Preview, error) {
	status, changes, err := c.mergeChanges(ctx, m)
	if err != nil || len(changes) == 0 {
		return relay.Preview{Status: status}, err
	}
	sizes, err := c.blobSizes(ctx, blobsOf(changes))
	if err != nil {
		return relay.Preview{}, err
	}
	files, err := filesOf(changes, relay.FromMergePreview, sizes)
	return relay.Preview{Status: status, Files: files}, err
}

// unlisted returns the blobs among objects that no change has.
func (c commits) unlisted(
	ctx context.Context, r relay.Range, objects []string, changes []change, sizes map[string]int64,
) ([]relay.File, error) {
	listed := map[string]bool{}
	for _, change := range changes {
		listed[change.after.blob()] = true
	}
	blobs := slices.DeleteFunc(objects, func(object string) bool {
		_, isBlob := sizes[object]
		return !isBlob || listed[object]
	})
	if len(blobs) == 0 {
		return nil, nil
	}
	merges, err := c.logChanges(ctx, r, "--diff-merges=separate", "--merges")
	if err != nil {
		return nil, err
	}
	addedBy := map[string]string{}
	for _, change := range merges {
		addedBy[change.after.blob()] = change.commit
	}
	var unlisted []relay.File
	for _, blob := range blobs {
		unlisted = append(unlisted, relay.File{
			Source: relay.FromCleanMerge,
			After:  relay.FileState{ID: blob, Size: sizes[blob]},
			Commit: relay.CommitRef{ID: addedBy[blob]},
		})
	}
	return unlisted, nil
}

// blobsOf returns the blobs of both sides of changes, one per line.
func blobsOf(changes []change) string {
	var blobs strings.Builder
	for _, change := range changes {
		for _, side := range []side{change.before, change.after} {
			if blob := side.blob(); blob != "" {
				blobs.WriteString(blob + "\n")
			}
		}
	}
	return blobs.String()
}

// blobSizes returns the size of each blob among objects, which are one per line.
func (c commits) blobSizes(ctx context.Context, objects string) (map[string]int64, error) {
	described, err := c.describe(ctx, objects)
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for line := range strings.Lines(described) {
		fields := strings.Fields(line)
		if fields[0] != "blob" {
			continue
		}
		if sizes[fields[2]], err = strconv.ParseInt(fields[1], 10, 64); err != nil {
			return nil, err
		}
	}
	return sizes, nil
}

func filesOf(changes []change, source string, sizes map[string]int64) ([]relay.File, error) {
	var files []relay.File
	for _, change := range changes {
		before, err := change.before.state(sizes)
		if err != nil {
			return nil, err
		}
		after, err := change.after.state(sizes)
		if err != nil {
			return nil, err
		}
		files = append(files, relay.File{
			Path: validUTF8(change.path), Source: source, Action: change.action(), Conflict: change.conflict,
			Before: before, After: after, Commit: relay.CommitRef{ID: change.commit},
		})
	}
	return files, nil
}

// action is "" for a file that neither side has: a merge can leave out one that
// only another parent has.
func (c change) action() string {
	switch had, has := c.before != (side{}), c.after != (side{}); {
	case had && has:
		return "update"
	case has:
		return "create"
	case had:
		return "delete"
	}
	return ""
}

func (s side) state(sizes map[string]int64) (relay.FileState, error) {
	state := relay.FileState{ID: s.object}
	switch s.mode {
	case "":
		return state, nil
	case submoduleMode:
		state.Type = "submodule"
		return state, nil
	case "120000":
		state.Type = "symlink"
	case "100644", "100755":
		state.Type, state.Executable = "file", s.mode == "100755"
	default:
		return state, fmt.Errorf("%s has the unknown mode %s", s.object, s.mode)
	}
	size, known := sizes[s.object]
	if !known {
		return state, fmt.Errorf("the size of %s is not known", s.object)
	}
	state.Size = size
	return state, nil
}

// validUTF8 replaces each byte that is not UTF-8, where strings.ToValidUTF8
// replaces a run of them once.
func validUTF8(text string) string { return string([]rune(text)) }
