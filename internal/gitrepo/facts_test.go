package gitrepo

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

func (v vetting) files(t *testing.T, r relay.Range) []relay.File {
	t.Helper()
	files, err := commits{v.repo}.Files(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func (v vetting) list(t *testing.T, r relay.Range) []relay.Commit {
	t.Helper()
	list, err := commits{v.repo}.List(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// mergeFiles returns what merging commit into the upstream's main changes.
func (v vetting) mergeFiles(t *testing.T, commit string) []relay.File {
	t.Helper()
	main := relaytest.Git(t, v.repo.Path(), "rev-parse", "refs/relay/heads/main")
	m := relay.Merge{New: commit, Into: main, Upstream: []string{main}}
	files, err := commits{v.repo}.MergeFiles(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// firstChanged returns the first of paths that files change. A submodule or a link
// above a path decides what is at it.
func firstChanged(files []relay.File, paths ...string) string {
	for _, path := range paths {
		if slices.ContainsFunc(files, func(f relay.File) bool {
			return f.Path == path || strings.HasPrefix(f.Path, path+"/") || strings.HasPrefix(path, f.Path+"/")
		}) {
			return path
		}
	}
	return ""
}

func firstOver(files []relay.File, limit int64) string {
	for _, file := range files {
		if file.Size > limit {
			return file.Path
		}
	}
	return ""
}

// head publishes the commit that is checked out.
func (v vetting) head(t *testing.T) string {
	t.Helper()
	id := v.work.Git(t, "rev-parse", "HEAD")
	v.publish(t, id)
	return id
}

// stage stages object at path, which the test's file system may not be able to hold.
func (v vetting) stage(t *testing.T, mode, object, path string) {
	t.Helper()
	v.work.Git(t, "update-index", "--add", "--cacheinfo", mode+","+object+","+path)
}

// rawCommit publishes a commit that git commit would not write.
func (v vetting) rawCommit(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "commit")
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	id := v.work.Git(t, "hash-object", "-t", "commit", "-w", file)
	v.publish(t, id)
	return id
}

func (v vetting) blob(t *testing.T, commit, path string) string {
	t.Helper()
	return v.work.Git(t, "rev-parse", commit+":"+path)
}

func TestFilesSizes(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	v.ref(t, "refs/relay/heads/main", v.commit(t, map[string]string{"changed": "1", "deleted": "1", "same": "1"}))
	v.work.Git(t, "rm", "--quiet", "deleted")
	v.stage(t, "160000", v.base, "submodule")
	v.work.Git(t, "commit", "--quiet", "-m", "first")
	first := v.head(t)
	second := v.commit(t, map[string]string{"added": "123", "changed": "12345", "empty": ""})

	got := v.files(t, toVet(mirrored, workerBranch, second))

	want := []relay.File{
		{Path: "added", Commit: second, Size: 3},
		{Path: "changed", Commit: second, Size: 5},
		{Path: "empty", Commit: second},
		{Path: "submodule", Commit: second},
		{Path: "deleted", Commit: first},
		{Path: "submodule", Commit: first},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Files = %+v, want %+v", got, want)
	}
}

func TestFilesKeepsAPathThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	readme := v.blob(t, v.base, "readme")
	v.stage(t, "100644", readme, ".github/\xff")
	v.stage(t, "100644", readme, ".github/a\xfe\xffb")
	v.work.Git(t, "commit", "--quiet", "-m", "change")
	tip := v.head(t)
	want := []string{".github/a\uFFFD\uFFFDb", ".github/\uFFFD"}

	for name, files := range map[string][]relay.File{
		"Files":      v.files(t, toVet(mirrored, workerBranch, tip)),
		"MergeFiles": v.mergeFiles(t, tip),
	} {
		var got []string
		for _, file := range files {
			got = append(got, file.Path)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestFilesHasABlobThatALaterCommitRemoves(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	added := v.commit(t, map[string]string{"big.bin": zeros(blobLimit + 1)})
	v.work.Git(t, "rm", "--quiet", "big.bin")
	tip := v.commit(t, nil)

	got := v.files(t, toVet(mirrored, workerBranch, tip))

	want := []relay.File{{Path: "big.bin", Commit: tip}, {Path: "big.bin", Commit: added, Size: blobLimit + 1}}
	if !slices.Equal(got, want) {
		t.Errorf("Files = %+v, want %+v", got, want)
	}
}

// Git joins the two sides' edits of one file, so its content is new although the
// merge differs in nothing from a clean one.
func TestFilesHasABlobThatOnlyACleanMergeMakes(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	half := strings.Repeat("line\n", blobLimit/2/5+1)
	const file = ".github/notes"
	fork := v.commit(t, map[string]string{file: "a\nb\nc\nd\ne\nf\ng\n"})
	above := v.commit(t, map[string]string{file: half + "a\nb\nc\nd\ne\nf\ng\n"})
	v.ref(t, "refs/relay/heads/main", above)
	v.checkout(t, fork)
	below := v.commit(t, map[string]string{file: "a\nb\nc\nd\ne\nf\ng\n" + half})
	v.ref(t, "refs/relay/heads/develop", below)
	v.work.Git(t, "merge", "--quiet", "--no-ff", "-m", "merge", above)
	merge := v.head(t)
	tip := v.commit(t, map[string]string{"f": "1"})
	r := toVet(mirrored, workerBranch, tip)
	blob := v.blob(t, merge, file)

	got := v.files(t, r)

	want := []relay.File{
		{Path: "f", Commit: tip, Size: 1},
		{Path: blob, Commit: merge, Size: int64(2*len(half) + 14)},
	}
	if !slices.Equal(got, want) {
		t.Errorf("Files = %+v, want %+v", got, want)
	}
	if touched := v.touches(t, r, ".github"); touched != "" {
		t.Errorf("a clean merge changes %q", touched)
	}
}

// Git compares no merge of more than two parents with a clean one.
func TestFilesOfAnOctopus(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	side := v.commit(t, map[string]string{"side": "s"})
	v.checkout(t, v.base)
	main := v.commit(t, map[string]string{".github/x.yml": "main's"})
	v.ref(t, "refs/relay/heads/main", main)
	octopus := func(tree string) string {
		id := v.work.Git(t, "commit-tree", "-m", "octopus", "-p", main, "-p", side, "-p", v.base, tree)
		v.publish(t, id)
		return id
	}
	v.checkout(t, main)
	edited := v.commit(t, map[string]string{".github/x.yml": "evil"})

	for name, tree := range map[string]string{
		"a change of its own": edited + "^{tree}",
		"one parent's old":    side + "^{tree}",
	} {
		files := v.files(t, toVet(mirrored, workerBranch, octopus(tree)))
		if firstChanged(files, ".github") == "" {
			t.Errorf("%s: Files = %+v, want .github", name, files)
		}
		for i, file := range files {
			if slices.Contains(files[:i], file) {
				t.Errorf("%s: %+v is there twice", name, file)
			}
		}
	}
}

func TestMergeFilesSizes(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	fork := v.commit(t, map[string]string{"ci.yml": "a\nb\nc\n", "both": "\x00", "gone": "1", "kept": "1", "text": "base\n"})
	v.work.Git(t, "mv", "ci.yml", "moved.yml")
	v.ref(t, "refs/relay/heads/main", v.commit(t, map[string]string{"both": "\x00main", "kept": "main's", "text": "main's\n"}))
	v.checkout(t, fork)
	v.work.Git(t, "rm", "--quiet", "gone", "kept")
	v.commit(t, map[string]string{"ci.yml": "a\nb\nc\nd\n", "both": "\x00branch's", "text": "topic\n"})
	v.stage(t, "160000", v.base, "submodule")
	v.work.Git(t, "commit", "--quiet", "-m", "submodule")

	got := v.mergeFiles(t, v.head(t))

	want := []relay.File{
		{Path: "gone"},
		{Path: "moved.yml", Size: 8},
		{Path: "submodule"},
		// Git marks the two edits in the file: the branch's own size counts, not that.
		{Path: "text", Size: 6},
		// Git cannot join the two sides of these: the branch's counts, unless it has none.
		{Path: "both", Size: 9},
		{Path: "kept", Size: 6},
	}
	if !slices.Equal(got, want) {
		t.Errorf("MergeFiles = %+v, want %+v", got, want)
	}
}

func TestListCommits(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	const author = "Relay Test <relay@example.test>"
	side := v.work.Commit(t, "side", map[string]string{"side": "s"})
	v.checkout(t, v.base)
	first := v.work.Commit(t, "first é\n\nA body,\nof two lines.", map[string]string{"f": "1"})
	v.work.Git(t, "merge", "--quiet", "--no-ff", "-m", "merge", side)
	merge := v.work.Git(t, "rev-parse", "HEAD")
	tip := v.rawCommit(t, "tree "+v.work.Git(t, "rev-parse", "HEAD^{tree}")+"\nparent "+merge+
		"\nauthor \xff\xfe <x@example.test> 4000000000 +0000\ncommitter c <c@example.test> 4000000000 +0000\n\n")

	got := v.list(t, toVet(mirrored, workerBranch, tip))

	want := []relay.Commit{
		{ID: tip, Author: "\uFFFD\uFFFD <x@example.test>", Parents: 1},
		{ID: merge, Author: author, Message: "merge", Parents: 2},
		{ID: first, Author: author, Message: "first é\n\nA body,\nof two lines.", Parents: 1},
		{ID: side, Author: author, Message: "side", Parents: 1},
	}
	byID := func(a, b relay.Commit) int { return strings.Compare(a.ID, b.ID) }
	if len(got) < 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("List = %+v, want the newest first: %+v", got, want)
	}
	// The two sides of the merge may be of the same second.
	slices.SortFunc(got, byID)
	slices.SortFunc(want, byID)
	if !slices.Equal(got, want) {
		t.Errorf("List = %+v, want %+v", got, want)
	}
	if none := v.list(t, toVet(mirrored, workerBranch, v.base)); len(none) != 0 {
		t.Errorf("List = %+v for a commit the upstream has", none)
	}
}

func TestListCountsTheParentsOfAnOctopus(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	a := v.commit(t, map[string]string{"a": "1"})
	b := v.commit(t, map[string]string{"b": "1"})
	octopus := v.work.Git(t, "commit-tree", "-m", "octopus", "-p", v.base, "-p", a, "-p", b, b+"^{tree}")
	v.publish(t, octopus)

	if got := v.list(t, toVet(mirrored, workerBranch, octopus)); got[0].ID != octopus || got[0].Parents != 3 {
		t.Errorf("List = %+v, want the octopus with 3 parents first", got)
	}
}

func TestFactsDoNotDependOnTheConfig(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	side := v.commit(t, map[string]string{"side": "s"})
	v.orphan(t, "other")
	v.commit(t, map[string]string{"dir/a": "é", "b": "2"})
	v.work.Git(t, "mv", "b", "c")
	v.commit(t, nil)
	v.work.Git(t, "merge", "--quiet", "--no-ff", "--allow-unrelated-histories", "-m", "é", side)
	tip := v.commit(t, map[string]string{"side": "changed"})
	r := toVet(mirrored, workerBranch, tip)
	facts := func() string { return fmt.Sprintf("%+v %+v %+v", v.list(t, r), v.files(t, r), v.mergeFiles(t, tip)) }
	want := facts()

	for _, setting := range [][2]string{
		{"log.showRoot", "false"}, {"log.showSignature", "true"}, {"log.diffMerges", "off"}, {"log.date", "iso"},
		{"log.decorate", "full"}, {"log.follow", "true"}, {"log.mailmap", "false"}, {"format.pretty", "fuller"},
		{"i18n.logOutputEncoding", "ISO-8859-1"}, {"color.ui", "always"}, {"core.abbrev", "7"}, {"core.quotePath", "true"},
		{"diff.renames", "copies"}, {"diff.ignoreSubmodules", "all"}, {"diff.relative", "true"}, {"diff.noprefix", "true"},
		{"merge.renames", "false"}, {"merge.directoryRenames", "false"}, {"merge.renameLimit", "1"},
	} {
		relaytest.Git(t, v.repo.Path(), "config", setting[0], setting[1])
		if got := facts(); got != want {
			t.Errorf("with %s: %s, want %s", setting, got, want)
		}
	}
}

func TestFactsReportGitFailure(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	ctx, facts := context.Background(), commits{v.repo}
	list := func(r relay.Range) error { _, err := facts.List(ctx, r); return err }
	files := func(r relay.Range) error { _, err := facts.Files(ctx, r); return err }
	mergeFiles := func(commit string) error {
		_, err := facts.MergeFiles(ctx, relay.Merge{New: commit, Into: v.base, Upstream: []string{v.base}})
		return err
	}
	tip := v.commit(t, map[string]string{"f": "1"})
	r, absent := toVet(mirrored, workerBranch, tip), toVet(mirrored, workerBranch, absentObject)
	if list(absent) == nil || files(absent) == nil || mergeFiles(absentObject) == nil {
		t.Error("no error for a commit that is missing")
	}

	for _, c := range []struct {
		subcommand string
		call       func() error
	}{
		{"log", func() error { return list(r) }},
		{"log", func() error { return files(r) }},
		{"rev-list", func() error { return files(r) }},
		{"cat-file", func() error { return files(r) }},
		{"merge-tree", func() error { return mergeFiles(tip) }},
		{"diff-tree", func() error { return mergeFiles(tip) }},
		{"rev-list", func() error { return mergeFiles(tip) }},
		{"cat-file", func() error { return mergeFiles(tip) }},
	} {
		if err := c.call(); err != nil {
			t.Fatalf("before %s fails: %v", c.subcommand, err)
		}
		working := v.repo.gitPath
		fakeGit(t, v.repo, on(c.subcommand, "exit 2"))
		if c.call() == nil {
			t.Errorf("no error when %s fails", c.subcommand)
		}
		v.repo.gitPath = working
	}
}
