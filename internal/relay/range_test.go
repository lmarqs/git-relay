package relay

import (
	"slices"
	"testing"
)

func TestRangeRevisions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		except []string
		want   []string
	}{
		{"nothing excluded", nil, []string{"new", "--not"}},
		{"exact ref", []string{"refs/relay/dolt/data"}, []string{"new", "--not", "refs/relay/dolt/data"}},
		{"star", []string{"refs/relay/heads/*"}, []string{"new", "--not", "--glob=refs/relay/heads/*"}},
		{"every ref", []string{"refs/*"}, []string{"new", "--not", "--glob=refs/*"}},
		{"question mark", []string{"refs/x?"}, []string{"new", "--not", "--glob=refs/x?"}},
		{"bracket", []string{"refs/[ab]"}, []string{"new", "--not", "--glob=refs/[ab]"}},
		{
			"mix",
			[]string{"refs/relay/heads/*", "refs/relay/dolt/data", "refs/*"},
			[]string{"new", "--not", "--glob=refs/relay/heads/*", "refs/relay/dolt/data", "--glob=refs/*"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Range{New: "new", Except: tc.except}.Revisions()
			if !slices.Equal(got, tc.want) {
				t.Errorf("Revisions() = %q, want %q", got, tc.want)
			}
		})
	}
}
