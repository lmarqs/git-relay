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
	const format = "%H%x00%P%x00%an <%ae>%x00%B"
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
		list = append(list, relay.Commit{
			ID:      commit[0],
			Parents: len(strings.Fields(commit[1])),
			Author:  validUTF8(commit[2]),
			Message: validUTF8(strings.TrimRight(commit[3], "\n")),
		})
	}
	return list, nil
}

// Files returns the paths that the commits of r change, a merge only where it
// differs from a clean one. A blob that r adds in no such place, as when Git joins
// two edits of a file, has its object's id for a path: its real path would say that
// the merge changed it.
func (c commits) Files(ctx context.Context, r relay.Range) ([]relay.File, error) {
	changes, err := c.logChanges(ctx, r, unlikeCleanMerge...)
	if err != nil {
		return nil, err
	}
	octopuses, err := c.logChanges(ctx, r, "--diff-merges=separate", "--min-parents=3")
	if err != nil {
		return nil, err
	}
	changes = append(changes, unique(octopuses)...)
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
	return filesOf(append(changes, unlisted...), sizes)
}

// MergeFiles returns the paths that m changes in m.Into, except for what comes from
// the upstream's own commits. A file in conflict has the size it has in m.New.
func (c commits) MergeFiles(ctx context.Context, m relay.Merge) ([]relay.File, error) {
	changes, err := c.mergeChanges(ctx, m)
	if err != nil || len(changes) == 0 {
		return nil, err
	}
	sizes, err := c.blobSizes(ctx, blobsOf(changes))
	if err != nil {
		return nil, err
	}
	return filesOf(changes, sizes)
}

// unlisted returns the blobs among objects that no change has.
func (c commits) unlisted(
	ctx context.Context, r relay.Range, objects []string, changes []change, sizes map[string]int64,
) ([]change, error) {
	listed := map[string]bool{}
	for _, change := range changes {
		listed[change.blob] = true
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
		addedBy[change.blob] = change.commit
	}
	var unlisted []change
	for _, blob := range blobs {
		unlisted = append(unlisted, change{commit: addedBy[blob], path: blob, blob: blob})
	}
	return unlisted, nil
}

// unique leaves out the repeats of a change, which a merge has for each parent.
func unique(changes []change) []change {
	seen := map[change]bool{}
	return slices.DeleteFunc(changes, func(change change) bool {
		repeated := seen[change]
		seen[change] = true
		return repeated
	})
}

// blobsOf returns the blobs of changes, one per line.
func blobsOf(changes []change) string {
	var blobs strings.Builder
	for _, change := range changes {
		if change.blob != "" {
			blobs.WriteString(change.blob + "\n")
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

func filesOf(changes []change, sizes map[string]int64) ([]relay.File, error) {
	var files []relay.File
	for _, change := range changes {
		size, known := sizes[change.blob]
		if !known && change.blob != "" {
			return nil, fmt.Errorf("the size of %s is not known", change.blob)
		}
		files = append(files, relay.File{Path: validUTF8(change.path), Commit: change.commit, Size: size})
	}
	return files, nil
}

// validUTF8 replaces each byte that is not UTF-8, where strings.ToValidUTF8
// replaces a run of them once.
func validUTF8(text string) string { return string([]rune(text)) }
