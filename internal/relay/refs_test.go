package relay

import (
	"reflect"
	"slices"
	"testing"
)

func TestMergeOf(t *testing.T) {
	for name, c := range map[string]struct {
		prefix BranchPrefix
		head   string
		want   Merge
	}{
		"the upstream's default branch":   {"agents/", "main", Merge{New: "new", Into: "m", Upstream: []string{"d", "m"}}},
		"one below the prefix":            {"agents/", "agents/x", Merge{New: "new", Into: "old", Upstream: []string{"d", "m", "old"}}},
		"a name that only an agent has":   {"agents/", "x", Merge{}},
		"one the upstream lacks":          {"agents/", "agents/z", Merge{}},
		"another prefix":                  {"bots/", "bots/x", Merge{New: "new", Into: "old", Upstream: []string{"d", "m", "old"}}},
		"no prefix":                       {"", "main", Merge{New: "new", Into: "m", Upstream: []string{"d", "m"}}},
		"no prefix, and an unborn branch": {"", "unborn", Merge{}},
		// The prefix need not end in "/".
		"a branch of the upstream that starts like the prefix": {"dev", "develop",
			Merge{New: "new", Into: "d", Upstream: []string{"d", "m"}}},
	} {
		branches := map[string]string{"main": "m", "develop": "d"}
		if c.prefix != "" {
			branches[string(c.prefix)+"x"] = "old"
		}
		s := Snapshot{Upstream: "u", Head: c.head, Branches: branches}
		if got, ok := MergeOf(s, c.prefix, Update{"refs/heads/x", "old", "new"}); !reflect.DeepEqual(got, c.want) || ok != (c.want.Into != "") {
			t.Errorf("%s: %+v, %v; want %+v", name, got, ok, c.want)
		}
	}
}

// Without an upstream, only the repository's own default branch is merged into.
func TestMergeOfWithoutAnUpstream(t *testing.T) {
	u := Update{"refs/heads/x", "old", "new"}
	for head, want := range map[string]Merge{"h": {New: "new", Into: "h", Upstream: []string{"h"}}, "": {}} {
		got, ok := MergeOf(Snapshot{Head: "main", LocalHead: head}, "agents/", u)
		if !reflect.DeepEqual(got, want) || ok != (head != "") {
			t.Errorf("with the branch at %q: %+v, %v; want %+v", head, got, ok, want)
		}
	}
}

func TestToVet(t *testing.T) {
	mirrored := Snapshot{Upstream: "https://github.com/o/r", Dolt: map[string]string{"data": "d"}}
	noData := Snapshot{Upstream: "https://github.com/o/r"}
	base, local := []string{"refs/relay/heads/*"}, []string{"refs/heads/*"}
	tests := []struct {
		name string
		s    Snapshot
		ref  string
		old  string
		want []string
	}{
		{"branch", mirrored, "refs/heads/x", "old", base},
		{"branch named like a Dolt ref", mirrored, "refs/heads/refs/dolt/data", "old", base},
		{"Dolt ref the upstream has", mirrored, "refs/dolt/data", "old", append(slices.Clone(base), "refs/relay/dolt/data")},
		{"Dolt ref the upstream lacks", noData, "refs/dolt/data", "old", base},
		{"no upstream", Snapshot{}, "refs/heads/x", "old", local},
		{"no upstream, a tag", Snapshot{}, "refs/tags/v1", "old", local},
		{"no upstream, a Dolt ref", Snapshot{}, "refs/dolt/data", "old", append(slices.Clone(local), "old")},
		{"no upstream, a new Dolt ref", Snapshot{}, "refs/dolt/data", "", local},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ToVet(tt.s, Update{tt.ref, tt.old, "new"})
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
