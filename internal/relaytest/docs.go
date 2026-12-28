package relaytest

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

var codeSpan = regexp.MustCompile("`([^`]+)`")

// DocCode returns what text has between backticks.
func DocCode(text string) []string {
	var spans []string
	for _, match := range codeSpan.FindAllStringSubmatch(text, -1) {
		spans = append(spans, match[1])
	}
	return spans
}

// DocRows returns the cells of each row of the first table after the text lead in
// the Markdown file, without the table's head.
func DocRows(t testing.TB, file, lead string) [][]string {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(content), lead)
	if !found {
		t.Fatalf("%s: no %q", file, lead)
	}
	var rows [][]string
	for line := range strings.Lines(after) {
		row, isRow := strings.CutPrefix(strings.TrimSpace(line), "|")
		if !isRow {
			if len(rows) > 0 {
				break
			}
			continue
		}
		cells := strings.Split(strings.TrimSuffix(row, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		rows = append(rows, cells)
	}
	// The names of the columns, and the line under them.
	if len(rows) < 3 {
		t.Fatalf("%s: no table after %q", file, lead)
	}
	return rows[2:]
}
