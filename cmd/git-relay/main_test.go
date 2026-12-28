package main

import (
	"slices"
	"testing"

	"github.com/lmarqs/git-relay/internal/relaytest"
)

func TestTheCommandLinePageListsTheCommands(t *testing.T) {
	var documented, known []string
	for _, lead := range []string{"People type these", "Other programs start these"} {
		for _, row := range relaytest.DocRows(t, "../../docs/interfaces/command-line.md", lead) {
			documented = append(documented, relaytest.DocCode(row[0])...)
		}
	}
	for _, c := range commands {
		known = append(known, c.line())
	}
	slices.Sort(documented)
	slices.Sort(known)
	if !slices.Equal(known, documented) {
		t.Errorf("git-relay has %q, the page lists %q", known, documented)
	}
}
