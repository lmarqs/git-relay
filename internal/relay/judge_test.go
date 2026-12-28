package relay

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

const lockedReceive = "managed refs require a locked receive on a mirrored repo and cannot be deleted: "

func refused(text string) Decision { return Decision{Refusal: text} }

func published(ref, old, new string) Decision {
	return Decision{Vet: true, Publish: &Publication{Ref: ref, Old: old, New: new}}
}

func checkDecision(t *testing.T, actor string, s Snapshot, u Update, want Decision) {
	t.Helper()
	if got := Judge(actor, s, u); !reflect.DeepEqual(got, want) {
		t.Errorf("Judge(%q, %+v) = %s, want %s", actor, u, describe(got), describe(want))
	}
}

func describe(d Decision) string {
	if d.Publish == nil {
		return fmt.Sprintf("{Refusal:%q Vet:%v}", d.Refusal, d.Vet)
	}
	return fmt.Sprintf("{Refusal:%q Vet:%v Publish:%+v}", d.Refusal, d.Vet, *d.Publish)
}

func TestJudgeDoltPolicyPrefixes(t *testing.T) {
	update := func(ref string) Update { return Update{Ref: ref, Old: "", New: "new"} }
	admitted := func(ref string) Decision { return published(ref, "", "new") }
	notAdmitted := func(ref string) Decision { return refused("workers push only branches: " + ref) }
	tests := []struct {
		pattern, ref string
		want         func(string) Decision
	}{
		{"refs/dolt/data/", "refs/dolt/data/x", admitted},
		{"refs/dolt/data/", "refs/dolt/data", notAdmitted},
		{"refs/dolt/data/", "refs/dolt/database/x", notAdmitted},
		{"refs/dolt/data", "refs/dolt/data", admitted},
		{"refs/dolt/data", "refs/dolt/data/x", notAdmitted},
	}
	for _, tt := range tests {
		s := Snapshot{Upstream: "https://github.com/o/r", DoltPolicy: []string{tt.pattern}}
		checkDecision(t, "worker-1", s, update(tt.ref), tt.want(tt.ref))
	}
}

func TestJudgeWithUpstream(t *testing.T) {
	s := Snapshot{
		Upstream:   "https://github.com/o/r",
		Head:       "main",
		Heads:      map[string]string{"main": "m", "dev": "d", "foo": "f"},
		Agents:     map[string]string{"fix": "x", "baz/qux": "q"},
		DoltPolicy: []string{"refs/dolt/data"},
	}
	tests := []struct {
		name string
		u    Update
		want Decision
	}{
		{"new branch", Update{"refs/heads/x", "", "new"}, published("refs/heads/agents/x", "", "new")},
		{"update of an agent branch", Update{"refs/heads/fix", "old", "new"}, published("refs/heads/agents/fix", "old", "new")},
		{"upstream branch", Update{"refs/heads/dev", "old", "new"}, refused("dev belongs to the upstream; push a new branch")},
		{"upstream default branch", Update{"refs/heads/main", "old", "new"}, refused("main belongs to the upstream; push a new branch")},
		{"delete", Update{"refs/heads/x", "old", ""}, refused("workers cannot delete branches: x")},
		{"delete of an upstream branch", Update{"refs/heads/dev", "old", ""}, refused("workers cannot delete branches: dev")},
		{"below a branch", Update{"refs/heads/foo/bar", "", "new"}, refused("push refused: foo/bar cannot exist beside foo")},
		{"above a branch", Update{"refs/heads/baz", "", "new"}, refused("push refused: baz cannot exist beside baz/qux")},
		{"tag", Update{"refs/tags/v1", "", "new"}, refused("workers push only branches: refs/tags/v1")},
		{"opted-in Dolt ref", Update{"refs/dolt/data", "old", "new"}, published("refs/dolt/data", "old", "new")},
		{"other Dolt ref", Update{"refs/dolt/other", "", "new"}, refused("workers push only branches: refs/dolt/other")},
		{"delete of a Dolt ref", Update{"refs/dolt/data", "old", ""}, refused(lockedReceive + "refs/dolt/data")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, actor := range []string{"worker-1", "user-x"} {
				checkDecision(t, actor, s, tt.u, tt.want)
			}
		})
	}
}

func TestJudgeNamesTheFirstConflictInOrder(t *testing.T) {
	s := Snapshot{
		Upstream: "https://github.com/o/r",
		Heads:    map[string]string{"baz/d": "1", "baz/b": "2"},
		Agents:   map[string]string{"baz/c": "3", "baz/a": "4", "baz/e": "5"},
	}
	// Repeated because map iteration order varies from run to run.
	for range 20 {
		checkDecision(t, "worker-1", s, Update{"refs/heads/baz", "", "new"},
			refused("push refused: baz cannot exist beside baz/a"))
	}
}

func TestJudgeWithoutUpstream(t *testing.T) {
	s := Snapshot{Head: "main", DoltPolicy: []string{"refs/dolt/data"}}
	vet := Decision{Vet: true}
	tests := []struct {
		name  string
		actor string
		u     Update
		want  Decision
	}{
		{"new branch", "worker-1", Update{"refs/heads/x", "", "new"}, vet},
		{"update", "worker-1", Update{"refs/heads/x", "old", "new"}, vet},
		{"default branch", "worker-1", Update{"refs/heads/main", "old", "new"}, refused("main is the default branch; push a new branch")},
		{"delete", "worker-1", Update{"refs/heads/x", "old", ""}, refused("workers cannot delete branches: x")},
		{"tag", "worker-1", Update{"refs/tags/v1", "", "new"}, refused("workers push only branches: refs/tags/v1")},
		{"opted-in Dolt ref", "worker-1", Update{"refs/dolt/data", "old", "new"}, refused(lockedReceive + "refs/dolt/data")},
		{"other Dolt ref", "worker-1", Update{"refs/dolt/other", "", "new"}, refused("workers push only branches: refs/dolt/other")},
		{"user on the default branch", "user-x", Update{"refs/heads/main", "old", "new"}, Decision{}},
		{"user deleting", "user-x", Update{"refs/heads/x", "old", ""}, Decision{}},
		{"user tag", "user-x", Update{"refs/tags/v1", "", "new"}, Decision{}},
		{"user Dolt ref", "user-x", Update{"refs/dolt/data", "old", "new"}, Decision{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkDecision(t, tt.actor, s, tt.u, tt.want)
		})
	}
}

func TestJudgeUnknownActor(t *testing.T) {
	u := Update{"refs/heads/x", "", "new"}
	for _, actor := range []string{"", "admin", "worker", "user"} {
		want := refused("push refused: unknown git actor '" + actor + "'; the key's authorized_keys line must set GIT_ACTOR")
		for _, s := range []Snapshot{{Head: "main"}, {Head: "main", Upstream: "https://github.com/o/r"}} {
			checkDecision(t, actor, s, u, want)
		}
	}
}

func TestToVet(t *testing.T) {
	mirrored := Snapshot{Upstream: "https://github.com/o/r", Dolt: map[string]string{"data": "d"}}
	noData := Snapshot{Upstream: "https://github.com/o/r"}
	base := []string{"refs/relay/heads/*"}
	tests := []struct {
		name string
		s    Snapshot
		ref  string
		want []string
	}{
		{"branch", mirrored, "refs/heads/x", base},
		{"branch named like a Dolt ref", mirrored, "refs/heads/refs/dolt/data", base},
		{"Dolt ref the upstream has", mirrored, "refs/dolt/data", append(slices.Clone(base), "refs/relay/dolt/data")},
		{"Dolt ref the upstream lacks", noData, "refs/dolt/data", base},
		{"no upstream", Snapshot{}, "refs/heads/x", []string{"refs/*"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ToVet(tt.s, Update{tt.ref, "old", "new"})
			want := Range{New: "new", Except: tt.want}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("ToVet(%q) = %+v, want %+v", tt.ref, got, want)
			}
		})
	}
}

func TestPublishable(t *testing.T) {
	tests := []struct {
		ref  string
		want bool
	}{
		{"refs/heads/agents/x", true},
		{"refs/heads/agents/fix/y", true},
		{"refs/heads/main", true},
		{"refs/heads/refs/heads/x", true},
		{"refs/heads/-x", true},
		{"refs/heads/a.b@c", true},
		{"refs/tags/v1", true},
		{"refs/tags/release/v1", true},
		{"refs/dolt/data", true},
		{"", false},
		{"HEAD", false},
		{"main", false},
		{"refs/notes/x", false},
		{"refs/relay/heads/x", false},
		{"refs/pull/1/head", false},
		{"refs/headsx/y", false},
		{"refs/heads", false},
		{"refs/heads/", false},
		{"refs/heads/x/", false},
		{"refs/heads//x", false},
		{"refs/heads/../notes/x", false},
		{"refs/heads/a..b", false},
		{"refs/heads/.x", false},
		{"refs/heads/x/.y", false},
		{"refs/heads/x.lock", false},
		{"refs/heads/x.lock/y", false},
		{"refs/heads/x.", false},
		{"refs/heads/a@{b}", false},
		{"refs/tags/", false},
		{"refs/dolt/", false},
		{"refs/dolt/x:refs/heads/main", false},
		{"refs/dolt/a b", false},
		{"refs/dolt/a\n", false},
		{"refs/dolt/a\t", false},
		{"refs/dolt/a\x7f", false},
		{"refs/dolt/*", false},
		{"refs/dolt/a?", false},
		{"refs/dolt/a[1]", false},
		{`refs/dolt/a\b`, false},
		{"refs/dolt/a^", false},
		{"refs/dolt/a~1", false},
	}
	for _, tt := range tests {
		if got := Publishable(tt.ref); got != tt.want {
			t.Errorf("Publishable(%q) = %v, want %v", tt.ref, got, tt.want)
		}
	}
}
