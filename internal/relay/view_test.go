package relay

import (
	"maps"
	"slices"
	"testing"
)

func TestViewOf(t *testing.T) {
	tests := []struct {
		name string
		in   Snapshot
		want View
	}{
		{
			name: "maps agent branches and keeps the upstream's names",
			in: Snapshot{
				Upstream: "https://github.com/o/r",
				Head:     "main",
				Heads:    map[string]string{"main": "m", "x": "upx", "foo": "f", "a/b": "ab"},
				Agents:   map[string]string{"fix/x": "a1", "x": "agx", "foo/bar": "fb", "a": "aa", "foobar": "fx"},
				Tags:     map[string]string{"v1": "t"},
				Dolt:     map[string]string{"data": "d", "other/store": "o"},
			},
			want: View{
				Refs: map[string]string{
					"refs/heads/main":       "m",
					"refs/heads/x":          "upx",
					"refs/heads/foo":        "f",
					"refs/heads/a/b":        "ab",
					"refs/heads/fix/x":      "a1",
					"refs/heads/foobar":     "fx",
					"refs/tags/v1":          "t",
					"refs/dolt/data":        "d",
					"refs/dolt/other/store": "o",
				},
				Head:    "main",
				Skipped: []string{"a", "foo/bar"},
			},
		},
		{
			name: "has no head on an empty upstream",
			in:   Snapshot{Upstream: "https://github.com/o/r", Head: "trunk"},
			want: View{},
		},
		{
			name: "heads a default branch below the prefix by the name it is shown under",
			in: Snapshot{
				Upstream: "https://github.com/o/r", Head: "bots/trunk", BranchPrefix: "bots/",
				Agents: map[string]string{"trunk": "t"},
			},
			want: View{Refs: map[string]string{"refs/heads/trunk": "t"}, Head: "trunk"},
		},
		{
			name: "has no head when the upstream's own branch hides the default",
			in: Snapshot{
				Upstream: "https://github.com/o/r", Head: "bots/trunk", BranchPrefix: "bots/",
				Heads: map[string]string{"trunk": "own"}, Agents: map[string]string{"trunk": "t"},
			},
			want: View{Refs: map[string]string{"refs/heads/trunk": "own"}},
		},
		{
			name: "has no head when the default is left out for its name",
			in: Snapshot{
				Upstream: "https://github.com/o/r", Head: "bots/trunk", BranchPrefix: "bots/",
				Heads: map[string]string{"trunk/a": "own"}, Agents: map[string]string{"trunk": "t"},
			},
			want: View{Refs: map[string]string{"refs/heads/trunk/a": "own"}, Skipped: []string{"trunk"}},
		},
		{
			name: "does not head another branch shown under the hidden default's name",
			in: Snapshot{
				Upstream: "https://github.com/o/r", Head: "bots/trunk", BranchPrefix: "bots/",
				Heads: map[string]string{"trunk": "own"}, Agents: map[string]string{"trunk": "t", "bots/trunk": "other"},
			},
			want: View{Refs: map[string]string{"refs/heads/trunk": "own", "refs/heads/bots/trunk": "other"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ViewOf(tt.in)
			if !maps.Equal(got.Refs, tt.want.Refs) {
				t.Errorf("Refs = %v, want %v", got.Refs, tt.want.Refs)
			}
			if got.Head != tt.want.Head {
				t.Errorf("Head = %q, want %q", got.Head, tt.want.Head)
			}
			if !slices.Equal(got.Skipped, tt.want.Skipped) {
				t.Errorf("Skipped = %q, want %q", got.Skipped, tt.want.Skipped)
			}
		})
	}
}

func TestManaged(t *testing.T) {
	tests := []struct {
		ref  string
		want bool
	}{
		{"refs/heads/x", true},
		{"refs/heads/agents/x", true},
		{"refs/tags/v1", true},
		{"refs/dolt/data", true},
		{"refs/dolt/a/b", true},
		{"refs/keep/heads/x", false},
		{"refs/relay/heads/x", false},
		{"refs/relay/heads/agents/x", false},
		{"refs/relay/tags/v1", false},
		{"refs/relay/dolt/data", false},
		{"refs/notes/commits", false},
		{"HEAD", false},
	}
	for _, tt := range tests {
		if got := Managed(tt.ref); got != tt.want {
			t.Errorf("Managed(%q) = %v, want %v", tt.ref, got, tt.want)
		}
	}
}
