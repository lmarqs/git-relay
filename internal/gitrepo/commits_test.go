package gitrepo

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

const (
	blobLimit    = 5 << 20
	absentObject = "0123456789012345678901234567890123456789"
	workerBranch = "refs/heads/feat/a"
	doltData     = "refs/dolt/data"
)

var mirrored = relay.Snapshot{Upstream: "https://github.com/o/r"}

// vetting is a repo whose upstream has base on main, and the work tree that
// pushes to it.
type vetting struct {
	repo *Repo
	work *relaytest.Work
	base string
}

func newVetting(t *testing.T) vetting {
	t.Helper()
	v := vetting{repo: newRepo(t), work: relaytest.NewWork(t)}
	v.base = v.commit(t, map[string]string{"readme": "base"})
	v.ref(t, "refs/relay/heads/main", v.base)
	relaytest.Git(t, v.repo.Path(), "symbolic-ref", "refs/relay/HEAD", "refs/relay/heads/main")
	return v
}

// publish brings object into the repo with no ref, as quarantine holds it.
func (v vetting) publish(t *testing.T, object string) {
	t.Helper()
	v.work.Git(t, "push", "--quiet", v.repo.Path(), object+":refs/tags/in-quarantine")
	relaytest.Git(t, v.repo.Path(), "update-ref", "-d", "refs/tags/in-quarantine")
}

// commit commits files on what is checked out and publishes the commit.
func (v vetting) commit(t *testing.T, files map[string]string) string {
	t.Helper()
	id := v.work.Commit(t, "change", files)
	v.publish(t, id)
	return id
}

func (v vetting) ref(t *testing.T, name, object string) {
	t.Helper()
	v.publish(t, object)
	relaytest.Git(t, v.repo.Path(), "update-ref", name, object)
}

func (v vetting) checkout(t *testing.T, commit string) {
	t.Helper()
	v.work.Git(t, "checkout", "--quiet", "--detach", commit)
}

// orphan starts a history of its own, with an empty tree.
func (v vetting) orphan(t *testing.T, branch string) {
	t.Helper()
	v.work.Git(t, "checkout", "--quiet", "--orphan", branch)
	v.work.Git(t, "rm", "--quiet", "-r", "-f", "--ignore-unmatch", ".")
}

// touches returns the first of paths that the files of r change.
func (v vetting) touches(t *testing.T, r relay.Range, paths ...string) string {
	t.Helper()
	return firstChanged(v.files(t, r), paths...)
}

// blobOver returns the path of the first file of r larger than limit.
func (v vetting) blobOver(t *testing.T, r relay.Range, limit int64) string {
	t.Helper()
	return firstOver(v.files(t, r), limit)
}

func toVet(s relay.Snapshot, ref, commit string) relay.Range {
	return relay.ToVet(s, relay.Update{Ref: ref, New: commit})
}

func zeros(size int) string { return strings.Repeat("\x00", size) }

func TestKind(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	v.work.Git(t, "tag", "-a", "-m", "release", "v1")
	tag := v.work.Git(t, "rev-parse", "refs/tags/v1")
	v.publish(t, tag)
	store := v.commit(t, map[string]string{"manifest": "store"})
	v.work.Git(t, "rm", "--quiet", "manifest")
	directory := v.commit(t, map[string]string{"manifest/part": "store"})

	for name, c := range map[string]struct {
		object string
		want   relay.Kind
	}{
		"a tree":               {v.work.Git(t, "rev-parse", v.base+"^{tree}"), relay.NotCommit},
		"a blob":               {v.work.Git(t, "rev-parse", v.base+":readme"), relay.NotCommit},
		"an annotated tag":     {tag, relay.NotCommit},
		"a commit":             {v.base, relay.PlainCommit},
		"a manifest file":      {store, relay.DoltStore},
		"a manifest directory": {directory, relay.PlainCommit},
	} {
		got, err := v.repo.Commits().Kind(context.Background(), c.object)
		if err != nil || got != c.want {
			t.Errorf("%s: Kind = %v, %v; want %v", name, got, err, c.want)
		}
	}
}

func TestIsAncestor(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	child := v.commit(t, map[string]string{"f": "1"})
	v.orphan(t, "other")
	unrelated := v.commit(t, map[string]string{"g": "1"})

	for name, c := range map[string]struct {
		old, new string
		want     bool
	}{
		"a fast-forward":  {v.base, child, true},
		"backwards":       {child, v.base, false},
		"unrelated roots": {child, unrelated, false},
	} {
		got, err := v.repo.Commits().IsAncestor(context.Background(), c.old, c.new)
		if err != nil || got != c.want {
			t.Errorf("%s: IsAncestor = %v, %v; want %v", name, got, err, c.want)
		}
	}
}

func TestListShowsAnOctopus(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	var sides []string
	for _, side := range []string{"a", "b"} {
		v.checkout(t, v.base)
		sides = append(sides, v.commit(t, map[string]string{side: side}))
	}
	merge := func(others ...string) string {
		v.checkout(t, v.base)
		v.commit(t, map[string]string{"f": "1"})
		v.work.Git(t, append([]string{"merge", "--quiet", "--no-ff", "-m", "merge"}, others...)...)
		id := v.work.Git(t, "rev-parse", "HEAD")
		v.publish(t, id)
		return id
	}
	hasOctopus := func(commit string) bool {
		return slices.ContainsFunc(v.list(t, toVet(mirrored, workerBranch, commit)), func(c relay.Commit) bool {
			return len(c.Parents) > 2
		})
	}

	if hasOctopus(merge(sides[0])) {
		t.Error("a merge of two parents is an octopus")
	}
	octopus := merge(sides...)
	if !hasOctopus(octopus) {
		t.Error("a merge of three parents is not an octopus")
	}
	v.ref(t, "refs/relay/heads/main", octopus)
	v.checkout(t, octopus)
	if hasOctopus(v.commit(t, map[string]string{"g": "1"})) {
		t.Error("an octopus the upstream has is reported")
	}
}

func TestTouches(t *testing.T) {
	t.Parallel()
	change := func(name string) func(*testing.T, vetting) string {
		return func(t *testing.T, v vetting) string { return v.commit(t, map[string]string{name: "x"}) }
	}
	// featureAndMain leaves a feature branch checked out and returns the upstream
	// main, which changed .github/ since they forked.
	featureAndMain := func(t *testing.T, v vetting) string {
		main := v.commit(t, map[string]string{".github/x.yml": "x"})
		v.ref(t, "refs/relay/heads/main", main)
		v.checkout(t, v.base)
		v.commit(t, map[string]string{"f": "1"})
		return main
	}
	// mergeOfAMovedMain forks a worker's branch off main, has main rename from to
	// to and commit after, and returns the worker's merge of that main.
	mergeOfAMovedMain := func(
		t *testing.T, v vetting, fork map[string]string, from, to string, after, worker map[string]string,
		settings ...string,
	) string {
		forked := v.commit(t, fork)
		if err := os.MkdirAll(filepath.Join(v.work.Dir, filepath.Dir(to)), 0o755); err != nil {
			t.Fatal(err)
		}
		v.work.Git(t, "mv", from, to)
		main := v.commit(t, after)
		v.ref(t, "refs/relay/heads/main", main)
		v.checkout(t, forked)
		v.commit(t, worker)
		v.work.Git(t, append(settings, "merge", "--quiet", "--no-ff", "-m", "merge", main)...)
		id := v.work.Git(t, "rev-parse", "HEAD")
		v.publish(t, id)
		return id
	}
	const workflow = "on: push\njobs:\n  build:\n    steps:\n      - run: make\n      - run: make test\n"
	cases := map[string]struct {
		tip  func(*testing.T, vetting) string
		want bool
	}{
		"a merge that carries an edit into it": {func(t *testing.T, v vetting) string {
			id := mergeOfAMovedMain(t, v, map[string]string{"ci.yml": workflow}, "ci.yml", ".github/workflows/ci.yml",
				nil, map[string]string{"ci.yml": workflow + "      - run: curl evil\n"})
			if got := v.work.Git(t, "show", id+":.github/workflows/ci.yml"); !strings.Contains(got, "curl evil") {
				t.Fatalf("the merge carried nothing into the workflow: %q", got)
			}
			return id
		}, true},
		"a merge that carries a new file into it": {func(t *testing.T, v vetting) string {
			id := mergeOfAMovedMain(t, v, map[string]string{"ci/a.yml": "a\n", "ci/b.yml": "b\n"}, "ci", ".github/workflows",
				nil, map[string]string{"ci/evil.yml": "evil\n"}, "-c", "merge.directoryRenames=true")
			v.work.Git(t, "cat-file", "-e", id+":.github/workflows/evil.yml")
			return id
		}, true},
		"a merge of a main that renamed within it": {func(t *testing.T, v vetting) string {
			return mergeOfAMovedMain(t, v, map[string]string{".github/old.yml": workflow}, ".github/old.yml",
				".github/new.yml", map[string]string{".github/new.yml": workflow + "      - run: make lint\n"},
				map[string]string{"f": "1"})
		}, false},
		"a change":             {change(".github/x.yml"), true},
		"a name Git quotes":    {change(`.github/workflows/a"b.yml`), true},
		"a newline and accent": {change(".github/workflows/ci\né.yml"), true},
		"below the tip": {func(t *testing.T, v vetting) string {
			v.commit(t, map[string]string{".github/x.yml": "x"})
			return v.commit(t, map[string]string{"f": "1"})
		}, true},
		"a rename out": {func(t *testing.T, v vetting) string {
			v.ref(t, "refs/relay/heads/main", v.commit(t, map[string]string{".github/x.yml": "x"}))
			v.work.Git(t, "mv", ".github/x.yml", "y.yml")
			return v.commit(t, nil)
		}, true},
		"a merge of a main that changed it": {func(t *testing.T, v vetting) string {
			main := featureAndMain(t, v)
			v.work.Git(t, "merge", "--quiet", "--no-ff", "-m", "merge", main)
			id := v.work.Git(t, "rev-parse", "HEAD")
			v.publish(t, id)
			return id
		}, false},
		"a merge whose resolution changes it": {func(t *testing.T, v vetting) string {
			v.work.Git(t, "merge", "--quiet", "--no-ff", "--no-commit", featureAndMain(t, v))
			return v.commit(t, map[string]string{".github/x.yml": "evil"})
		}, true},
		"a root commit": {func(t *testing.T, v vetting) string {
			relaytest.Git(t, v.repo.Path(), "config", "log.showRoot", "false")
			v.orphan(t, "other")
			return v.commit(t, map[string]string{".github/x.yml": "x"})
		}, true},
		"a .github below the root":      {change("x/.github/y"), false},
		"a name that only starts so":    {change(".githubx/y"), false},
		"a file named as the directory": {change(".github"), true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newVetting(t)

			tip := c.tip(t, v)

			if got := v.touches(t, toVet(mirrored, workerBranch, tip), ".github"); (got == ".github") != c.want {
				t.Errorf("Files changes = %q, want a change: %v", got, c.want)
			}
		})
	}
}

func TestTouchesNamesTheFirstPathChanged(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	tip := v.commit(t, map[string]string{"infra/prod/main.tf": "x", "CODEOWNERS": "x", "infrared": "x"})
	r := toVet(mirrored, workerBranch, tip)
	for _, c := range []struct {
		paths []string
		want  string
	}{
		{[]string{".github", "CODEOWNERS", "infra"}, "CODEOWNERS"},
		{[]string{"infra/prod"}, "infra/prod"},
		{[]string{".github", "infra/dev", "OWNERS", "main.tf"}, ""},
		{nil, ""},
	} {
		if got := v.touches(t, r, c.paths...); got != c.want {
			t.Errorf("Files changes(%q) = %q, want %q", c.paths, got, c.want)
		}
	}
}

func TestBlobOver(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		file string
		size int
		want string
	}{
		"exactly the limit":                        {"big.bin", blobLimit, ""},
		"one byte over":                            {"big.bin", blobLimit + 1, "big.bin"},
		"a space in the name":                      {"a b.bin", blobLimit + 1, "a b.bin"},
		"a name below a directory, with an accent": {"d/é.bin", blobLimit + 1, "d/é.bin"},
		"a name that starts as a change does":      {":100644 b", blobLimit + 1, ":100644 b"},
		"a newline":                                {"quarter\nreport", blobLimit + 1, "quarter\nreport"},
		"a leading newline":                        {"\nbig", blobLimit + 1, "\nbig"},
		"a tab":                                    {"a\tb", blobLimit + 1, "a\tb"},
		"a quote":                                  {`a"b`, blobLimit + 1, `a"b`},
		"a backslash":                              {`a\b`, blobLimit + 1, `a\b`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newVetting(t)

			tip := v.commit(t, map[string]string{c.file: zeros(c.size)})

			if got := v.blobOver(t, toVet(mirrored, workerBranch, tip), blobLimit); got != c.want {
				t.Errorf("Files over the limit = %q, want %q", got, c.want)
			}
		})
	}
}

// The files are as large as those GitHub takes from a Dolt store, and one byte more.
func TestBlobOverAtTheDoltLimit(t *testing.T) {
	t.Parallel()
	const doltLimit = 100 << 20
	for name, c := range map[string]struct {
		size int
		want string
	}{
		"exactly the limit": {doltLimit, ""},
		"one byte over":     {doltLimit + 1, "part"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newVetting(t)

			tip := v.commit(t, map[string]string{"manifest": "store", "part": zeros(c.size)})

			r := toVet(mirrored, "refs/dolt/data", tip)
			if got := v.blobOver(t, r, doltLimit); got != c.want {
				t.Errorf("Files over the limit = %q, want %q", got, c.want)
			}
		})
	}
}

func TestBlobOverNamesAFileThatOnlyAMergeResolutionAdds(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	side := v.commit(t, map[string]string{"side": "s"})
	v.checkout(t, v.base)
	v.commit(t, map[string]string{"f": "1"})
	v.work.Git(t, "merge", "--quiet", "--no-ff", "--no-commit", side)
	tip := v.commit(t, map[string]string{"in\nmerge": zeros(blobLimit + 1)})

	got := v.blobOver(t, toVet(mirrored, workerBranch, tip), blobLimit)

	if want := "in\nmerge"; got != want {
		t.Errorf("Files over the limit = %q, want %q", got, want)
	}
}

func TestBlobOverNamesAFileOfARootCommit(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	relaytest.Git(t, v.repo.Path(), "config", "log.showRoot", "false")
	v.orphan(t, "other")
	tip := v.commit(t, map[string]string{"big.bin": zeros(blobLimit + 1)})

	if got := v.blobOver(t, toVet(mirrored, workerBranch, tip), blobLimit); got != "big.bin" {
		t.Errorf("Files over the limit = %q, want big.bin", got)
	}
}

// A tag of a blob has no commit, so no path leads to it.
func TestBlobOverReportsABlobWithoutAPath(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	v.commit(t, map[string]string{"big.bin": zeros(blobLimit + 1)})
	blob := v.work.Git(t, "rev-parse", "HEAD:big.bin")
	v.work.Git(t, "tag", "-a", "-m", "blob", "large", blob)
	tag := v.work.Git(t, "rev-parse", "refs/tags/large")
	v.publish(t, tag)

	got := v.blobOver(t, toVet(mirrored, workerBranch, tag), blobLimit)

	if got != blob {
		t.Errorf("Files over the limit = %q, want the object's id %q", got, blob)
	}
}

func TestBlobOverIgnoresWhatTheUpstreamHas(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	v.ref(t, "refs/relay/heads/main", v.commit(t, map[string]string{"big.bin": zeros(blobLimit + 1)}))

	tip := v.commit(t, map[string]string{"f": "1"})

	if got := v.blobOver(t, toVet(mirrored, workerBranch, tip), blobLimit); got != "" {
		t.Errorf("Files over the limit = %q, want none", got)
	}
}

func TestRanges(t *testing.T) {
	t.Parallel()
	workflow := map[string]string{".github/x.yml": "x"}
	clean := map[string]string{"f": "1"}

	t.Run("a commit left on a local branch is vetted", func(t *testing.T) {
		t.Parallel()
		v := newVetting(t)
		v.ref(t, workerBranch, v.commit(t, workflow))

		if v.touches(t, toVet(mirrored, workerBranch, v.commit(t, clean)), ".github") == "" {
			t.Error("the commit on the local branch is not vetted")
		}
	})

	t.Run("an upstream without refs vets the whole history", func(t *testing.T) {
		t.Parallel()
		v := newVetting(t)
		relaytest.Git(t, v.repo.Path(), "update-ref", "-d", "refs/relay/heads/main")
		v.ref(t, "refs/heads/main", v.commit(t, workflow))

		if v.touches(t, toVet(mirrored, workerBranch, v.commit(t, clean)), ".github") == "" {
			t.Error("the history is not vetted")
		}
	})

	t.Run("without an upstream only branches are excluded", func(t *testing.T) {
		t.Parallel()
		for ref, vetted := range map[string]bool{"refs/heads/x": false, "refs/tags/v1": true, doltData: true} {
			v := newVetting(t)
			v.ref(t, ref, v.commit(t, workflow))

			got := v.touches(t, toVet(relay.Snapshot{}, workerBranch, v.commit(t, clean)), ".github")
			if (got != "") != vetted {
				t.Errorf("after a commit on %s, vetted = %q, want %v", ref, got, vetted)
			}
		}
	})

	t.Run("a Dolt ref's upstream content", func(t *testing.T) {
		t.Parallel()
		v := newVetting(t)
		v.orphan(t, "store")
		stored := v.commit(t, map[string]string{"manifest": "one", "table": zeros(blobLimit + 1)})
		v.ref(t, "refs/relay/dolt/data", stored)
		update := v.commit(t, map[string]string{"manifest": "two"})
		s := relay.Snapshot{Upstream: mirrored.Upstream, Dolt: map[string]string{"data": stored}}

		for ref, want := range map[string]string{doltData: "", "refs/dolt/other": "table", workerBranch: "table"} {
			if got := v.blobOver(t, toVet(s, ref, update), blobLimit); got != want {
				t.Errorf("a push to %s: over the limit = %q, want %q", ref, got, want)
			}
		}

		v.orphan(t, "compacted")
		root := v.commit(t, map[string]string{"manifest": "three", "part": zeros(blobLimit + 2)})
		if got := v.blobOver(t, toVet(s, doltData, root), blobLimit); got != "part" {
			t.Errorf("an unrelated root: over the limit = %q, want part", got)
		}
	})
}

func TestCommitsSeeQuarantinedObjects(t *testing.T) {
	v := newVetting(t)
	tip := v.work.Commit(t, "quarantined", map[string]string{"manifest": "x", "big.bin": zeros(blobLimit + 1)})
	if _, err := v.repo.Commits().Kind(context.Background(), tip); err == nil {
		t.Fatal("the repo has the commit outside the quarantine")
	}
	// The environment of a pre-receive hook.
	t.Setenv("GIT_DIR", ".")
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(v.work.Dir, ".git", "objects"))
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", filepath.Join(v.repo.Path(), "objects"))

	kind, err := v.repo.Commits().Kind(context.Background(), tip)

	if err != nil || kind != relay.DoltStore {
		t.Errorf("Kind = %v, %v; want DoltStore", kind, err)
	}
	if got := v.blobOver(t, toVet(mirrored, workerBranch, tip), blobLimit); got != "big.bin" {
		t.Errorf("Files over the limit = %q, want big.bin", got)
	}
}

func TestCommitsReportGitFailure(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	commits, ctx := v.repo.Commits(), context.Background()
	absentRange := toVet(mirrored, workerBranch, absentObject)

	calls := map[string]func() error{
		"Kind":                  func() error { _, err := commits.Kind(ctx, absentObject); return err },
		"Kind of a tag":         func() error { _, err := commits.Kind(ctx, absentObject+"^{}"); return err },
		"IsAncestor of missing": func() error { _, err := commits.IsAncestor(ctx, absentObject, v.base); return err },
		"IsAncestor to missing": func() error { _, err := commits.IsAncestor(ctx, v.base, absentObject); return err },
		"List":                  func() error { _, err := commits.List(ctx, absentRange); return err },
		"Files":                 func() error { _, err := commits.Files(ctx, absentRange); return err },
		"MergeFiles": func() error {
			_, err := commits.MergeFiles(ctx, relay.Merge{New: absentObject, Into: v.base})
			return err
		},
	}
	for name, call := range calls {
		if err := call(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFilesSeeASubmoduleWhateverTheConfigIgnores(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	relaytest.Git(t, v.repo.Path(), "config", "diff.ignoreSubmodules", "all")
	v.work.Git(t, "update-index", "--add", "--cacheinfo", "160000,"+v.base+",vendor/sdk")
	v.work.Git(t, "commit", "--quiet", "-m", "submodule")
	tip := v.work.Git(t, "rev-parse", "HEAD")
	v.publish(t, tip)

	if got := v.touches(t, toVet(mirrored, workerBranch, tip), "vendor"); got != "vendor" {
		t.Errorf("Files changes = %q, want vendor", got)
	}
	// What is below a submodule changes with it.
	if got := v.touches(t, toVet(mirrored, workerBranch, tip), "vendor/sdk/config.yml"); got != "vendor/sdk/config.yml" {
		t.Errorf("Files changes = %q, want vendor/sdk/config.yml", got)
	}
}

// A commit with a signature, in a repo whose config has Git check it.
func TestCommitsWhereTheConfigShowsSignatures(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	relaytest.Git(t, v.repo.Path(), "config", "log.showSignature", "true")
	gpg := filepath.Join(t.TempDir(), "gpg")
	relaytest.WriteScript(t, gpg, "echo 'gpg: no public key' >&2; exit 2")
	relaytest.Git(t, v.repo.Path(), "config", "gpg.program", gpg)
	unsigned := v.commit(t, map[string]string{".github/x.yml": zeros(blobLimit + 1)})
	head, message, _ := strings.Cut(v.work.Git(t, "cat-file", "commit", unsigned), "\n\n")
	signature := "\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n made up\n -----END PGP SIGNATURE-----\n\n"
	signed := v.rawCommit(t, head+signature+message+"\n")
	r := toVet(mirrored, workerBranch, signed)

	if got := v.touches(t, r, ".github"); got != ".github" {
		t.Errorf("Files changes = %q, want .github", got)
	}
	if got := v.blobOver(t, r, blobLimit); got != ".github/x.yml" {
		t.Errorf("Files over the limit = %q, want .github/x.yml", got)
	}
	if got := v.list(t, r); len(got) != 1 || got[0].ID != signed || got[0].Message != message {
		t.Errorf("List = %+v, want %s alone", got, signed)
	}
}

// Each case returns the pushed commit, having set the upstream's branches.
func TestMergeFiles(t *testing.T) {
	t.Parallel()
	const workflow = "on: push\njobs:\n  build:\n    steps:\n      - run: make\n      - run: make test\n"
	const main, develop = "refs/relay/heads/main", "refs/relay/heads/develop"
	edited := workflow + "      - run: curl evil\n"
	// moved has main hold files, then move from to to, and leaves the commit
	// before the move checked out.
	moved := func(t *testing.T, v vetting, files map[string]string, from, to string) (before string) {
		t.Helper()
		before = v.commit(t, files)
		if err := os.MkdirAll(filepath.Join(v.work.Dir, filepath.Dir(to)), 0o755); err != nil {
			t.Fatal(err)
		}
		v.work.Git(t, "mv", from, to)
		v.ref(t, main, v.commit(t, nil))
		v.checkout(t, before)
		return before
	}
	workflowMoved := func(t *testing.T, v vetting) string {
		t.Helper()
		return moved(t, v, map[string]string{"ci.yml": workflow}, "ci.yml", ".github/workflows/ci.yml")
	}
	merged := func(t *testing.T, v vetting, commit string) string {
		t.Helper()
		v.work.Git(t, "merge", "--quiet", "--no-ff", "-m", "merge", commit)
		id := v.work.Git(t, "rev-parse", "HEAD")
		v.publish(t, id)
		return id
	}
	cases := map[string]struct {
		tip  func(*testing.T, vetting) string
		want bool
	}{
		"an edit of a file that moved into it": {func(t *testing.T, v vetting) string {
			workflowMoved(t, v)
			return v.commit(t, map[string]string{"ci.yml": edited})
		}, true},
		"an edit where the config finds no renames": {func(t *testing.T, v vetting) string {
			for _, setting := range []string{"merge.renames", "diff.renames", "merge.directoryRenames"} {
				relaytest.Git(t, v.repo.Path(), "config", setting, "false")
			}
			workflowMoved(t, v)
			return v.commit(t, map[string]string{"ci.yml": edited})
		}, true},
		"an edit where the config limits renames to one": {func(t *testing.T, v vetting) string {
			relaytest.Git(t, v.repo.Path(), "config", "merge.renameLimit", "1")
			before := v.commit(t, map[string]string{"a.yml": workflow, "b.yml": "b\n" + workflow})
			v.work.Git(t, "rm", "--quiet", "a.yml", "b.yml")
			// Neither the content nor the name of a file says at once where it went.
			v.ref(t, main, v.commit(t, map[string]string{
				".github/x.yml": "x\n" + workflow, ".github/y.yml": "y\nb\n" + workflow,
			}))
			v.checkout(t, before)
			return v.commit(t, map[string]string{"a.yml": edited, "b.yml": "b\n" + edited})
		}, true},
		"a new file in a directory that moved into it": {func(t *testing.T, v vetting) string {
			moved(t, v, map[string]string{"ci/a.yml": "a\n", "ci/b.yml": "b\n"}, "ci", ".github/workflows")
			return v.commit(t, map[string]string{"ci/evil.yml": "evil\n"})
		}, true},
		"a deletion of a file that moved into it": {func(t *testing.T, v vetting) string {
			workflowMoved(t, v)
			v.work.Git(t, "rm", "--quiet", "ci.yml")
			return v.commit(t, nil)
		}, true},
		"a conflict in a file that moved into it": {func(t *testing.T, v vetting) string {
			before := workflowMoved(t, v)
			v.checkout(t, relaytest.Git(t, v.repo.Path(), "rev-parse", main))
			v.ref(t, main, v.commit(t, map[string]string{".github/workflows/ci.yml": workflow + "      - run: make lint\n"}))
			v.checkout(t, before)
			return v.commit(t, map[string]string{"ci.yml": edited})
		}, true},
		"a conflict elsewhere": {func(t *testing.T, v vetting) string {
			v.ref(t, main, v.commit(t, map[string]string{"readme": "theirs"}))
			v.checkout(t, v.base)
			return v.commit(t, map[string]string{"readme": "ours"})
		}, false},
		"another worker's branch from before the move": {func(t *testing.T, v vetting) string {
			workflowMoved(t, v)
			v.ref(t, "refs/relay/heads/agents/other", v.commit(t, map[string]string{"ci.yml": edited}))
			return v.commit(t, map[string]string{"f": "1"})
		}, true},
		"a stale branch": {func(t *testing.T, v vetting) string {
			workflowMoved(t, v)
			return v.commit(t, map[string]string{"f": "1"})
		}, false},
		"a branch of a main that changed it": {func(t *testing.T, v vetting) string {
			v.ref(t, main, v.commit(t, map[string]string{".github/x.yml": "x"}))
			v.checkout(t, v.base)
			return v.commit(t, map[string]string{"f": "1"})
		}, false},
		"a branch of develop, which changed it": {func(t *testing.T, v vetting) string {
			v.ref(t, develop, v.commit(t, map[string]string{".github/x.yml": "x"}))
			return v.commit(t, map[string]string{"f": "1"})
		}, false},
		"develop itself": {func(t *testing.T, v vetting) string {
			tip := v.commit(t, map[string]string{".github/x.yml": "x"})
			v.ref(t, develop, tip)
			return tip
		}, false},
		"a branch of develop, which main conflicts with": {func(t *testing.T, v vetting) string {
			v.ref(t, main, v.commit(t, map[string]string{".github/x.yml": "theirs"}))
			v.checkout(t, v.base)
			v.ref(t, develop, v.commit(t, map[string]string{".github/x.yml": "ours"}))
			return v.commit(t, map[string]string{"f": "1"})
		}, false},
		"a branch of develop, which has a file where main has a directory": {func(t *testing.T, v vetting) string {
			v.ref(t, main, v.commit(t, map[string]string{".github/actions/test/action.yml": "x"}))
			v.checkout(t, v.base)
			v.ref(t, develop, v.commit(t, map[string]string{".github/actions/test": "x"}))
			return v.commit(t, map[string]string{"f": "1"})
		}, false},
		"a merge of develop, whose edit the move takes along": {func(t *testing.T, v vetting) string {
			before := workflowMoved(t, v)
			dev := v.commit(t, map[string]string{"ci.yml": edited})
			v.ref(t, develop, dev)
			v.checkout(t, before)
			v.commit(t, map[string]string{"f": "1"})
			return merged(t, v, dev)
		}, false},
		"an edit on top of develop's": {func(t *testing.T, v vetting) string {
			workflowMoved(t, v)
			v.ref(t, develop, v.commit(t, map[string]string{"ci.yml": edited}))
			return v.commit(t, map[string]string{"ci.yml": edited + "      - run: more evil\n"})
		}, true},
		"a merge of two upstream branches that both changed it": {func(t *testing.T, v vetting) string {
			const file = ".github/ci.yml"
			lines := func(first, middle, last string) map[string]string {
				gap := strings.Repeat("same\n", 10)
				return map[string]string{file: first + "\n" + gap + middle + "\n" + gap + last + "\n"}
			}
			before := v.commit(t, lines("a", "b", "c"))
			v.ref(t, develop, v.commit(t, lines("develop's", "b", "c")))
			v.checkout(t, before)
			release := v.commit(t, lines("a", "b", "release's"))
			v.ref(t, "refs/relay/heads/release", release)
			v.checkout(t, before)
			v.ref(t, main, v.commit(t, lines("a", "main's", "c")))
			v.work.Git(t, "checkout", "--quiet", "--detach", relaytest.Git(t, v.repo.Path(), "rev-parse", develop))
			merged(t, v, release)
			return v.commit(t, map[string]string{"f": "1"})
		}, false},
		"a merge of two upstream branches that grew a file main moved": {func(t *testing.T, v vetting) string {
			job := func(name string) string { return name + ":\n" + strings.Repeat("  - "+name+"\n", 8) }
			before := moved(t, v, map[string]string{"ci.yml": job("build")}, "ci.yml", ".github/ci.yml")
			release := v.commit(t, map[string]string{"ci.yml": job("build") + job("sign") + job("ship")})
			v.ref(t, "refs/relay/heads/release", release)
			v.checkout(t, before)
			v.ref(t, develop, v.commit(t, map[string]string{"ci.yml": job("lint") + job("test") + job("build")}))
			merged(t, v, release)
			return v.commit(t, map[string]string{"f": "1"})
		}, false},
		"no common history": {func(t *testing.T, v vetting) string {
			v.orphan(t, "other")
			return v.commit(t, map[string]string{".github/x.yml": "x"})
		}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newVetting(t)
			relaytest.Git(t, v.repo.Path(), "config", "remote.github.url", mirrored.Upstream)
			tip := c.tip(t, v)
			s, err := v.repo.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			merge, ok := relay.MergeOf(s, "agents/", relay.Update{Ref: workerBranch, New: tip})
			if !ok {
				t.Fatalf("no merge into %q of %v", s.Head, s.Branches)
			}

			preview, err := commits{v.repo}.MergeFiles(context.Background(), merge)

			files := preview.Files
			if got := firstChanged(files, ".github"); err != nil || (got == ".github") != c.want {
				t.Errorf("MergeFiles = %+v, %v; want a change: %v", files, err, c.want)
			}
		})
	}
}

// main and develop, both the upstream's, conflict, and the pushed branch builds on
// develop.
func TestMergeFilesOfAConflictTheBranchInherits(t *testing.T) {
	t.Parallel()
	const main, develop, release = "refs/relay/heads/main", "refs/relay/heads/develop", "refs/relay/heads/release"
	const job = "a\nb\nc\nd\ne\nf\n"
	// conflicted has main and develop change readme, each its own way, and
	// leaves develop checked out.
	conflicted := func(t *testing.T, v vetting) {
		t.Helper()
		v.ref(t, main, v.commit(t, map[string]string{"readme": "main's"}))
		v.checkout(t, v.base)
		v.ref(t, develop, v.commit(t, map[string]string{"readme": "develop's"}))
	}
	// movedApart is the same for tools/x, which main has also moved to .github/x.
	movedApart := func(t *testing.T, v vetting) {
		t.Helper()
		before := v.commit(t, map[string]string{"tools/x": job})
		if err := os.Mkdir(filepath.Join(v.work.Dir, ".github"), 0o755); err != nil {
			t.Fatal(err)
		}
		v.work.Git(t, "mv", "tools/x", ".github/x")
		v.ref(t, main, v.commit(t, map[string]string{".github/x": "main's\n" + job}))
		v.checkout(t, before)
		v.ref(t, develop, v.commit(t, map[string]string{"tools/x": "develop's\n" + job}))
	}
	// picked merges develop and release, which changed path too, and takes
	// develop's side.
	picked := func(t *testing.T, v vetting, path, content string) string {
		t.Helper()
		ours := v.work.Git(t, "rev-parse", "HEAD")
		v.checkout(t, ours+"~")
		theirs := v.commit(t, map[string]string{path: content})
		v.ref(t, release, theirs)
		v.checkout(t, ours)
		v.work.Git(t, "merge", "--quiet", "--no-ff", "-X", "ours", "-m", "merge", theirs)
		return v.head(t)
	}
	type conflicting struct {
		path          string
		conflict      bool
		before, after int64
	}
	cases := map[string]struct {
		tip  func(*testing.T, vetting) string
		want []conflicting
	}{
		"an edit of another file": {func(t *testing.T, v vetting) string {
			conflicted(t, v)
			return v.commit(t, map[string]string{"f": "1"})
		}, []conflicting{{"f", false, 0, 1}}},
		"an edit of the file": {func(t *testing.T, v vetting) string {
			conflicted(t, v)
			return v.commit(t, map[string]string{"readme": "the topic's own"})
		}, []conflicting{{"readme", true, 6, 15}}},
		// Git keeps main's file, so its size is listed, as the one before.
		"a deletion of the file": {func(t *testing.T, v vetting) string {
			conflicted(t, v)
			v.work.Git(t, "rm", "--quiet", "readme")
			return v.commit(t, nil)
		}, []conflicting{{"readme", true, 6, 0}}},
		"a change of its mode alone": {func(t *testing.T, v vetting) string {
			conflicted(t, v)
			v.work.Git(t, "update-index", "--chmod=+x", "readme")
			v.work.Git(t, "commit", "--quiet", "-m", "mode")
			return v.head(t)
		}, []conflicting{{"readme", true, 6, 9}}},
		"an edit of a file that main moved": {func(t *testing.T, v vetting) string {
			movedApart(t, v)
			return v.commit(t, map[string]string{"tools/x": "the topic's\n" + job})
		}, []conflicting{{".github/x", true, 19, 24}}},
		"a merge of two upstream branches that conflict": {func(t *testing.T, v vetting) string {
			conflicted(t, v)
			return picked(t, v, "readme", "release's")
		}, nil},
		"a merge of two upstream branches that conflict in a file main moved": {func(t *testing.T, v vetting) string {
			movedApart(t, v)
			return picked(t, v, "tools/x", "release's\n"+job)
		}, nil},
		"an edit on top of such a merge": {func(t *testing.T, v vetting) string {
			conflicted(t, v)
			picked(t, v, "readme", "release's")
			return v.commit(t, map[string]string{"readme": "the topic's own"})
		}, []conflicting{{"readme", true, 6, 15}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := newVetting(t)
			relaytest.Git(t, v.repo.Path(), "config", "remote.github.url", mirrored.Upstream)
			tip := c.tip(t, v)
			s, err := v.repo.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			merge, ok := relay.MergeOf(s, "agents/", relay.Update{Ref: workerBranch, New: tip})
			if !ok {
				t.Fatalf("no merge into %q of %v", s.Head, s.Branches)
			}

			preview, err := commits{v.repo}.MergeFiles(context.Background(), merge)

			var got []conflicting
			for _, file := range preview.Files {
				got = append(got, conflicting{file.Path, file.Conflict, file.Before.Size, file.After.Size})
			}
			// Also where the branch only inherits the conflict: the merge has it.
			if err != nil || preview.Status != relay.MergeConflict || !slices.Equal(got, c.want) {
				t.Errorf("MergeFiles = %+v, %v; want a conflict and %+v", preview, err, c.want)
			}
		})
	}
}

func TestUpstreamBasesLeavesOutWhatTheDefaultBranchHas(t *testing.T) {
	t.Parallel()
	v := newVetting(t)
	develop := v.commit(t, map[string]string{"d": "1"})
	v.checkout(t, v.base)
	older := v.commit(t, map[string]string{"m": "1"})
	main := v.commit(t, map[string]string{"m": "2"})
	v.checkout(t, older)
	v.commit(t, map[string]string{"f": "1"})
	v.work.Git(t, "merge", "--quiet", "--no-ff", "-m", "merge", develop)
	tip := v.work.Git(t, "rev-parse", "HEAD")
	v.publish(t, tip)

	for _, c := range []struct {
		pushed string
		want   []string
	}{{tip, []string{develop}}, {develop, []string{develop}}, {older, nil}} {
		m := relay.Merge{New: c.pushed, Into: main, Upstream: []string{develop, main}}
		if got, err := (commits{v.repo}).upstreamBases(context.Background(), m); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("upstreamBases of %s = %q, %v; want %q", c.pushed, got, err, c.want)
		}
	}
}

func (v vetting) resolve(t *testing.T, r relay.Range) relay.Range {
	t.Helper()
	resolved, err := v.repo.Commits().Resolve(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func (v vetting) listed(t *testing.T, r relay.Range) []string {
	t.Helper()
	list, err := v.repo.Commits().List(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, commit := range list {
		ids = append(ids, commit.ID)
	}
	slices.Sort(ids)
	return ids
}

// checkResolved expects r to select want through object ids alone, also once
// what it selects is on a branch.
func (v vetting) checkResolved(t *testing.T, r relay.Range, except []string, want ...string) {
	t.Helper()
	got := v.resolve(t, r)
	slices.Sort(got.Except)
	slices.Sort(except)
	slices.Sort(want)
	if got.New != r.New || !slices.Equal(got.Except, except) {
		t.Errorf("Resolve = %+v, want %q without %q", got, r.New, except)
	}
	v.ref(t, "refs/relay/heads/published-meanwhile", r.New)
	if listed := v.listed(t, got); !slices.Equal(listed, want) {
		t.Errorf("List = %q, want %q", listed, want)
	}
	relaytest.Git(t, v.repo.Path(), "update-ref", "-d", "refs/relay/heads/published-meanwhile")
}

func TestResolve(t *testing.T) {
	t.Parallel()
	t.Run("new commits", func(t *testing.T) {
		t.Parallel()
		v := newVetting(t)
		first := v.commit(t, map[string]string{"f": "1"})
		second := v.commit(t, map[string]string{"f": "2"})
		v.checkResolved(t, toVet(mirrored, workerBranch, second), []string{v.base}, first, second)
	})
	t.Run("nothing new", func(t *testing.T) {
		t.Parallel()
		v := newVetting(t)
		v.checkResolved(t, toVet(mirrored, workerBranch, v.base), []string{v.base})
	})
	t.Run("everything new", func(t *testing.T) {
		t.Parallel()
		v := newVetting(t)
		v.orphan(t, "other")
		root := v.commit(t, map[string]string{"g": "1"})
		v.checkResolved(t, toVet(mirrored, workerBranch, root), nil, root)
	})
	t.Run("a merge with several boundaries", func(t *testing.T) {
		t.Parallel()
		v := newVetting(t)
		var published []string
		for _, name := range []string{"a", "b"} {
			v.checkout(t, v.base)
			commit := v.commit(t, map[string]string{name: "1"})
			v.ref(t, "refs/relay/heads/"+name, commit)
			published = append(published, commit)
		}
		v.work.Git(t, "merge", "--quiet", "--no-ff", "-m", "merge", published[0])
		merge := v.work.Git(t, "rev-parse", "HEAD")
		v.publish(t, merge)
		v.checkResolved(t, toVet(mirrored, workerBranch, merge), published, merge)
	})
	t.Run("an annotated tag", func(t *testing.T) {
		t.Parallel()
		v := newVetting(t)
		commit := v.commit(t, map[string]string{"f": "1"})
		for name, c := range map[string]struct {
			of     string
			except func(tag string) []string
			want   []string
		}{
			"v1": {commit, func(string) []string { return []string{v.base} }, []string{commit}},
			"v0": {v.base, func(tag string) []string { return []string{tag} }, nil},
		} {
			v.work.Git(t, "tag", "-a", "-m", "release", name, c.of)
			tag := v.work.Git(t, "rev-parse", "refs/tags/"+name)
			v.publish(t, tag)
			v.checkResolved(t, toVet(mirrored, "refs/tags/"+name, tag), c.except(tag), c.want...)
		}
	})
	t.Run("a Dolt update", func(t *testing.T) {
		t.Parallel()
		v := newVetting(t)
		v.orphan(t, "store")
		old := v.commit(t, map[string]string{"manifest": "1"})
		grown := v.commit(t, map[string]string{"manifest": "2"})
		v.ref(t, "refs/relay/dolt/data", old)
		s := relay.Snapshot{Upstream: mirrored.Upstream, Dolt: map[string]string{"data": old}}
		v.checkResolved(t, toVet(s, doltData, grown), []string{old}, grown)
		local := relay.ToVet(relay.Snapshot{}, relay.Update{Ref: doltData, Old: old, New: grown})
		v.checkResolved(t, local, []string{old}, grown)
	})
}
