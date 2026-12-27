package relaytest

import (
	"path/filepath"
	"testing"
)

// BashScript is the path of a script of the Bash server's, for the tests of a
// package under internal to run.
func BashScript(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "relaytest", "testdata", "bash-server", name))
	if err != nil {
		t.Fatal(err)
	}
	return path
}
