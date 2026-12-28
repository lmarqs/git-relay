package relay

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type call struct {
	method string
	args   []any
}

type question struct {
	folder string
	input  RefInput
}

// fakePush stands in for every dependency of a push and records what it is asked.
type fakePush struct {
	kinds      map[string]Kind // by object; DoltStore when not listed
	ancestor   bool
	commits    []Commit
	files      []File
	tags       []Annotation
	peeled     map[string]string // the commit a tag leads to; the object itself when not listed
	brought    []Commit          // what List returns without a branch or a Dolt ref left out; commits when nil
	merged     Preview
	reasons    map[string][]string // the policy's, by folder
	found      map[string][]Finding
	checkNames []string
	errs       map[string]error // by method
	outcome    Outcome
	publishErr error
	installed  map[string]string
	resolved   *Range // what Resolve returns; the range it is given when nil

	calls     []call
	asked     []question
	steps     []string // what is asked for in order to publish
	published [][]Publication
}

func (f *fakePush) methods() []string {
	var methods []string
	for _, c := range f.calls {
		methods = append(methods, c.method)
	}
	return methods
}

// passingPush answers so that nothing is refused and the upstream accepts.
func passingPush() *fakePush {
	return &fakePush{
		ancestor: true, outcome: Outcome{Result: Accepted},
		checkNames: []string{"scan"}, found: map[string][]Finding{"scan": nil},
		installed: map[string]string{
			"refs/heads/main": "m", "refs/heads/x": "old", "refs/heads/y": "old", "refs/heads/behind": "old",
			"refs/dolt/data": "olddata", "refs/tags/v0": "t0",
		},
	}
}

func (f *fakePush) record(method string, args ...any) error {
	f.calls = append(f.calls, call{method, args})
	return f.errs[method]
}

func (f *fakePush) Kind(_ context.Context, object string) (Kind, error) {
	kind, listed := f.kinds[object]
	if !listed {
		kind = DoltStore
	}
	return kind, f.record("Kind", object)
}

func (f *fakePush) IsAncestor(_ context.Context, old, new string) (bool, error) {
	return f.ancestor, f.record("IsAncestor", old, new)
}

func (f *fakePush) Resolve(_ context.Context, r Range) (Range, error) {
	if f.resolved != nil {
		return *f.resolved, f.record("Resolve", r)
	}
	return r, f.record("Resolve", r)
}

func (f *fakePush) Peel(_ context.Context, object string) ([]Annotation, string, error) {
	commit, listed := f.peeled[object]
	if !listed {
		commit = object
	}
	return f.tags, commit, f.record("Peel", object)
}

func (f *fakePush) List(_ context.Context, r Range) ([]Commit, error) {
	byRef := func(except string) bool { return strings.HasPrefix(except, "refs/") }
	if f.brought != nil && !slices.ContainsFunc(r.Except, byRef) {
		return f.brought, f.record("List", r)
	}
	return f.commits, f.record("List", r)
}

func (f *fakePush) Files(_ context.Context, r Range) ([]File, error) {
	return f.files, f.record("Files", r)
}

func (f *fakePush) MergeFiles(_ context.Context, m Merge) (Preview, error) {
	return f.merged, f.record("MergeFiles", m)
}

func (f *fakePush) runChecks(_ context.Context, r Request) (map[string][]Finding, error) {
	return f.found, f.record("RunChecks", r)
}

func (f *fakePush) ask(_ context.Context, folder string, input any) ([]string, error) {
	f.asked = append(f.asked, question{folder, input.(RefInput)})
	return f.reasons[folder], f.record("Ask", folder)
}

func (f *fakePush) lock(context.Context) (map[string]string, error) {
	f.steps = append(f.steps, "Lock")
	return f.installed, f.errs["Lock"]
}

func (f *fakePush) publish(_ context.Context, p []Publication) (Outcome, error) {
	f.steps = append(f.steps, "Publish")
	f.published = append(f.published, p)
	return f.outcome, f.publishErr
}

func (f *fakePush) markOutage() { f.steps = append(f.steps, "MarkOutage") }

func (f *fakePush) deps() PushDeps {
	return PushDeps{
		Commits: f, Ask: f.ask, RunChecks: f.runChecks, CheckNames: f.checkNames,
		Lock: f.lock, Publish: f.publish, MarkOutage: f.markOutage,
	}
}

func (f *fakePush) accept(t *testing.T, s Snapshot, us ...Update) string {
	t.Helper()
	return AcceptPush(t.Context(), "o/r", upstreamRemote, "worker-1", s, us, f.deps())
}

func (f *fakePush) checkNothingPublished(t *testing.T) {
	t.Helper()
	if len(f.published) != 0 {
		t.Errorf("published %+v, want nothing", f.published)
	}
}

func checkRefusal(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("refusal = %q, want %q", got, want)
	}
}

var upstreamRemote = Remote{Host: "github.com", Repo: RepoNamed("acme/api")}

func pushSnapshot() Snapshot {
	return Snapshot{
		Upstream:     "https://github.com/o/r",
		Head:         "main",
		BranchPrefix: "agents/",
		Heads:        map[string]string{"main": "m"},
		Agents:       map[string]string{"x": "old", "y": "old"},
		Tags:         map[string]string{"v0": "t0"},
		Dolt:         map[string]string{"data": "olddata"},
	}
}

var (
	branchUpdate = Update{"refs/heads/x", "old", "new"}
	doltUpdate   = Update{"refs/dolt/data", "olddata", "newdata"}
)

func TestAcceptPublishesOnce(t *testing.T) {
	f := passingPush()
	checkRefusal(t, f.accept(t, pushSnapshot(), branchUpdate, doltUpdate,
		Update{"refs/heads/main", "m", "new"}, Update{"refs/tags/v1", "", "new"}, Update{"refs/heads/y", "old", ""}), "")
	want := [][]Publication{{
		{Ref: "refs/heads/agents/x", Old: "old", New: "new"},
		{Ref: "refs/dolt/data", Old: "olddata", New: "newdata"},
		{Ref: "refs/heads/main", Old: "m", New: "new"},
		{Ref: "refs/tags/v1", New: "new"},
		{Ref: "refs/heads/agents/y", Old: "old"},
	}}
	if !reflect.DeepEqual(f.published, want) {
		t.Errorf("published %+v, want %+v", f.published, want)
	}
}

func TestAcceptFacts(t *testing.T) {
	added := Commit{ID: "c1", Parents: []CommitRef{{"c0"}}, Author: Person{"A", "a@example.com"}, Message: "Fix"}
	known := Commit{ID: "c0", Parents: []CommitRef{}}
	file := File{Path: "a", Source: FromCommit, Commit: CommitRef{"c1"}}
	merged := Preview{Status: MergeConflict, Files: []File{{Path: ".github/a", Source: FromMergePreview}}}
	toVet := []string{"new", "--not", "--glob=refs/relay/heads/*"}
	type facts struct {
		folder, kind, name, target, action string
		merged                             bool
		revisions                          []string
		listed                             Range
	}
	from := func(new string, except ...string) Range { return Range{New: new, Except: except} }
	noUpstream := Snapshot{Head: "main", BranchPrefix: "agents/"}
	withMain := noUpstream
	withMain.LocalHead = "m"
	noPrefix := pushSnapshot()
	noPrefix.BranchPrefix = ""
	belowPrefix := pushSnapshot()
	belowPrefix.Head = "agents/y"
	unborn := pushSnapshot()
	unborn.Head = "unborn"
	localToVet := []string{"new", "--not", "--glob=refs/heads/*"}
	for name, c := range map[string]struct {
		s        Snapshot
		u        Update
		ancestor bool
		want     facts
	}{
		"a new branch": {pushSnapshot(), Update{"refs/heads/fix", "", "new"}, true,
			facts{"branches", "branch", "fix", "agents/fix", "create", true, toVet, from("new", "m")}},
		"an agent's branch": {pushSnapshot(), branchUpdate, true,
			facts{"branches", "branch", "x", "agents/x", "update", true, toVet, from("new", "old")}},
		"a branch of the upstream": {pushSnapshot(), Update{"refs/heads/main", "m", "new"}, true,
			facts{"branches", "branch", "main", "main", "update", true, toVet, from("new", "m")}},
		"a rewrite": {pushSnapshot(), branchUpdate, false,
			facts{"branches", "branch", "x", "agents/x", "rewrite", true, toVet, from("new", "old")}},
		"a branch named like a Dolt ref": {pushSnapshot(), Update{"refs/heads/refs/dolt/data", "", "new"}, true,
			facts{"branches", "branch", "refs/dolt/data", "agents/refs/dolt/data", "create", true, toVet, from("new", "m")}},
		"no prefix": {noPrefix, Update{"refs/heads/fix", "", "new"}, true,
			facts{"branches", "branch", "fix", "fix", "create", true, toVet, from("new", "m")}},
		"a default branch below the prefix": {belowPrefix, Update{"refs/heads/fix", "", "new"}, true,
			facts{"branches", "branch", "fix", "agents/fix", "create", true, toVet, from("new", "old")}},
		"a default branch without a commit": {unborn, Update{"refs/heads/fix", "", "new"}, true,
			facts{"branches", "branch", "fix", "agents/fix", "create", false, toVet, from("new")}},
		"no upstream": {noUpstream, Update{"refs/heads/fix", "", "new"}, true,
			facts{"branches", "branch", "fix", "fix", "create", false, localToVet, from("new")}},
		"no upstream, and a default branch": {withMain, Update{"refs/heads/fix", "", "new"}, true,
			facts{"branches", "branch", "fix", "fix", "create", true, localToVet, from("new", "m")}},
		"a tag": {pushSnapshot(), Update{"refs/tags/v1", "", "new"}, true,
			facts{"tags", "tag", "v1", "v1", "create", false, toVet, from("new", "m")}},
		"a Dolt ref": {pushSnapshot(), doltUpdate, false,
			facts{"dolt", "dolt", "data", "data", "rewrite", false,
				[]string{"newdata", "--not", "--glob=refs/relay/heads/*", "refs/relay/dolt/data"}, from("newdata", "olddata")}},
		"a new Dolt ref": {pushSnapshot(), Update{"refs/dolt/other", "", "new"}, true,
			facts{"dolt", "dolt", "other", "other", "create", false, toVet, from("new")}},
	} {
		t.Run(name, func(t *testing.T) {
			f := passingPush()
			f.ancestor = c.ancestor
			f.commits, f.brought, f.files, f.merged = []Commit{added}, []Commit{added, known}, []File{file}, merged
			f.found = map[string][]Finding{"scan": {{ID: "i", Rule: "r", Path: "p", Commit: "c1", Message: "m"}}}

			checkRefusal(t, f.accept(t, c.s, c.u), "")

			listed := added
			listed.New = true
			want := RefInput{
				Actor: Named{"worker-1"}, Action: c.want.action, Repo: RepoName{Named{"o"}, "r"}, Remote: upstreamRemote,
				Ref: Ref{c.want.kind, c.want.name}, Target: Named{c.want.target}, DefaultBranch: Named{c.s.Head},
				Before: Tip{c.u.Old, CommitRef{c.u.Old}}, After: Tip{c.u.New, CommitRef{c.u.New}},
				Annotations: []Annotation{}, Commits: []Commit{listed, known}, Files: []File{file},
				Merge: MergeResult{MergeNone},
				Checks: map[string]CheckResult{"scan": {[]CheckFinding{
					{ID: "i", Rule: CheckRule{"r"}, Message: "m", Path: "p", Commit: CommitRef{"c1"}},
				}}},
			}
			if c.want.merged {
				want.Files, want.Merge.Status = append(want.Files, merged.Files...), merged.Status
			}
			if !reflect.DeepEqual(f.asked, []question{{c.want.folder, want}}) {
				t.Errorf("asked %+v\nwant %q %+v", f.asked, c.want.folder, want)
			}
			if !slices.ContainsFunc(f.calls, func(made call) bool {
				return reflect.DeepEqual(made, call{"List", []any{c.want.listed}})
			}) {
				t.Errorf("calls %+v, want the commits of %+v", f.calls, c.want.listed)
			}
			request := Request{
				Repo: "o/r", Actor: "worker-1", Kind: c.want.kind, Name: c.want.name, Target: c.want.target,
				Action: c.want.action, Revisions: strings.Join(c.want.revisions, " "),
			}
			ran := slices.IndexFunc(f.calls, func(c call) bool { return c.method == "RunChecks" })
			if ran < 0 || f.calls[ran].args[0] != request {
				t.Errorf("calls %+v, want a check told %+v", f.calls, request)
			}
		})
	}
}

// No branch holds what either tag leads to, so moving back brings no commit, and
// leads to a new one all the same.
func TestAcceptATagThatMovesBack(t *testing.T) {
	f := passingPush()
	f.tags = []Annotation{{ID: "tag", Name: "v0"}}
	f.peeled = map[string]string{"t0": "c1", "tag": "c0"}
	f.commits, f.brought = []Commit{{ID: "c0"}}, []Commit{}

	checkRefusal(t, f.accept(t, pushSnapshot(), Update{"refs/tags/v0", "t0", "tag"}), "")

	in := f.asked[0].input
	if want := []Commit{{ID: "c0", New: true}}; !reflect.DeepEqual(in.Commits, want) {
		t.Errorf("commits = %+v, want %+v", in.Commits, want)
	}
	if before, after := (Tip{"t0", CommitRef{"c1"}}), (Tip{"tag", CommitRef{"c0"}}); in.Before != before || in.After != after {
		t.Errorf("before %+v, after %+v; want %+v, %+v", in.Before, in.After, before, after)
	}
	if !reflect.DeepEqual(in.Annotations, f.tags) {
		t.Errorf("annotations = %+v, want those of the new object, %+v", in.Annotations, f.tags)
	}
}

func TestAcceptWithoutADefaultBranchRefuses(t *testing.T) {
	f := passingPush()
	s := pushSnapshot()
	s.Head = ""

	checkRefusal(t, f.accept(t, s, branchUpdate), "push refused: o/r: cannot tell the default branch: HEAD names none")

	f.checkNothingPublished(t)
}

func TestAcceptWithoutADefaultBranchUpstream(t *testing.T) {
	commit := map[string]string{"b": "c"}
	for name, c := range map[string]struct {
		heads, agents map[string]string
		want          string
	}{
		"an upstream without a branch": {nil, nil, ""},
		"with one of its own":          {commit, nil, "push refused: o/r: the upstream has branches and names none of them as its default; set its default branch"},
		"with one below the prefix":    {nil, commit, "push refused: o/r: the upstream has branches and names none of them as its default; set its default branch"},
	} {
		t.Run(name, func(t *testing.T) {
			f := passingPush()
			s := pushSnapshot()
			s.HeadGuessed, s.Heads, s.Agents = true, c.heads, c.agents

			checkRefusal(t, f.accept(t, s, Update{"refs/heads/z", "", "new"}), c.want)

			if asked := slices.Contains(f.methods(), "Ask"); asked != (c.want == "") {
				t.Errorf("calls = %q", f.methods())
			}
		})
	}
}

// Whoever refuses rewrites has to see one when what a tag held is gone.
func TestAcceptATagThatLedToNoCommit(t *testing.T) {
	for _, c := range []struct{ new, want string }{{"new", "rewrite"}, {"", "delete"}} {
		f := passingPush()
		f.peeled = map[string]string{"tree": ""}
		f.installed["refs/tags/v0"] = "tree"

		checkRefusal(t, f.accept(t, pushSnapshot(), Update{"refs/tags/v0", "tree", c.new}), "")

		if in := f.asked[0].input; in.Action != c.want || in.Before != (Tip{ID: "tree"}) {
			t.Errorf("to %q: action %q, before %+v; want %q", c.new, in.Action, in.Before, c.want)
		}
		if slices.Contains(f.methods(), "IsAncestor") {
			t.Error("asked whether a tree is an ancestor")
		}
	}
}

// The policy takes no null, so a list with nothing in it is empty.
func TestAcceptGivesEmptyListsNotNil(t *testing.T) {
	for name, c := range map[string]struct {
		checkNames []string
		found      map[string][]Finding
		want       map[string]CheckResult
	}{
		"no check configured": {nil, nil, map[string]CheckResult{}},
		"a check that finds nothing": {[]string{"scan"}, map[string][]Finding{"scan": nil},
			map[string]CheckResult{"scan": {[]CheckFinding{}}}},
	} {
		f := passingPush()
		f.checkNames, f.found = c.checkNames, c.found

		checkRefusal(t, f.accept(t, pushSnapshot(), branchUpdate), "")

		in := f.asked[0].input
		if in.Commits == nil || in.Files == nil || in.Annotations == nil || !reflect.DeepEqual(in.Checks, c.want) {
			t.Errorf("%s: asked %#v, want empty lists and the checks %#v", name, in, c.want)
		}
	}
}

// Filling in a check that did not run would read as one that found nothing.
func TestAcceptInventsNoResultOfACheck(t *testing.T) {
	f := passingPush()
	f.checkNames = []string{"scan", "other"}

	f.accept(t, pushSnapshot(), branchUpdate)

	if got := f.asked[0].input.Checks; !reflect.DeepEqual(got, map[string]CheckResult{"scan": {[]CheckFinding{}}}) {
		t.Errorf("checks = %#v, want what ran alone", got)
	}
}

func TestAcceptADeletion(t *testing.T) {
	f := passingPush()
	f.checkNames = []string{"a", "b"}
	f.commits, f.files = []Commit{{ID: "c"}}, []File{{Path: "a"}}

	checkRefusal(t, f.accept(t, pushSnapshot(), Update{"refs/heads/x", "old", ""}), "")

	if got := f.methods(); !slices.Equal(got, []string{"Ask"}) {
		t.Errorf("calls = %q, want the policy alone", got)
	}
	nothing := CheckResult{[]CheckFinding{}}
	want := RefInput{
		Actor: Named{"worker-1"}, Action: "delete", Repo: RepoName{Named{"o"}, "r"}, Remote: upstreamRemote,
		Ref: Ref{"branch", "x"}, Target: Named{"agents/x"}, DefaultBranch: Named{"main"},
		Before: Tip{"old", CommitRef{"old"}}, Annotations: []Annotation{}, Commits: []Commit{}, Files: []File{},
		Merge: MergeResult{MergeNone}, Checks: map[string]CheckResult{"a": nothing, "b": nothing},
	}
	if !reflect.DeepEqual(f.asked[0].input, want) {
		t.Errorf("asked %#v, want %#v", f.asked[0].input, want)
	}
}

func TestAcceptSteps(t *testing.T) {
	s := pushSnapshot()
	toVet := ToVet(s, branchUpdate)
	resolved := Range{New: "new", Except: []string{"base"}}
	f := passingPush()
	f.resolved = &resolved
	checkRefusal(t, f.accept(t, s, branchUpdate), "")
	merge, _ := MergeOf(s, branchUpdate)
	want := []call{
		{"Kind", []any{"new"}},
		{"IsAncestor", []any{"old", "new"}},
		{"Resolve", []any{toVet}},
		{"List", []any{resolved}},
		{"List", []any{Range{New: "new", Except: []string{"old"}}}},
		{"Files", []any{resolved}},
		{"MergeFiles", []any{merge}},
		{"RunChecks", []any{Request{
			Repo: "o/r", Actor: "worker-1", Kind: "branch", Name: "x", Target: "agents/x", Action: "update",
			Revisions: "new --not base",
		}}},
		{"Ask", []any{"branches"}},
	}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls = %+v\nwant %+v", f.calls, want)
	}
}

func TestAcceptLooksAtEveryRefAndShowsEveryReason(t *testing.T) {
	f := passingPush()
	f.reasons = map[string][]string{"branches": {"one", "two"}, "tags": {"three"}}

	got := f.accept(t, pushSnapshot(), branchUpdate, doltUpdate, Update{"refs/tags/v1", "", "new"})

	checkRefusal(t, got, "push refused: x: one\npush refused: x: two\npush refused: refs/tags/v1: three")
	f.checkNothingPublished(t)
	if len(f.steps) != 0 {
		t.Errorf("steps = %q, want none", f.steps)
	}
}

func TestAcceptShowsTwentyReasons(t *testing.T) {
	f := passingPush()
	reasons := make([]string, 15)
	for i := range reasons {
		reasons[i] = strconv.Itoa(i)
	}
	f.reasons = map[string][]string{"branches": reasons, "dolt": reasons}

	lines := strings.Split(f.accept(t, pushSnapshot(), branchUpdate, doltUpdate), "\n")

	if len(lines) != 21 || lines[19] != "push refused: refs/dolt/data: 4" ||
		lines[20] != "push refused: o/r: 10 more reasons were left out" {
		t.Errorf("%d lines: %q", len(lines), lines)
	}
}

func TestAcceptWhatCannotWork(t *testing.T) {
	create := func(ref string) Update { return Update{Ref: ref, New: "new"} }
	remove := func(ref, old string) Update { return Update{Ref: ref, Old: old} }
	const commit, tagOfATree = "new", "tree^{}"
	for name, c := range map[string]struct {
		kinds map[string]Kind
		us    []Update
		want  string
	}{
		"a ref of another namespace": {nil, []Update{create("refs/notes/x")},
			"push refused: refs/notes/x: is not a branch, a tag or a Dolt ref"},
		"a name outside refs": {nil, []Update{create("HEAD")}, "push refused: HEAD: is not a branch, a tag or a Dolt ref"},
		"the deletion of one": {nil, []Update{remove("refs/notes/x", "o")},
			"push refused: refs/notes/x: is not a branch, a tag or a Dolt ref"},
		"a branch of no commit": {map[string]Kind{commit: NotCommit}, []Update{create("refs/heads/z")},
			"push refused: z: requires a commit"},
		"a Dolt ref of no commit": {map[string]Kind{commit: NotCommit}, []Update{create("refs/dolt/z")},
			"push refused: refs/dolt/z: requires a commit"},
		"a Dolt ref without a manifest": {map[string]Kind{commit: PlainCommit}, []Update{create("refs/dolt/z")},
			"push refused: refs/dolt/z: requires a Dolt manifest"},
		"a tag that leads to no commit": {map[string]Kind{tagOfATree: NotCommit}, []Update{{"refs/tags/v1", "", "tree"}},
			"push refused: refs/tags/v1: requires a commit"},
		"a branch below one": {nil, []Update{create("refs/heads/x/y")}, "push refused: x/y: cannot exist beside x"},
		"a tag above one": {nil, []Update{create("refs/tags/r"), create("refs/tags/r/1")},
			"push refused: refs/tags/r: cannot exist beside refs/tags/r/1\n" +
				"push refused: refs/tags/r/1: cannot exist beside refs/tags/r"},
		"the first of several": {nil, []Update{create("refs/heads/z/b"), create("refs/heads/z/a"), create("refs/heads/z")},
			"push refused: z/b: cannot exist beside z\npush refused: z/a: cannot exist beside z\n" +
				"push refused: z: cannot exist beside z/a"},
		"below one the push deletes": {nil, []Update{remove("refs/heads/x", "old"), create("refs/heads/x/y")},
			"push refused: x/y: cannot exist beside x"},
		"above one the push deletes": {nil, []Update{create("refs/heads/d"), remove("refs/heads/d/e", "o")},
			"push refused: d: cannot exist beside d/e"},
		"all offenders": {map[string]Kind{commit: NotCommit}, []Update{create("refs/notes/x"), create("refs/heads/x/y")},
			"push refused: refs/notes/x: is not a branch, a tag or a Dolt ref\n" +
				"push refused: x/y: cannot exist beside x\npush refused: x/y: requires a commit"},
	} {
		t.Run(name, func(t *testing.T) {
			f := passingPush()
			f.kinds = c.kinds

			checkRefusal(t, f.accept(t, pushSnapshot(), c.us...), c.want)

			f.checkNothingPublished(t)
			if slices.ContainsFunc(f.methods(), func(method string) bool { return method != "Kind" }) {
				t.Errorf("calls = %q, want no policy and no check", f.methods())
			}
		})
	}
}

func TestAcceptRefusesNamesBesideThoseOfARepoWithoutUpstream(t *testing.T) {
	s := Snapshot{Head: "main", LocalRefs: []string{"refs/heads/a", "refs/tags/r/1"}}
	f := passingPush()

	checkRefusal(t, f.accept(t, s, Update{"refs/heads/good", "", "new"},
		Update{"refs/heads/a/b", "", "new"}, Update{"refs/tags/r", "", "new"}),
		"push refused: a/b: cannot exist beside a\npush refused: refs/tags/r: cannot exist beside refs/tags/r/1")

	if slices.ContainsFunc(f.methods(), func(method string) bool { return method != "Kind" }) {
		t.Errorf("calls = %q, want no policy and no check", f.methods())
	}
}

func TestAcceptAsksWhatATagLeadsTo(t *testing.T) {
	f := passingPush()
	f.kinds = map[string]Kind{"tag": NotCommit, "tag^{}": PlainCommit}

	checkRefusal(t, f.accept(t, pushSnapshot(), Update{"refs/tags/v1", "", "tag"}), "")
}

func TestAcceptTakesAHundredRefs(t *testing.T) {
	many := func(n int) []Update {
		us := make([]Update, n)
		for i := range us {
			us[i] = Update{Ref: fmt.Sprintf("refs/heads/b%d", i), New: "new"}
		}
		return us
	}
	f := passingPush()
	checkRefusal(t, f.accept(t, pushSnapshot(), many(MaxRefs)...), "")

	f = passingPush()
	checkRefusal(t, f.accept(t, pushSnapshot(), many(MaxRefs+1)...), "push refused: o/r: pushes 101 refs; 100 at most")
	f.checkNothingPublished(t)
	if len(f.calls) != 0 {
		t.Errorf("calls = %+v, want none", f.calls)
	}
}

func TestAcceptDependencyErrorRefuses(t *testing.T) {
	const uncheckable = "cannot check the commits: git broke"
	for method, want := range map[string]string{
		"Kind": uncheckable, "IsAncestor": uncheckable, "List": uncheckable, "Files": uncheckable,
		"Resolve": uncheckable, "MergeFiles": uncheckable, "RunChecks": "git broke", "Ask": "git broke",
	} {
		t.Run(method, func(t *testing.T) {
			f := passingPush()
			f.errs = map[string]error{method: errors.New("git broke")}

			checkRefusal(t, f.accept(t, pushSnapshot(), branchUpdate), "push refused: x: "+want)

			f.checkNothingPublished(t)
			asked := slices.Contains(f.methods(), "Ask")
			if asked != (method == "Ask") {
				t.Errorf("calls = %q: the policy was asked without the facts, or not at all", f.methods())
			}
		})
	}
}

func TestAcceptWithoutAMergeIntoTheDefaultBranch(t *testing.T) {
	f := passingPush()
	s := pushSnapshot()
	s.Head = "unborn"
	checkRefusal(t, f.accept(t, s, branchUpdate), "")
	if slices.Contains(f.methods(), "MergeFiles") {
		t.Error("asked for a merge into no branch")
	}
}

// bdRetries is pushRacePattern of bd 1.4.0 (cmd/bd/sync.go): bd sync pulls and pushes again on a refusal it matches.
var bdRetries = regexp.MustCompile(
	`(?i)behind|fast.?forward|not\s+(an\s+)?ancestor|stale\s+info|fetch\s+first|contains\s+work\s+that\s+you\s+do\s+not\s+have`)

func TestAcceptOutcomes(t *testing.T) {
	const (
		prefix      = "push refused: o/r: "
		moved       = prefix + "the upstream changed (non-fast-forward); fetch, merge and push again"
		unconfirmed = prefix + "the upstream did not confirm the push; push again later"
		refusedBy   = prefix + "the upstream refused it: "
	)
	failure := errors.New("socket closed")
	refused := func(detail string) Outcome { return Outcome{Result: Refused, Detail: detail} }
	tests := []struct {
		name    string
		outcome Outcome
		err     error
		want    string
	}{
		{"accepted", Outcome{Result: Accepted}, nil, ""},
		{"moved", Outcome{Result: Moved}, nil, moved},
		{"unreachable", Outcome{Result: Unreachable}, nil, unconfirmed},
		{"refused", refused("protected branch"), nil, refusedBy + "protected branch"},
		{"refused on two lines", refused("protected\nbranch"), nil, refusedBy + "protected branch"},
		{"refused as non-fast-forward", refused("[rejected] (non-fast-forward)"), nil,
			refusedBy + "[rejected] (non-f-ast-forward)"},
		{"refused as stale info", refused("[rejected] (stale info)"), nil, refusedBy + "[rejected] (s-tale info)"},
		{"refused in capitals", refused("Non-Fast-Forward, Stale  Info"), nil,
			refusedBy + "Non-F-ast-Forward, S-tale  Info"},
		{"refused with bd's other words", refused("behind; fetch first; not an ancestor; contains work that you do not have"), nil,
			refusedBy + "b-ehind; f-etch first; n-ot an ancestor; c-ontains work that you do not have"},
		{"refused with letters that fold to ASCII", refused("\u017ftale info; not an ance\u017ftor"), nil,
			refusedBy + "\u017f-tale info; n-ot an ance\u017ftor"},
		{"refused with words that only look like bd's", refused("see https://docs.github.com/fetch-help, contains a secret"), nil,
			refusedBy + "see https://docs.github.com/fetch-help, contains a secret"},
		{"error", Outcome{}, failure, unconfirmed},
		{"error beside an accepting outcome", Outcome{Result: Accepted}, failure, unconfirmed},
		{"zero outcome", Outcome{}, nil, unconfirmed},
		{"unknown result", Outcome{Result: Refused + 1}, nil, unconfirmed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := passingPush()
			f.outcome, f.publishErr = tt.outcome, tt.err
			got := f.accept(t, pushSnapshot(), branchUpdate, doltUpdate)
			checkRefusal(t, got, tt.want)
			// A retry only helps when the upstream moved.
			if retries := bdRetries.MatchString(got); retries != (tt.outcome.Result == Moved) {
				t.Errorf("refusal %q makes bd sync retry: %v", got, retries)
			}
		})
	}
}

// The repository's name may hold a phrase of bd's; the reason after it stays.
func TestAcceptMovedKeepsItsTextWhateverTheRepositoryIsCalled(t *testing.T) {
	f := passingPush()
	f.outcome = Outcome{Result: Moved}

	got := AcceptPush(t.Context(), "o/behind", upstreamRemote, "worker-1", pushSnapshot(), []Update{branchUpdate}, f.deps())

	checkRefusal(t, got, "push refused: o/b-ehind: the upstream changed (non-fast-forward); fetch, merge and push again")
}

func TestAcceptRemembersOnlyAnOutage(t *testing.T) {
	failure := errors.New("socket closed")
	tests := []struct {
		name    string
		outcome Outcome
		err     error
		want    []string
	}{
		{"accepted", Outcome{Result: Accepted}, nil, []string{"Lock", "Publish"}},
		{"moved", Outcome{Result: Moved}, nil, []string{"Lock", "Publish"}},
		{"refused", Outcome{Result: Refused}, nil, []string{"Lock", "Publish"}},
		{"error", Outcome{}, failure, []string{"Lock", "Publish"}},
		{"error beside unreachable", Outcome{Result: Unreachable}, failure, []string{"Lock", "Publish"}},
		{"unreachable", Outcome{Result: Unreachable}, nil, []string{"Lock", "Publish", "MarkOutage"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := passingPush()
			f.outcome, f.publishErr = tt.outcome, tt.err
			f.accept(t, pushSnapshot(), branchUpdate)
			if !slices.Equal(f.steps, tt.want) {
				t.Errorf("steps = %q, want %q", f.steps, tt.want)
			}
		})
	}
}

func TestAcceptNoRoomSendsNothing(t *testing.T) {
	f := passingPush()
	f.installed["refs/heads/x"] = "elsewhere"
	// Whatever else would fail, a ref that moved is what the pusher is told.
	f.publishErr = fmt.Errorf("%w: closed directory", ErrNotSent)
	got := f.accept(t, pushSnapshot(), branchUpdate)
	checkRefusal(t, got, "push refused: o/r: the upstream changed (non-fast-forward); fetch, merge and push again")
	if !bdRetries.MatchString(got) {
		t.Errorf("refusal %q does not make bd sync retry", got)
	}
	f.checkNothingPublished(t)
	if want := []string{"Lock"}; !slices.Equal(f.steps, want) {
		t.Errorf("steps = %q, want %q", f.steps, want)
	}
}

func TestAcceptNeverSentNamesItsReason(t *testing.T) {
	const prefix = "push refused: o/r: "
	reason := errors.New("fetch first: locked")
	tests := map[string]struct {
		fail  func(*fakePush)
		want  string
		steps []string
	}{
		"by Lock": {func(f *fakePush) { f.errs = map[string]error{"Lock": reason} },
			prefix + "f-etch first: locked", []string{"Lock"}},
		"by Publish": {func(f *fakePush) { f.publishErr = fmt.Errorf("%w: %w", ErrNotSent, reason) },
			prefix + "nothing was sent: f-etch first: locked", []string{"Lock", "Publish"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := passingPush()
			tt.fail(f)
			got := f.accept(t, pushSnapshot(), branchUpdate, doltUpdate)
			checkRefusal(t, got, tt.want)
			if bdRetries.MatchString(got) {
				t.Errorf("refusal %q makes bd sync retry", got)
			}
			if !slices.Equal(f.steps, tt.steps) {
				t.Errorf("steps = %q, want %q", f.steps, tt.steps)
			}
		})
	}
}

func TestAcceptWithoutUpstreamTakesNoLock(t *testing.T) {
	f := passingPush()
	checkRefusal(t, f.accept(t, Snapshot{Head: "main"}, Update{"refs/heads/z", "", "new"}), "")
	if len(f.steps) != 0 {
		t.Errorf("steps = %q, want none", f.steps)
	}
	if got := f.asked[0].folder; got != "branches" {
		t.Errorf("asked %q: a push without an upstream is judged too", got)
	}
}

// Names, reasons and Git's messages all reach the refusal, and each may hold
// words bd sync would retry on.
func TestAcceptBreaksRetryPhrasesInEveryRefusal(t *testing.T) {
	behind := Update{"refs/heads/behind", "old", "new"}
	tests := []struct {
		name string
		u    Update
		fail func(*fakePush)
		want string
	}{
		{"the policy's reason", behind, func(f *fakePush) {
			f.reasons = map[string][]string{"branches": {"changes fetch first.bin\nstale info"}}
		}, "push refused: b-ehind: changes f-etch first.bin s-tale info"},
		{"a ref of another namespace", Update{"refs/behind", "", "new"}, func(*fakePush) {},
			"push refused: refs/b-ehind: is not a branch, a tag or a Dolt ref"},
		{"a name beside it", Update{"refs/heads/behind/x", "", "new"}, func(*fakePush) {},
			"push refused: b-ehind/x: cannot exist beside b-ehind"},
		{"a check's error", branchUpdate, func(f *fakePush) {
			f.errs = map[string]error{"RunChecks": errors.New("fatal: not an ancestor")}
		}, "push refused: x: fatal: n-ot an ancestor"},
		{"Git's error", branchUpdate, func(f *fakePush) {
			f.errs = map[string]error{"List": errors.New("stale info")}
		}, "push refused: x: cannot check the commits: s-tale info"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := passingPush()
			s := pushSnapshot()
			s.Agents["behind"] = "old"
			tt.fail(f)
			got := f.accept(t, s, tt.u)
			checkRefusal(t, got, tt.want)
			if bdRetries.MatchString(got) {
				t.Errorf("refusal %q makes bd sync retry", got)
			}
		})
	}
}

// A fixed text that holds one of bd's phrases would reach the pusher split, or,
// written where the rule does not look, make bd sync retry. Reading the source
// covers the texts nobody thought to list here.
func TestNoFixedTextButTheMovedOneHoldsARetryPhrase(t *testing.T) {
	const moved = "the upstream changed (non-fast-forward); fetch, merge and push again"
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var sawMoved bool
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), source, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			switch {
			case err != nil:
				t.Fatalf("%s: %s: %v", source, literal.Value, err)
			case text == moved:
				sawMoved = true
			case text != pushRacePattern.String() && WithoutRetryPhrases(text) != text:
				t.Errorf("%s: %q is changed by WithoutRetryPhrases", source, text)
			}
			return true
		})
	}
	// Without it the exemption is stale, or the sources were not read.
	if !sawMoved {
		t.Errorf("no source holds %q", moved)
	}
}
