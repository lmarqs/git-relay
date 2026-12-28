package policy

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

const page = "../../docs/interfaces/policy.md"

// documentedFacts reads, for each folder that a table of the page is for, what
// the table says of each fact.
func documentedFacts(t *testing.T) map[string]map[string]string {
	t.Helper()
	folders := map[string]map[string]string{}
	for _, lead := range []string{"`repos/` gets", "`branches/`, `tags/` and `dolt/` get"} {
		facts := map[string]string{}
		for _, row := range relaytest.DocRows(t, page, lead) {
			facts[strings.TrimPrefix(strings.Trim(row[0], "`"), "input.")] = row[1]
		}
		for _, folder := range relaytest.DocCode(lead) {
			folders[strings.TrimSuffix(folder, "/")] = facts
		}
	}
	return folders
}

// documentedFields are the names that a table's cell gives in backticks.
func documentedFields(cell string) []string {
	name := regexp.MustCompile(`^[a-z_]+$`)
	fields := slices.DeleteFunc(relaytest.DocCode(cell), func(span string) bool { return !name.MatchString(span) })
	slices.Sort(fields)
	return fields
}

type oneCommit struct{}

func (oneCommit) Kind(context.Context, string) (relay.Kind, error) { return relay.DoltStore, nil }

func (oneCommit) IsAncestor(context.Context, string, string) (bool, error) { return true, nil }

func (oneCommit) Resolve(_ context.Context, r relay.Range) (relay.Range, error) { return r, nil }

func (oneCommit) List(context.Context, relay.Range) ([]relay.Commit, error) {
	return []relay.Commit{{}}, nil
}

func (oneCommit) Files(context.Context, relay.Range) ([]relay.File, error) {
	return []relay.File{{}}, nil
}

func (oneCommit) MergeFiles(context.Context, relay.Merge) ([]relay.File, error) { return nil, nil }

// givenFacts is what relay gives each folder, as a policy reads it.
func givenFacts(t *testing.T) map[string]map[string]any {
	t.Helper()
	given := map[string]map[string]any{}
	ask := func(_ context.Context, folder string, input map[string]any) ([]string, error) {
		encoded, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		var facts map[string]any
		err = json.Unmarshal(encoded, &facts)
		given[folder] = facts
		return nil, err
	}
	relay.Admit(t.Context(), ask, "o/r", "user-1", "push", true)
	updates := []relay.Update{{Ref: "refs/heads/a", New: "1"}, {Ref: "refs/tags/v", New: "1"}, {Ref: "refs/dolt/d", New: "1"}}
	refusal := relay.AcceptPush(t.Context(), "o/r", "user-1", relay.Snapshot{}, updates, relay.PushDeps{
		Commits: oneCommit{},
		Ask:     ask,
		RunChecks: func(context.Context, relay.Request) (map[string][]relay.Finding, error) {
			return nil, nil
		},
	})
	if refusal != "" {
		t.Fatal(refusal)
	}
	return given
}

func names[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

func TestThePolicyPageListsTheFacts(t *testing.T) {
	documented, given := documentedFacts(t), givenFacts(t)
	folders := slices.Sorted(slices.Values(decisions))
	if got := names(documented); !slices.Equal(got, folders) {
		t.Errorf("the page has facts for %q, the folders are %q", got, folders)
	}
	if got := names(given); !slices.Equal(got, folders) {
		t.Errorf("relay asks %q, the folders are %q", got, folders)
	}
	for _, folder := range folders {
		want := names(documented[folder])
		expected := factsOf(folder, []string{"scan"})["properties"].(schema)
		if got := names(expected); !slices.Equal(got, want) {
			t.Errorf("%s expects %q, the page lists %q", folder, got, want)
		}
		if got := names(given[folder]); !slices.Equal(got, want) {
			t.Errorf("%s is given %q, the page lists %q", folder, got, want)
		}
	}
}

func TestThePolicyPageListsTheFieldsOfCommitsAndFiles(t *testing.T) {
	documented, given := documentedFacts(t), givenFacts(t)
	for _, folder := range decisions {
		if folder == reposFolder {
			continue
		}
		for _, list := range []string{"commits", "files"} {
			want := documentedFields(documented[folder][list])
			item := factsOf(folder, nil)["properties"].(schema)[list].(schema)["items"].(schema)
			if got := names(item["properties"].(schema)); !slices.Equal(got, want) {
				t.Errorf("%s expects %s with %q, the page lists %q", folder, list, got, want)
			}
			items, _ := given[folder][list].([]any)
			if len(items) != 1 {
				t.Fatalf("%s is given %s %v", folder, list, items)
			}
			if got := names(items[0].(map[string]any)); !slices.Equal(got, want) {
				t.Errorf("%s is given %s with %q, the page lists %q", folder, list, got, want)
			}
		}
	}
}
