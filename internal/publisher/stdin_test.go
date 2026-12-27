package publisher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

// The daemon's standard input is the App key. The test runs itself again with a
// stand-in for it, and records what each git it starts can read there.
func TestGitDoesNotInheritStandardInput(t *testing.T) {
	const marker = "MARKER-standard-input"
	if log := os.Getenv("GIT_RELAY_TEST_STDIN_LOG"); log != "" {
		f := newFixture(t)
		base := f.shared("base")
		f.setRef(branch, base)
		f.hook(f.upstream, "pre-receive", "exit 1")
		// Made before the stand-in, which would read the fixture's input too.
		tip := f.quarantined("tip", base)
		// cat-file's standard input is the daemon's pipe, which it must keep.
		shadowGitOnPath(f, `case "$*" in *cat-file*) ;; *) echo "ran $*" >> '`+log+`'; cat >> '`+log+`' ;; esac`)

		wantResult(t, f.publish(relay.Publication{Ref: branch, Old: base, New: tip}), relay.Refused)
		return
	}
	// Not before the branch above, whose stand-in is on PATH.
	t.Parallel()
	dir := t.TempDir()
	key, log := filepath.Join(dir, "key"), filepath.Join(dir, "log")
	if err := os.WriteFile(key, []byte(marker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(key)
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	again := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestGitDoesNotInheritStandardInput$")
	again.Env = append(os.Environ(), "GIT_RELAY_TEST_STDIN_LOG="+log)
	again.Stdin = stdin

	if out, err := again.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	read, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{" push ", " ls-remote "} {
		if !strings.Contains(string(read), command) {
			t.Errorf("git%sdid not run: %s", command, read)
		}
	}
	if strings.Contains(string(read), marker) {
		t.Errorf("git read the daemon's standard input: %s", read)
	}
}
