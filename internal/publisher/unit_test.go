package publisher

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// The git user can point the daemon's git at any file the daemon may read, so
// the daemon must not be able to read the App key's: systemd opens it instead.
func TestUnitKeepsTheKeyFileFromTheDaemon(t *testing.T) {
	unit, err := os.ReadFile("../../provision/git-relay-publisher.service")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(unit), "\n")
	for _, want := range []string{
		"User=git-relay",
		"Group=git",
		"StandardInput=file:/etc/git-publish/app/key.pem",
		"LoadCredential=app-id:/etc/git-publish/app/app-id",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("the unit lacks %s", want)
		}
	}
	for _, line := range lines {
		// The key's file is readable by the group publisher.
		if strings.HasPrefix(line, "SupplementaryGroups=") {
			t.Errorf("the unit has %s", line)
		}
	}
}
