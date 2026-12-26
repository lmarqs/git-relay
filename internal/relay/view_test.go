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
				Upstream:   "https://github.com/o/r",
				Head:       "main",
				Heads:      map[string]string{"main": "m", "x": "upx", "foo": "f", "a/b": "ab"},
				Agents:     map[string]string{"fix/x": "a1", "x": "agx", "foo/bar": "fb", "a": "aa", "foobar": "fx"},
				Tags:       map[string]string{"v1": "t"},
				Dolt:       map[string]string{"data": "d", "other": "o"},
				DoltPolicy: []string{"refs/dolt/data"},
			},
			want: View{
				Refs: map[string]string{
					"refs/heads/main":   "m",
					"refs/heads/x":      "upx",
					"refs/heads/foo":    "f",
					"refs/heads/a/b":    "ab",
					"refs/heads/fix/x":  "a1",
					"refs/heads/foobar": "fx",
					"refs/tags/v1":      "t",
					"refs/dolt/data":    "d",
				},
				Head:    "main",
				Skipped: []string{"a", "foo/bar"},
			},
		},
		{
			name: "keeps an unborn head of an empty upstream",
			in:   Snapshot{Upstream: "https://github.com/o/r", Head: "trunk"},
			want: View{Head: "trunk"},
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

func TestViewOfDoltPolicyPrefixes(t *testing.T) {
	s := Snapshot{Dolt: map[string]string{"data": "d", "data/x": "x", "database/x": "y"}}
	tests := []struct {
		pattern string
		want    map[string]string
	}{
		{"refs/dolt/data/", map[string]string{"refs/dolt/data/x": "x"}},
		{"refs/dolt/data", map[string]string{"refs/dolt/data": "d"}},
	}
	for _, tt := range tests {
		s.DoltPolicy = []string{tt.pattern}
		if got := ViewOf(s).Refs; !maps.Equal(got, tt.want) {
			t.Errorf("ViewOf with policy %q = %v, want %v", tt.pattern, got, tt.want)
		}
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
		{"refs/legacy/heads/x", false},
		{"refs/legacy/dolt/data", false},
		{"refs/upstream/heads/x", false},
		{"refs/upstream/dolt/data", false},
		{"refs/relay/heads/x", false},
		{"refs/relay/heads/agents/x", false},
		{"refs/relay/tags/v1", false},
		{"refs/relay/dolt/data", false},
		{"refs/mirrored/dolt/data", false},
		{"refs/notes/commits", false},
		{"HEAD", false},
	}
	for _, tt := range tests {
		if got := Managed(tt.ref); got != tt.want {
			t.Errorf("Managed(%q) = %v, want %v", tt.ref, got, tt.want)
		}
	}
}
