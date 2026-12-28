package relaytest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// showInput makes a folder of the policy refuse with its whole input, which has
// then passed git-relay's own check against openapi.yaml.
func (s *server) showInput(folders ...string) {
	s.t.Helper()
	for _, folder := range folders {
		if err := os.RemoveAll(s.path("policy", folder)); err != nil {
			s.t.Fatal(err)
		}
		if err := os.Mkdir(s.path("policy", folder), 0o755); err != nil {
			s.t.Fatal(err)
		}
		s.writePolicy(folder+"/show.rego", "package relay."+folder+"\n\ndeny contains json.marshal(input)\n")
	}
}

func readInput(t *testing.T, refusal string, input any) {
	t.Helper()
	_, shown, found := strings.Cut(refusal, " refused: ")
	at := strings.Index(shown, "{")
	if !found || at < 0 {
		t.Fatalf("no input in %q", refusal)
	}
	line, _, _ := strings.Cut(shown[at:], "\n")
	decoder := json.NewDecoder(strings.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(input); err != nil {
		t.Fatalf("%v in %q", err, line)
	}
}

// pushed is what the policy is told of a push of refspec to the relay.
func (c *client) pushed(refspec string) relay.RefInput {
	c.t.Helper()
	_, stderr := c.refused("push refused: ", "push", "origin", refspec)
	var input relay.RefInput
	readInput(c.t, stderr, &input)
	return input
}

// sendUp pushes to the upstream itself, behind the relay's back.
func (c *client) sendUp(refspec string) {
	c.t.Helper()
	c.git("push", "-q", "-f", "file://"+c.s.upstream, refspec)
}

// from checks out a new branch at commit.
func (c *client) from(commit string) { c.t.Helper(); c.git("checkout", "-q", "--detach", commit) }

func (c *client) head() string { c.t.Helper(); return c.git("rev-parse", "HEAD") }

// save commits the index and the changes of tracked files.
func (c *client) save(message string) string {
	c.t.Helper()
	c.git("commit", "-q", "-a", "-m", message)
	return c.head()
}

// at is what commit has at path, as Git says it.
func (c *client) at(commit, path string) relay.FileState {
	c.t.Helper()
	fields := strings.Fields(c.git("ls-tree", "-l", commit, "--", path))
	if len(fields) == 0 {
		return relay.FileState{}
	}
	size, _ := strconv.ParseInt(fields[3], 10, 64)
	types := map[string]string{"100644": "file", "100755": "file", "120000": "symlink", "160000": "submodule"}
	return relay.FileState{Type: types[fields[0]], Executable: fields[0] == "100755", ID: fields[2], Size: size}
}

func (c *client) checkCommits(input relay.RefInput, want map[string]bool) {
	c.t.Helper()
	got := map[string]bool{}
	for _, commit := range input.Commits {
		got[commit.ID] = commit.New
	}
	if len(got) != len(input.Commits) || !reflect.DeepEqual(got, want) {
		c.t.Errorf("commits, and whether they are new: %v, want %v", got, want)
	}
}

func checkFiles(t *testing.T, input relay.RefInput, source string, want ...relay.File) {
	t.Helper()
	got := slices.DeleteFunc(slices.Clone(input.Files), func(file relay.File) bool { return file.Source != source })
	byPath := func(a, b relay.File) int { return strings.Compare(a.Path, b.Path) }
	slices.SortFunc(got, byPath)
	slices.SortFunc(want, byPath)
	if !slices.Equal(got, want) {
		t.Errorf("the files of source %s are\n%+v\nwant\n%+v", source, got, want)
	}
}

func checkMerge(t *testing.T, input relay.RefInput, want string) {
	t.Helper()
	if input.Merge.Status != want {
		t.Errorf("merge.status = %q, want %q", input.Merge.Status, want)
	}
}

// inCommit is a file that commit changes from what parent has.
func (c *client) inCommit(path, action, parent, commit string) relay.File {
	return relay.File{
		Path: path, Source: relay.FromCommit, Action: action, Before: c.at(parent, path), After: c.at(commit, path),
		Commit: relay.CommitRef{ID: commit},
	}
}

// inPreview is a file that merging commit changes from what main has.
func (c *client) inPreview(path, action, main, commit string) relay.File {
	file := c.inCommit(path, action, main, commit)
	file.Source, file.Commit.ID = relay.FromMergePreview, ""
	return file
}

// inputServer is a relay whose refusals show the input, and a clone of its o/r.
func inputServer(t *testing.T) (*server, *client, string) {
	t.Helper()
	s := newServer(t)
	s.showInput("branches", "tags", "dolt")
	c := s.clone("worker-1")
	return s, c, c.head()
}

func TestInputOfARequest(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.newRepo("o/plain")
	s.showInput("repos")
	owner := strings.TrimPrefix(filepath.Dir(s.upstream), "/")
	remote := func(host, owner, name string) relay.Remote {
		return relay.Remote{Host: host, Repo: relay.RepoName{Owner: relay.Named{Name: owner}, Name: name}}
	}
	for command, want := range map[string]relay.RepoInput{
		"git-upload-pack 'o/r.git'":  {Operation: "fetch", Repo: relay.RepoNamed("o/r"), Remote: remote("localhost", owner, "r"), OnServer: true},
		"git-receive-pack 'o/plain'": {Operation: "push", Repo: relay.RepoNamed("o/plain"), OnServer: true},
		"git-upload-pack 'Acme/New'": {Operation: "fetch", Repo: relay.RepoNamed("acme/new"), Remote: remote("github.com", "acme", "new")},
	} {
		want.Actor.Name = "worker-1"
		var got relay.RepoInput
		readInput(t, s.serve(command, s.fakeShell()).stderr, &got)
		if got != want {
			t.Errorf("%s: input = %+v, want %+v", command, got, want)
		}
	}
}

func TestInputOfANewBranch(t *testing.T) {
	t.Parallel()
	s, c, base := inputServer(t)
	head := c.commit("work", "work\n")

	got := c.pushed("HEAD:refs/heads/fix")

	owner := relay.Named{Name: strings.TrimPrefix(filepath.Dir(s.upstream), "/")}
	want := relay.RefInput{
		Actor: relay.Named{Name: "worker-1"}, Action: "create", Repo: relay.RepoNamed("o/r"),
		Remote: relay.Remote{Host: "localhost", Repo: relay.RepoName{Owner: owner, Name: "r"}},
		Ref:    relay.Ref{Type: "branch", Name: "fix"}, Target: relay.Named{Name: "agents/fix"},
		DefaultBranch: relay.Named{Name: "main"},
		After:         relay.Tip{ID: head, Commit: relay.CommitRef{ID: head}},
		Annotations:   []relay.Annotation{},
		Commits: []relay.Commit{{
			ID: head, New: true, Parents: []relay.CommitRef{{ID: base}}, Message: "work",
			Author: relay.Person{Name: "worker-1", Email: "worker-1@example.test"},
		}},
		Files:  []relay.File{c.inCommit("work", "create", base, head), c.inPreview("work", "create", base, head)},
		Merge:  relay.MergeResult{Status: relay.MergeClean},
		Checks: map[string]relay.CheckResult{"gitleaks": {Findings: []relay.CheckFinding{}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("input = %+v\nwant %+v", got, want)
	}
}

func TestInputOfBranchesThatMove(t *testing.T) {
	t.Parallel()
	_, c, base := inputServer(t)
	first := c.commit("a", "a\n")
	second := c.commit("b", "b\n")
	c.sendUp(second + ":refs/heads/agents/x")
	c.git("fetch", "-q", "origin")

	t.Run("an agent's commits reach the default branch", func(t *testing.T) {
		got := c.pushed(second + ":refs/heads/main")
		if got.Action != "update" || got.Target.Name != "main" || got.Before.ID != base || got.After.ID != second {
			t.Errorf("input = %+v", got)
		}
		c.checkCommits(got, map[string]bool{first: false, second: false})
		checkFiles(t, got, relay.FromCommit)
		checkFiles(t, got, relay.FromMergePreview,
			c.inPreview("a", "create", base, second), c.inPreview("b", "create", base, second))
	})
	t.Run("a rewind", func(t *testing.T) {
		got := c.pushed("+" + first + ":refs/heads/x")
		if got.Action != "rewrite" || got.Target.Name != "agents/x" || got.Before.Commit.ID != second || got.After.Commit.ID != first {
			t.Errorf("input = %+v", got)
		}
		c.checkCommits(got, map[string]bool{})
		checkFiles(t, got, relay.FromCommit)
		checkFiles(t, got, relay.FromMergePreview, c.inPreview("a", "create", base, first))
	})
	t.Run("a deletion", func(t *testing.T) {
		got := c.pushed(":refs/heads/x")
		if got.Action != "delete" || got.Before.ID != second || got.Before.Commit.ID != second || got.After != (relay.Tip{}) ||
			len(got.Annotations)+len(got.Commits)+len(got.Files) != 0 || len(got.Checks) != 1 {
			t.Errorf("input = %+v", got)
		}
		checkMerge(t, got, relay.MergeNone)
	})
	t.Run("a merge of the default branch", func(t *testing.T) {
		c.from(base)
		main := c.commit("m", "m\n")
		c.sendUp(main + ":refs/heads/main")
		c.git("fetch", "-q", "origin")
		c.from(second)
		c.git("merge", "-q", "--no-ff", "-m", "merge", main)
		merge := c.head()
		got := c.pushed(merge + ":refs/heads/x")
		c.checkCommits(got, map[string]bool{merge: true, main: false})
		checkFiles(t, got, relay.FromCommit)
		checkFiles(t, got, relay.FromMergePreview,
			c.inPreview("a", "create", main, merge), c.inPreview("b", "create", main, merge))
		checkMerge(t, got, relay.MergeClean)
	})
}

func TestInputOfTags(t *testing.T) {
	t.Parallel()
	_, c, base := inputServer(t)
	head := c.commit("work", "work\n")
	c.git("tag", "light")
	c.git("tag", "-a", "-m", "One\n\nbody", "inner")
	c.git("tag", "-a", "-m", "two", "outer", "inner")
	c.git("tag", "back", base)
	inner, outer := c.git("rev-parse", "inner"), c.git("rev-parse", "outer")
	tagger := relay.Person{Name: "worker-1", Email: "worker-1@example.test"}
	one := relay.Annotation{ID: inner, Name: "inner", Tagger: tagger, Message: "One\n\nbody"}
	two := relay.Annotation{ID: outer, Name: "outer", Tagger: tagger, Message: "two"}

	for pushed, want := range map[string]struct {
		id          string
		annotations []relay.Annotation
	}{
		"light": {head, []relay.Annotation{}},
		"inner": {inner, []relay.Annotation{one}},
		"outer": {outer, []relay.Annotation{two, one}},
	} {
		got := c.pushed("refs/tags/" + pushed + ":refs/tags/v1")
		if got.Action != "create" || got.Ref != (relay.Ref{Type: "tag", Name: "v1"}) || got.Target.Name != "v1" ||
			got.Before != (relay.Tip{}) || got.After != (relay.Tip{ID: want.id, Commit: relay.CommitRef{ID: head}}) ||
			!reflect.DeepEqual(got.Annotations, want.annotations) {
			t.Errorf("%s: input = %+v, want %+v", pushed, got, want)
		}
		c.checkCommits(got, map[string]bool{head: true})
		checkFiles(t, got, relay.FromCommit, c.inCommit("work", "create", base, head))
		checkFiles(t, got, relay.FromMergePreview)
		checkMerge(t, got, relay.MergeNone)
	}

	c.sendUp("refs/tags/outer:refs/tags/v1")
	c.git("fetch", "-q", "origin")
	got := c.pushed("+refs/tags/back:refs/tags/v1")
	if got.Action != "rewrite" || got.Before != (relay.Tip{ID: outer, Commit: relay.CommitRef{ID: head}}) ||
		got.After.ID != base || len(got.Annotations) != 0 {
		t.Errorf("a tag that moves back: input = %+v", got)
	}
	c.checkCommits(got, map[string]bool{})
	if got := c.pushed(":refs/tags/v1"); got.Before.ID != outer || got.Before.Commit.ID != head || len(got.Annotations) != 0 {
		t.Errorf("a deleted tag: input = %+v", got)
	}
}

func TestInputOfEachKindOfChange(t *testing.T) {
	t.Parallel()
	_, c, base := inputServer(t)
	submodule := func(commit string) { c.git("update-index", "--add", "--cacheinfo", "160000,"+commit+",sub") }
	link := filepath.Join(c.dir, "link")
	if err := os.Symlink("file", link); err != nil {
		t.Fatal(err)
	}
	c.commit("script", "run\n")
	c.commit("emptied", "text\n")
	c.commit("deleted", "text\n")
	submodule(base)
	c.git("commit", "-q", "-m", "submodule")
	main := c.head()
	c.sendUp(main + ":refs/heads/main")
	c.git("fetch", "-q", "origin")

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"link": "text\n", "emptied": ""} {
		if err := os.WriteFile(filepath.Join(c.dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c.git("rm", "-q", "deleted")
	c.git("add", "link", "emptied")
	c.git("update-index", "--chmod=+x", "script")
	submodule(main)
	c.git("commit", "-q", "-m", "change")
	head := c.head()

	got := c.pushed(head + ":refs/heads/x")

	file := func(executable bool, size int64) relay.FileState {
		return relay.FileState{Type: "file", Executable: executable, Size: size}
	}
	wanted := map[string][2]relay.FileState{
		"link":    {{Type: "symlink", Size: 4}, file(false, 5)},
		"script":  {file(false, 4), file(true, 4)},
		"emptied": {file(false, 5), file(false, 0)},
		"deleted": {file(false, 5), {}},
		"sub":     {{Type: "submodule", ID: base}, {Type: "submodule", ID: main}},
	}
	var inCommit, inPreview []relay.File
	for path, states := range wanted {
		action := "update"
		if path == "deleted" {
			action = "delete"
		}
		changed := c.inCommit(path, action, main, head)
		// What Git says of the two commits is what was meant above.
		for i, state := range []relay.FileState{changed.Before, changed.After} {
			if path != "sub" {
				state.ID = ""
			}
			if path == "sub" {
				state.Size = 0
			}
			if state != states[i] {
				t.Fatalf("%s: the commits hold %+v, want %+v", path, state, states[i])
			}
		}
		inCommit, inPreview = append(inCommit, changed), append(inPreview, c.inPreview(path, action, main, head))
	}
	checkFiles(t, got, relay.FromCommit, inCommit...)
	checkFiles(t, got, relay.FromMergePreview, inPreview...)
	checkMerge(t, got, relay.MergeClean)
}

func TestInputOfAMergePreview(t *testing.T) {
	t.Parallel()
	_, c, base := inputServer(t)
	main := c.commit("file", "main's\n")
	c.sendUp(main + ":refs/heads/main")
	c.git("fetch", "-q", "origin")
	conflict := func(file relay.File) relay.File { file.Conflict = true; return file }

	t.Run("a conflict", func(t *testing.T) {
		c.from(base)
		head := c.commit("file", "the branch's\n")
		got := c.pushed(head + ":refs/heads/x")
		checkMerge(t, got, relay.MergeConflict)
		checkFiles(t, got, relay.FromCommit, c.inCommit("file", "update", base, head))
		checkFiles(t, got, relay.FromMergePreview, conflict(c.inPreview("file", "update", main, head)))
	})
	t.Run("a conflict over a file that the branch deleted", func(t *testing.T) {
		c.from(base)
		c.git("rm", "-q", "file")
		c.git("commit", "-q", "-m", "delete")
		head := c.head()
		got := c.pushed(head + ":refs/heads/x")
		checkMerge(t, got, relay.MergeConflict)
		want := conflict(c.inPreview("file", "delete", main, head))
		if want.After != (relay.FileState{}) || want.Before.Size != 7 {
			t.Fatalf("the commits hold %+v", want)
		}
		checkFiles(t, got, relay.FromMergePreview, want)
	})
	t.Run("an unrelated history", func(t *testing.T) {
		c.git("checkout", "-q", "--orphan", "other")
		head := c.commit("other", "other\n")
		got := c.pushed(head + ":refs/heads/x")
		checkMerge(t, got, relay.MergeNone)
		c.checkCommits(got, map[string]bool{head: true})
		checkFiles(t, got, relay.FromMergePreview)
	})
}

func TestInputOfMergesWithChangesOfTheirOwn(t *testing.T) {
	t.Parallel()
	_, c, base := inputServer(t)
	ours := c.commit("file", "ours\n")
	c.from(base)
	c.commit("added", "added\n")
	theirs := c.commit("file", "theirs\n")
	c.from(base)
	third := c.commit("third", "third\n")

	t.Run("a resolution made by hand", func(t *testing.T) {
		c.from(ours)
		if _, _, err := c.run("merge", "-q", "--no-ff", theirs); err == nil {
			t.Fatal("the merge has no conflict")
		}
		c.git("rm", "-q", "-f", "added")
		merge := c.commit("file", "by hand\n")
		got := c.pushed(merge + ":refs/heads/x")
		files := slices.DeleteFunc(slices.Clone(got.Files), func(file relay.File) bool { return file.Commit.ID != merge })
		slices.SortFunc(files, func(a, b relay.File) int { return strings.Compare(a.Path, b.Path) })
		// The merge leaves out a file that only its second parent has: no side has it.
		want := []relay.File{c.inCommit("added", "", ours, merge), c.inCommit("file", "update", ours, merge)}
		if !slices.Equal(files, want) {
			t.Errorf("the merge changes %+v, want %+v", files, want)
		}
	})
	t.Run("three parents", func(t *testing.T) {
		c.from(ours)
		tree := c.git("rev-parse", third+"^{tree}")
		merge := c.git("commit-tree", "-m", "three", "-p", ours, "-p", theirs, "-p", third, tree)
		got := c.pushed(merge + ":refs/heads/x")
		at := slices.IndexFunc(got.Commits, func(commit relay.Commit) bool { return commit.ID == merge })
		if at < 0 || !slices.Equal(got.Commits[at].Parents, []relay.CommitRef{{ID: ours}, {ID: theirs}, {ID: third}}) {
			t.Fatalf("commits = %+v, want one of three parents", got.Commits)
		}
		files := slices.DeleteFunc(slices.Clone(got.Files), func(file relay.File) bool { return file.Commit.ID != merge })
		slices.SortFunc(files, func(a, b relay.File) int { return strings.Compare(a.Path, b.Path) })
		want := []relay.File{
			c.inCommit("added", "", ours, merge), c.inCommit("file", "update", ours, merge),
			c.inCommit("third", "create", ours, merge),
		}
		if !slices.Equal(files, want) {
			t.Errorf("the merge changes %+v, want %+v", files, want)
		}
	})
}

func TestInputOfADoltRef(t *testing.T) {
	t.Parallel()
	_, c, base := inputServer(t)
	first := c.commit("manifest", "1\n")
	second := c.commit("manifest", "2\n")

	got := c.pushed(first + ":refs/dolt/data")

	if got.Action != "create" || got.Ref != (relay.Ref{Type: "dolt", Name: "data"}) || got.Target.Name != "data" {
		t.Errorf("input = %+v", got)
	}
	// All its commits, also those of the default branch.
	c.checkCommits(got, map[string]bool{first: true, base: false})
	checkFiles(t, got, relay.FromCommit, c.inCommit("manifest", "create", base, first))
	checkMerge(t, got, relay.MergeNone)

	c.sendUp(first + ":refs/dolt/data")
	c.git("fetch", "-q", "origin")
	got = c.pushed(second + ":refs/dolt/data")
	if got.Action != "update" || got.Before.Commit.ID != first {
		t.Errorf("input = %+v", got)
	}
	c.checkCommits(got, map[string]bool{second: true})
	checkFiles(t, got, relay.FromCommit, c.inCommit("manifest", "update", first, second))
}

func TestInputWithoutAnUpstream(t *testing.T) {
	t.Parallel()
	s, c, base := inputServer(t)
	plain := s.newRepo("o/plain")
	c.git("remote", "set-url", "origin", "worker-1@relay:o/plain.git")
	head := c.commit("work", "work\n")

	got := c.pushed(head + ":refs/heads/fix")

	if got.Remote != (relay.Remote{}) || got.Target.Name != "fix" || got.DefaultBranch.Name != "main" {
		t.Errorf("input = %+v", got)
	}
	// The default branch has no commit yet.
	c.checkCommits(got, map[string]bool{base: true, head: true})
	checkMerge(t, got, relay.MergeNone)

	c.git("push", "-q", "file://"+plain, base+":refs/heads/main")
	got = c.pushed(head + ":refs/heads/fix")
	c.checkCommits(got, map[string]bool{head: true})
	checkFiles(t, got, relay.FromMergePreview, c.inPreview("work", "create", base, head))
	checkMerge(t, got, relay.MergeClean)

	relaytest.Git(t, plain, "update-ref", "--no-deref", "HEAD", base)
	got = c.pushed(head + ":refs/heads/fix")
	if got.DefaultBranch.Name != "" {
		t.Errorf("a HEAD that names no branch: input = %+v", got)
	}
	c.checkCommits(got, map[string]bool{base: false, head: true})
	checkMerge(t, got, relay.MergeNone)
	if objects := relaytest.Git(t, plain, "for-each-ref", "refs/heads/fix"); objects != "" {
		t.Errorf("the relay has %s", objects)
	}
}

func TestInputWithoutADefaultBranchUpstream(t *testing.T) {
	t.Parallel()
	s, c, base := inputServer(t)
	head := c.commit("work", "work\n")
	relaytest.Git(t, s.upstream, "symbolic-ref", "HEAD", "refs/heads/trunk")
	check := func(commits map[string]bool) {
		t.Helper()
		got := c.pushed(head + ":refs/heads/fix")
		if got.DefaultBranch.Name != "" || got.Target.Name != "agents/fix" {
			t.Errorf("input = %+v, want no default branch", got)
		}
		c.checkCommits(got, commits)
		checkMerge(t, got, relay.MergeNone)
		checkFiles(t, got, relay.FromMergePreview)
	}

	// The upstream has main, and names a branch that is not there.
	check(map[string]bool{base: false, head: true})
	if got := c.git("ls-remote", "origin", "refs/heads/main"); !strings.HasPrefix(got, base) {
		t.Errorf("a fetch shows main at %q, want %s", got, base)
	}

	relaytest.Git(t, s.upstream, "update-ref", "-d", "refs/heads/main")
	check(map[string]bool{base: true, head: true})

	// The rule of docs/interfaces/policy.md.
	s.writePolicy("branches/show.rego",
		"package relay.branches\n\ndeny contains \"the default branch is not known\" if input.default_branch.name == \"\"\n")
	c.refused("push refused: fix: the default branch is not known", "push", "origin", head+":refs/heads/fix")

	s.writePolicy("branches/show.rego", "package relay.branches\n\ndeny contains \"no\" if false\n")
	c.git("push", "-q", "origin", head+":refs/heads/fix")
	if held := relaytest.Git(t, s.upstream, "rev-parse", "refs/heads/agents/fix"); held != head {
		t.Errorf("the upstream has %s, want %s", held, head)
	}
}

func TestInputOfARefThatLedToNoCommit(t *testing.T) {
	t.Parallel()
	_, c, base := inputServer(t)
	tree := c.git("rev-parse", base+"^{tree}")
	c.git("tag", "-a", "-m", "a tree", "annotated", tree)
	store := c.commit("manifest", "1\n")
	for ref, move := range map[string]struct {
		held, to string
		commits  map[string]bool
	}{
		"refs/tags/plain":     {tree, base, map[string]bool{base: false}},
		"refs/tags/annotated": {c.git("rev-parse", "refs/tags/annotated"), base, map[string]bool{base: false}},
		"refs/dolt/data":      {tree, store, map[string]bool{base: false, store: true}},
	} {
		c.sendUp(move.held + ":" + ref)
		moved := c.pushed("+" + move.to + ":" + ref)
		if moved.Action != "rewrite" || moved.Before != (relay.Tip{ID: move.held}) || moved.After.Commit.ID != move.to {
			t.Errorf("%s moved: input = %+v", ref, moved)
		}
		c.checkCommits(moved, move.commits)
		if deleted := c.pushed(":" + ref); deleted.Action != "delete" || deleted.Before != (relay.Tip{ID: move.held}) {
			t.Errorf("%s deleted: input = %+v", ref, deleted)
		}
	}
}
