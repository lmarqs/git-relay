package relay

import (
	"maps"
	"slices"
	"testing"
)

func TestViewOf(t *testing.T) {
	policy := []string{"refs/dolt/data"}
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
				DoltPolicy: policy,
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
				Head:       "main",
				DoltPolicy: policy,
				Skipped:    []string{"a", "foo/bar"},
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
			if !slices.Equal(got.DoltPolicy, tt.want.DoltPolicy) {
				t.Errorf("DoltPolicy = %q, want %q", got.DoltPolicy, tt.want.DoltPolicy)
			}
			if !slices.Equal(got.Skipped, tt.want.Skipped) {
				t.Errorf("Skipped = %q, want %q", got.Skipped, tt.want.Skipped)
			}
		})
	}
}

func TestManaged(t *testing.T) {
	data := []string{"refs/dolt/data"}
	tests := []struct {
		ref    string
		policy []string
		want   bool
	}{
		{"refs/heads/x", data, true},
		{"refs/heads/agents/x", data, true},
		{"refs/tags/v1", data, true},
		{"refs/dolt/data", data, true},
		{"refs/dolt/a/b", []string{"refs/dolt/"}, true},
		{"refs/dolt/data2", data, false},
		{"refs/dolt/data", nil, false},
		{"refs/legacy/heads/x", data, false},
		{"refs/upstream/heads/x", data, false},
		{"refs/upstream/heads/x", []string{"refs/"}, false},
		{"HEAD", data, false},
	}
	for _, tt := range tests {
		if got := Managed(tt.ref, tt.policy); got != tt.want {
			t.Errorf("Managed(%q, %q) = %v, want %v", tt.ref, tt.policy, got, tt.want)
		}
	}
}
