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
	t.Parallel()
	unit, err := os.ReadFile("../../systemd/git-relay-publisher.service")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(unit), "\n")
	for _, want := range []string{
		"User=git-relay",
		"Group=git",
		"StandardInput=file:/etc/git-relay/key.pem",
		// Soft and hard both: Go raises a soft limit to the hard one.
		"LimitNOFILE=1024",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("the unit lacks %s", want)
		}
	}
	for _, line := range lines {
		// A further group could read the key's file. systemd in a container
		// creates no credential and says nothing of it. An upgrade deletes the
		// environment file.
		if strings.HasPrefix(line, "SupplementaryGroups=") || strings.HasPrefix(line, "LoadCredential=") ||
			strings.HasPrefix(line, "EnvironmentFile=") {
			t.Errorf("the unit has %s", line)
		}
	}
}
