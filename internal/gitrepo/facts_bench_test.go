package gitrepo

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

func BenchmarkFactsOf10000Files(b *testing.B) { benchmarkFacts(b, 1, 10_000) }

func BenchmarkFactsOf5000Commits(b *testing.B) { benchmarkFacts(b, 5_000, 1) }

func benchmarkFacts(b *testing.B, numCommits, filesPerCommit int) {
	root := b.TempDir()
	path := relaytest.NewBare(b, filepath.Join(root, "Acme", "app.git"))
	repo, err := Find(root, "Acme/app")
	if err != nil {
		b.Fatal(err)
	}
	importHistory(b, path, numCommits, filesPerCommit)
	main := relaytest.Git(b, path, "rev-parse", "refs/relay/heads/main")
	tip := relaytest.Git(b, path, "rev-parse", "refs/heads/pushed")
	r := toVet(mirrored, workerBranch, tip)
	m := relay.Merge{New: tip, Into: main, Upstream: []string{main}}
	facts, ctx := commits{repo}, context.Background()

	for _, fact := range []struct {
		name string
		read func() (int, error)
	}{
		{"List", func() (int, error) { list, err := facts.List(ctx, r); return len(list) - numCommits, err }},
		{"Files", func() (int, error) {
			files, err := facts.Files(ctx, r)
			return len(files) - numCommits*filesPerCommit, err
		}},
		{"MergeFiles", func() (int, error) {
			preview, err := facts.MergeFiles(ctx, m)
			return len(preview.Files) - numCommits*filesPerCommit, err
		}},
	} {
		b.Run(fact.name, func(b *testing.B) {
			for b.Loop() {
				if extra, err := fact.read(); err != nil || extra != 0 {
					b.Fatalf("%d too many, %v", extra, err)
				}
			}
		})
	}
}

// importHistory gives the repository at path an upstream main with one commit, and
// a branch pushed with numCommits on top of it, which add files in 100 directories.
func importHistory(b *testing.B, path string, numCommits, filesPerCommit int) {
	b.Helper()
	const signature = "Relay Test <relay@example.test> 1700000000 +0000"
	var history strings.Builder
	commit := func(ref, message string) {
		fmt.Fprintf(&history, "commit %s\ncommitter %s\ndata %d\n%s\n", ref, signature, len(message), message)
	}
	addFile := func(name string) {
		fmt.Fprintf(&history, "M 100644 inline %s\ndata %d\n%s\n", name, len(name), name)
	}
	commit("refs/relay/heads/main", "base")
	addFile("readme")
	for c := range numCommits {
		commit("refs/heads/pushed", "change")
		if c == 0 {
			history.WriteString("from refs/relay/heads/main\n")
		}
		for f := range filesPerCommit {
			n := c*filesPerCommit + f
			addFile(fmt.Sprintf("dir%d/file%d", n%100, n))
		}
	}
	load := exec.Command("git", "--git-dir="+path, "fast-import", "--quiet")
	load.Stdin = strings.NewReader(history.String())
	if out, err := load.CombinedOutput(); err != nil {
		b.Fatalf("git fast-import: %v: %s", err, out)
	}
}
