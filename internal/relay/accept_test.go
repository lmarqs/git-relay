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

// fakePush stands in for every dependency of a push and records what it is asked.
type fakePush struct {
	kind              Kind
	ancestor, octopus bool
	touches           string
	blob              string
	mergeTouches      string
	findings          Findings
	errs              map[string]error // by method
	outcome           Outcome
	publishErr        error
	installed         map[string]string

	calls     []call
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

// passingPush answers so that every check passes and the upstream accepts.
func passingPush() *fakePush {
	return &fakePush{
		kind: DoltStore, ancestor: true, outcome: Outcome{Result: Accepted},
		installed: map[string]string{
			"refs/heads/main": "m", "refs/heads/x": "old", "refs/heads/y": "old", "refs/heads/behind": "old",
			"refs/dolt/data": "olddata",
		},
	}
}

func (f *fakePush) record(method string, args ...any) error {
	f.calls = append(f.calls, call{method, args})
	return f.errs[method]
}

func (f *fakePush) Kind(_ context.Context, object string) (Kind, error) {
	return f.kind, f.record("Kind", object)
}

func (f *fakePush) IsAncestor(_ context.Context, old, new string) (bool, error) {
	return f.ancestor, f.record("IsAncestor", old, new)
}

func (f *fakePush) HasOctopus(_ context.Context, r Range) (bool, error) {
	return f.octopus, f.record("HasOctopus", r)
}

func (f *fakePush) Touches(_ context.Context, r Range, paths []string) (string, error) {
	return f.touches, f.record("Touches", r, paths)
}

func (f *fakePush) MergeTouches(_ context.Context, m Merge, paths []string) (string, error) {
	return f.mergeTouches, f.record("MergeTouches", m, paths)
}

func (f *fakePush) BlobOver(_ context.Context, r Range, bytes int64) (string, error) {
	return f.blob, f.record("BlobOver", r, bytes)
}

func (f *fakePush) scan(_ context.Context, r Range) (Findings, error) {
	return f.findings, f.record("Scan", r)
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
	return PushDeps{Commits: f, Scan: f.scan, Lock: f.lock, Publish: f.publish, MarkOutage: f.markOutage}
}

func (f *fakePush) accept(t *testing.T, actor string, s Snapshot, us ...Update) string {
	t.Helper()
	return AcceptPush(t.Context(), actor, s, us, f.deps())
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

func pushSnapshot() Snapshot {
	return Snapshot{
		Upstream:   "https://github.com/o/r",
		Head:       "main",
		Heads:      map[string]string{"main": "m"},
		Agents:     map[string]string{"x": "old", "y": "old"},
		Dolt:       map[string]string{"data": "olddata"},
		DoltPolicy: []string{"refs/dolt/data"},

		ProtectedPaths: []string{".github", "infra"},
	}
}

var (
	branchUpdate = Update{"refs/heads/x", "old", "new"}
	doltUpdate   = Update{"refs/dolt/data", "olddata", "newdata"}
)

func TestAcceptPublishesOnce(t *testing.T) {
	f := passingPush()
	checkRefusal(t, f.accept(t, "worker-1", pushSnapshot(), branchUpdate, doltUpdate), "")
	want := [][]Publication{{
		{Ref: "refs/heads/agents/x", Old: "old", New: "new"},
		{Ref: "refs/dolt/data", Old: "olddata", New: "newdata"},
	}}
	if !reflect.DeepEqual(f.published, want) {
		t.Errorf("published %+v, want %+v", f.published, want)
	}
}

func TestAcceptRefusedRefPublishesNothing(t *testing.T) {
	t.Run("by Judge, before any check", func(t *testing.T) {
		f := passingPush()
		got := f.accept(t, "worker-1", pushSnapshot(), branchUpdate,
			Update{"refs/heads/main", "m", "new"}, Update{"refs/tags/v1", "", "new"})
		checkRefusal(t, got, "main belongs to the upstream; push a new branch")
		f.checkNothingPublished(t)
		if len(f.calls) != 0 {
			t.Errorf("calls = %+v, want none", f.calls)
		}
	})
	t.Run("by Scan", func(t *testing.T) {
		f := passingPush()
		second := Range{New: "second", Except: ToVet(pushSnapshot(), branchUpdate).Except}
		scan := func(_ context.Context, r Range) (Findings, error) {
			return Findings{Found: reflect.DeepEqual(r, second)}, nil
		}
		d := f.deps()
		d.Scan = scan
		got := AcceptPush(t.Context(), "worker-1", pushSnapshot(),
			[]Update{branchUpdate, {"refs/heads/y", "old", "second"}}, d)
		checkRefusal(t, got, "push refused: y carries a secret gitleaks found; remove it from history")
		f.checkNothingPublished(t)
	})
}

func TestAcceptRefusesBranchesOfOnePushThatCannotCoexist(t *testing.T) {
	parent := Update{"refs/heads/foo", "", "new"}
	child := Update{"refs/heads/foo/bar", "", "new"}
	tests := []struct {
		name string
		us   []Update
		want string
	}{
		{"parent first", []Update{parent, child}, "push refused: foo/bar cannot exist beside foo"},
		{"child first", []Update{child, parent}, "push refused: foo cannot exist beside foo/bar"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := passingPush()
			checkRefusal(t, f.accept(t, "worker-1", pushSnapshot(), tt.us...), tt.want)
			f.checkNothingPublished(t)
			if len(f.calls) != 0 {
				t.Errorf("calls = %+v, want none", f.calls)
			}
		})
	}
}

func TestAcceptCheckOrder(t *testing.T) {
	f := &fakePush{kind: NotCommit, octopus: true, touches: "infra", blob: "big.bin", findings: Findings{Found: true}}
	steps := []struct {
		want string
		fix  func()
	}{
		{"refs/heads/x requires a commit", func() { f.kind = PlainCommit }},
		{"push refused: x rewrites commits already pushed; push a new branch", func() { f.ancestor = true }},
		{"push refused: x has an octopus merge; workers may merge two parents at most", func() { f.octopus = false }},
		{"push refused: x changes infra, a protected path", func() { f.touches = "" }},
		{"push refused: x adds big.bin, over 5 MiB", func() { f.blob = "" }},
		{"push refused: x carries a secret gitleaks found; remove it from history", func() { f.findings = Findings{} }},
	}
	for _, step := range steps {
		checkRefusal(t, f.accept(t, "worker-1", pushSnapshot(), branchUpdate), step.want)
		f.checkNothingPublished(t)
		step.fix()
	}
}

func TestAcceptWithoutProtectedPaths(t *testing.T) {
	f := passingPush()
	s := pushSnapshot()
	s.ProtectedPaths = nil
	checkRefusal(t, f.accept(t, "worker-1", s, branchUpdate), "")
	if slices.Contains(f.methods(), "Touches") || slices.Contains(f.methods(), "MergeTouches") {
		t.Error("asked for changes to no paths")
	}
}

func TestMergeOf(t *testing.T) {
	s := pushSnapshot()
	s.Heads["develop"] = "d"
	for head, want := range map[string]Merge{
		"main":     {New: "new", Into: "m", Upstream: []string{"d", "m"}},
		"agents/x": {New: "new", Into: "old", Upstream: []string{"d", "m", "old"}},
		"x":        {},
		"agents/z": {},
	} {
		s.Head = head
		if got, ok := MergeOf(s, branchUpdate); !reflect.DeepEqual(got, want) || ok != (want.Into != "") {
			t.Errorf("with the default branch %s: %+v, %v; want %+v", head, got, ok, want)
		}
	}
}

func TestAcceptWithoutADefaultBranchUpstream(t *testing.T) {
	f := passingPush()
	s := pushSnapshot()
	s.Head = "unborn"
	checkRefusal(t, f.accept(t, "worker-1", s, branchUpdate), "")
	if slices.Contains(f.methods(), "MergeTouches") {
		t.Error("asked for a merge into no branch")
	}
}

func TestAcceptStopsAtTheFirstRefusedRef(t *testing.T) {
	f := passingPush()
	f.octopus = true
	got := f.accept(t, "worker-1", pushSnapshot(), branchUpdate, doltUpdate)
	checkRefusal(t, got, "push refused: x has an octopus merge; workers may merge two parents at most")
	f.checkNothingPublished(t)
	want := []string{"Kind", "IsAncestor", "HasOctopus"}
	if got := f.methods(); !slices.Equal(got, want) {
		t.Errorf("checks = %q, want %q", got, want)
	}
}

func TestAcceptContentRules(t *testing.T) {
	lookalike := Update{"refs/heads/refs/dolt/data", "", "new"}
	tests := []struct {
		name string
		u    Update
		fail func(*fakePush)
		want string
	}{
		{"octopus", branchUpdate, func(f *fakePush) { f.octopus = true },
			"push refused: x has an octopus merge; workers may merge two parents at most"},
		{"protected path", branchUpdate, func(f *fakePush) { f.touches = "infra" },
			"push refused: x changes infra, a protected path"},
		{"protected path once merged", branchUpdate, func(f *fakePush) { f.mergeTouches = "infra" },
			"push refused: x changes infra, a protected path, once merged into main"},
		{"blob", branchUpdate, func(f *fakePush) { f.blob = "a b.bin" },
			"push refused: x adds a b.bin, over 5 MiB"},
		{"Dolt blob", doltUpdate, func(f *fakePush) { f.blob = "part" },
			"push refused: refs/dolt/data adds part, over 100 MiB"},
		{"blob on a branch named like a Dolt ref", lookalike, func(f *fakePush) { f.blob = "part" },
			"push refused: refs/dolt/data adds part, over 5 MiB"},
		{"secrets", branchUpdate, func(f *fakePush) {
			f.findings = Findings{Found: true, Fingerprints: []string{"c1:a:rule:1", "c2:b:rule:2"}}
		}, "push refused: x carries a secret gitleaks found; remove it from history\n  c1:a:rule:1\n  c2:b:rule:2"},
		{"secrets without fingerprints", branchUpdate, func(f *fakePush) { f.findings = Findings{Found: true} },
			"push refused: x carries a secret gitleaks found; remove it from history"},
		{"not a fast-forward", branchUpdate, func(f *fakePush) { f.ancestor = false },
			"push refused: x rewrites commits already pushed; push a new branch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := passingPush()
			tt.fail(f)
			checkRefusal(t, f.accept(t, "worker-1", pushSnapshot(), tt.u), tt.want)
			f.checkNothingPublished(t)
		})
	}
}

func TestAcceptChecksWhatTheUpstreamLacks(t *testing.T) {
	newBranch := Update{"refs/heads/z", "", "new"}
	lookalike := Update{"refs/heads/refs/dolt/data", "", "new"}
	s := pushSnapshot()
	s.Heads["develop"] = "d"
	checks := func(u Update, maxBlob int64) []call {
		r := ToVet(s, u)
		paths := []string{".github", "infra"}
		calls := []call{{"HasOctopus", []any{r}}, {"Touches", []any{r, paths}}}
		if u != doltUpdate {
			calls = append(calls, call{"MergeTouches", []any{Merge{New: u.New, Into: "m", Upstream: []string{"d", "m"}}, paths}})
		}
		return append(calls, call{"BlobOver", []any{r, maxBlob}}, call{"Scan", []any{r}})
	}
	kind := func(u Update) call { return call{"Kind", []any{u.New}} }
	tests := []struct {
		name string
		u    Update
		want []call
	}{
		{"new branch", newBranch, append([]call{kind(newBranch)}, checks(newBranch, 5<<20)...)},
		{"existing branch", branchUpdate,
			append([]call{kind(branchUpdate), {"IsAncestor", []any{"old", "new"}}}, checks(branchUpdate, 5<<20)...)},
		{"Dolt ref", doltUpdate, append([]call{kind(doltUpdate)}, checks(doltUpdate, 100<<20)...)},
		{"branch named like a Dolt ref", lookalike, append([]call{kind(lookalike)}, checks(lookalike, 5<<20)...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := passingPush()
			checkRefusal(t, f.accept(t, "worker-1", s, tt.u), "")
			if !reflect.DeepEqual(f.calls, tt.want) {
				t.Errorf("calls = %+v, want %+v", f.calls, tt.want)
			}
		})
	}
}

func TestAcceptDolt(t *testing.T) {
	tests := []struct {
		name     string
		kind     Kind
		ancestor bool
		want     string
	}{
		{"not a commit", NotCommit, true, "refs/dolt/data requires a commit"},
		{"commit without a manifest", PlainCommit, true, "refs/dolt/data requires a Dolt manifest"},
		{"replaced store", DoltStore, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := passingPush()
			f.kind, f.ancestor = tt.kind, tt.ancestor
			checkRefusal(t, f.accept(t, "worker-1", pushSnapshot(), doltUpdate), tt.want)
			if tt.want != "" {
				f.checkNothingPublished(t)
			} else if len(f.published) != 1 {
				t.Errorf("published %+v, want one call", f.published)
			}
		})
	}
}

func TestAcceptDependencyErrorRefuses(t *testing.T) {
	for _, method := range []string{"Kind", "IsAncestor", "HasOctopus", "Touches", "MergeTouches", "BlobOver"} {
		t.Run(method, func(t *testing.T) {
			f := passingPush()
			f.errs = map[string]error{method: errors.New("git broke")}
			got := f.accept(t, "worker-1", pushSnapshot(), branchUpdate)
			checkRefusal(t, got, "push refused: x: cannot check the commits: git broke")
			f.checkNothingPublished(t)
		})
	}
	t.Run("Scan", func(t *testing.T) {
		f := passingPush()
		f.errs = map[string]error{"Scan": errors.New("gitleaks is missing\nexit status 127\n")}
		got := f.accept(t, "worker-1", pushSnapshot(), branchUpdate)
		checkRefusal(t, got, "push refused: x secret scanner unavailable\n"+
			"  gitleaks is missing\n  exit status 127")
		f.checkNothingPublished(t)
	})
}

func TestAcceptShowsTheEndOfAScanError(t *testing.T) {
	f := passingPush()
	f.errs = map[string]error{"Scan": errors.New("one\ntwo\nthree\nfour\nfive\nsix\n")}
	got := f.accept(t, "worker-1", pushSnapshot(), branchUpdate)
	checkRefusal(t, got, "push refused: x secret scanner unavailable\n"+
		"  two\n  three\n  four\n  five\n  six")
}

func TestAcceptKeepsATrailingBlankLineOfAScanError(t *testing.T) {
	f := passingPush()
	f.errs = map[string]error{"Scan": errors.New("one\ntwo\nthree\nfour\nfive\nsix\n\n")}
	got := f.accept(t, "worker-1", pushSnapshot(), branchUpdate)
	checkRefusal(t, got, "push refused: x secret scanner unavailable\n"+
		"  three\n  four\n  five\n  six\n  ")
}

// bdRetries is pushRacePattern of bd 1.4.0 (cmd/bd/sync.go): bd sync pulls and pushes again on a refusal it matches.
var bdRetries = regexp.MustCompile(
	`(?i)behind|fast.?forward|not\s+(an\s+)?ancestor|stale\s+info|fetch\s+first|contains\s+work\s+that\s+you\s+do\s+not\s+have`)

func TestAcceptOutcomes(t *testing.T) {
	const (
		refs        = "push refused: refs/heads/x, refs/dolt/data: "
		moved       = refs + "the upstream changed (non-fast-forward); fetch, merge and push again"
		unconfirmed = refs + "the upstream did not confirm the push; push again later"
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
		{"refused", refused("protected branch"), nil, refs + "the upstream refused it: protected branch"},
		{"refused as non-fast-forward", refused("[rejected] (non-fast-forward)"), nil,
			refs + "the upstream refused it: [rejected] (non-f-ast-forward)"},
		{"refused as stale info", refused("[rejected] (stale info)"), nil,
			refs + "the upstream refused it: [rejected] (s-tale info)"},
		{"refused in capitals", refused("Non-Fast-Forward, Stale  Info"), nil,
			refs + "the upstream refused it: Non-F-ast-Forward, S-tale  Info"},
		{"refused with bd's other words", refused("behind; fetch first; not an ancestor; contains work that you do not have"), nil,
			refs + "the upstream refused it: b-ehind; f-etch first; n-ot an ancestor; c-ontains work that you do not have"},
		{"refused with letters that fold to ASCII", refused("\u017ftale info; not an ance\u017ftor"), nil,
			refs + "the upstream refused it: \u017f-tale info; n-ot an ance\u017ftor"},
		{"refused with words that only look like bd's", refused("see https://docs.github.com/fetch-help, contains a secret"), nil,
			refs + "the upstream refused it: see https://docs.github.com/fetch-help, contains a secret"},
		{"error", Outcome{}, failure, unconfirmed},
		{"error beside an accepting outcome", Outcome{Result: Accepted}, failure, unconfirmed},
		{"zero outcome", Outcome{}, nil, unconfirmed},
		{"unknown result", Outcome{Result: Refused + 1}, nil, unconfirmed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := passingPush()
			f.outcome, f.publishErr = tt.outcome, tt.err
			got := f.accept(t, "worker-1", pushSnapshot(), branchUpdate, doltUpdate)
			checkRefusal(t, got, tt.want)
			// A retry only helps when the upstream moved.
			if retries := bdRetries.MatchString(got); retries != (tt.outcome.Result == Moved) {
				t.Errorf("refusal %q makes bd sync retry: %v", got, retries)
			}
		})
	}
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
			f.accept(t, "worker-1", pushSnapshot(), branchUpdate)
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
	got := f.accept(t, "worker-1", pushSnapshot(), branchUpdate)
	checkRefusal(t, got, "push refused: refs/heads/x: the upstream changed (non-fast-forward); fetch, merge and push again")
	if !bdRetries.MatchString(got) {
		t.Errorf("refusal %q does not make bd sync retry", got)
	}
	f.checkNothingPublished(t)
	if want := []string{"Lock"}; !slices.Equal(f.steps, want) {
		t.Errorf("steps = %q, want %q", f.steps, want)
	}
}

func TestAcceptNeverSentNamesItsReason(t *testing.T) {
	const refs = "push refused: refs/heads/x, refs/dolt/data: "
	reason := errors.New("fetch first: locked")
	tests := map[string]struct {
		fail  func(*fakePush)
		want  string
		steps []string
	}{
		"by Lock": {func(f *fakePush) { f.errs = map[string]error{"Lock": reason} },
			refs + "f-etch first: locked", []string{"Lock"}},
		"by Publish": {func(f *fakePush) { f.publishErr = fmt.Errorf("%w: %w", ErrNotSent, reason) },
			refs + "nothing was sent: f-etch first: locked", []string{"Lock", "Publish"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := passingPush()
			tt.fail(f)
			got := f.accept(t, "worker-1", pushSnapshot(), branchUpdate, doltUpdate)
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

func TestAcceptNothingToPublishTakesNoLock(t *testing.T) {
	f := passingPush()
	checkRefusal(t, f.accept(t, "worker-1", Snapshot{Head: "main"}, Update{"refs/heads/z", "", "new"}), "")
	if len(f.steps) != 0 {
		t.Errorf("steps = %q, want none", f.steps)
	}
}

// Names, paths, fingerprints and Git's messages all reach the refusal, and each
// may hold words bd sync would retry on.
func TestAcceptBreaksRetryPhrasesInEveryRefusal(t *testing.T) {
	behind := Update{"refs/heads/behind", "old", "new"}
	const scanFailed = "push refused: x secret scanner unavailable\n  "
	tests := []struct {
		name, actor string
		u           Update
		fail        func(*fakePush)
		want        string
	}{
		{"actor", "stale info", branchUpdate, func(*fakePush) {},
			"push refused: unknown git actor 's-tale info'; the key's authorized_keys line must set GIT_ACTOR"},
		{"name rule", "worker-1", Update{"refs/heads/behind", "old", ""}, func(*fakePush) {},
			"workers cannot delete branches: b-ehind"},
		{"ref", "worker-1", behind, func(f *fakePush) { f.kind = NotCommit },
			"refs/heads/b-ehind requires a commit"},
		{"blob path", "worker-1", branchUpdate, func(f *fakePush) { f.blob = "fetch first.bin" },
			"push refused: x adds f-etch first.bin, over 5 MiB"},
		{"fingerprint", "worker-1", branchUpdate, func(f *fakePush) {
			f.findings = Findings{Found: true, Fingerprints: []string{"c1:behind.txt:rule:1"}}
		}, "push refused: x carries a secret gitleaks found; remove it from history\n  c1:b-ehind.txt:rule:1"},
		{"scanner's error", "worker-1", branchUpdate, func(f *fakePush) {
			f.errs = map[string]error{"Scan": errors.New("fatal: not an ancestor")}
		}, scanFailed + "fatal: n-ot an ancestor"},
		{"Git's error", "worker-1", branchUpdate, func(f *fakePush) {
			f.errs = map[string]error{"HasOctopus": errors.New("stale info")}
		}, "push refused: x: cannot check the commits: s-tale info"},
		{"unconfirmed push", "worker-1", behind, func(f *fakePush) { f.publishErr = errors.New("socket closed") },
			"push refused: refs/heads/b-ehind: the upstream did not confirm the push; push again later"},
		{"upstream's refusal", "worker-1", behind, func(f *fakePush) { f.outcome = Outcome{Result: Refused, Detail: "behind"} },
			"push refused: refs/heads/b-ehind: the upstream refused it: b-ehind"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := passingPush()
			tt.fail(f)
			got := f.accept(t, tt.actor, pushSnapshot(), tt.u)
			checkRefusal(t, got, tt.want)
			if bdRetries.MatchString(got) {
				t.Errorf("refusal %q makes bd sync retry", got)
			}
		})
	}
	t.Run("moved ref is left as it is", func(t *testing.T) {
		f := passingPush()
		f.outcome = Outcome{Result: Moved}
		checkRefusal(t, f.accept(t, "worker-1", pushSnapshot(), behind),
			"push refused: refs/heads/behind: the upstream changed (non-fast-forward); fetch, merge and push again")
	})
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

func TestAcceptUserWithoutUpstreamSkipsChecks(t *testing.T) {
	s := Snapshot{Head: "main", ProtectedPaths: []string{".github"}}
	u := Update{"refs/heads/x", "", "new"}
	t.Run("user", func(t *testing.T) {
		f := passingPush()
		checkRefusal(t, f.accept(t, "user-x", s, u), "")
		f.checkNothingPublished(t)
		if len(f.calls) != 0 {
			t.Errorf("calls = %+v, want none", f.calls)
		}
	})
	t.Run("worker", func(t *testing.T) {
		f := passingPush()
		checkRefusal(t, f.accept(t, "worker-1", s, u), "")
		f.checkNothingPublished(t)
		if got, want := f.methods(), []string{"Kind", "HasOctopus", "Touches", "BlobOver", "Scan"}; !slices.Equal(got, want) {
			t.Errorf("checks = %q, want %q", got, want)
		}
	})
}
