package relaytest_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relaytest"
)

// writePolicy makes content the file of the server's policy.
func (s *server) writePolicy(file, content string) {
	s.t.Helper()
	if err := os.WriteFile(s.path("policy", file), []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) readPolicy(file string) string {
	s.t.Helper()
	content, err := os.ReadFile(s.path("policy", file))
	if err != nil {
		s.t.Fatal(err)
	}
	return string(content)
}

// editPolicy replaces old, which the file must hold, with new.
func (s *server) editPolicy(file, old, new string) {
	s.t.Helper()
	content := s.readPolicy(file)
	if !strings.Contains(content, old) {
		s.t.Fatalf("%s does not hold %q", file, old)
	}
	s.writePolicy(file, strings.Replace(content, old, new, 1))
}

func (s *server) removePolicy(file string) {
	s.t.Helper()
	if err := os.Remove(s.path("policy", file)); err != nil {
		s.t.Fatal(err)
	}
}

// uncomment enables the rules that an example file holds as comments.
func (s *server) uncomment(file string) {
	s.t.Helper()
	before, rules, found := strings.Cut(s.readPolicy(file), "# import ")
	if !found {
		s.t.Fatalf("%s holds no commented rules", file)
	}
	var enabled strings.Builder
	for line := range strings.Lines("# import " + rules) {
		enabled.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "#"), " "))
	}
	s.writePolicy(file, before+enabled.String())
}

// allowTags replaces the example's rules for tags with none that refuses.
func (s *server) allowTags() {
	s.t.Helper()
	s.writePolicy("tags/tags.rego", "package relay.tags\n\ndeny contains \"never\" if false\n")
	s.removePolicy("tags/tags_test.rego")
}

const unknownKey = "unknown key: its name starts with neither worker- nor user-"

func TestARefusedKeySeesNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for command, verb := range map[string]string{
		"git-upload-pack 'o/r.git'":  "fetch",
		"git upload-pack 'o/r.git'":  "fetch",
		"git-receive-pack 'o/r.git'": "push",
		"git receive-pack 'o/r.git'": "push",
	} {
		got := s.serve(command, s.fakeShell(), "GIT_ACTOR=intruder")
		want := verb + " refused: o/r: " + unknownKey + "\n"
		if got.exit != 1 || got.stdout != "" || got.stderr != want {
			t.Errorf("%s = %+v, want exit 1 and %q", command, got, want)
		}
	}
	// No refresh was started, and no hook linked.
	if refs := allRefs(t, s.repo); refs != "" {
		t.Errorf("the repo was refreshed:\n%s", refs)
	}
	if _, err := os.Lstat(hooks(s.repo)); err == nil {
		t.Error("a hook was linked")
	}

	c := s.clone("worker-1")
	c.commit("work", "work\n")
	for _, args := range [][]string{
		{"push", "intruder@relay:o/r.git", "HEAD:refs/heads/x"}, {"ls-remote", "intruder@relay:o/r.git"},
	} {
		listed, stderr := c.refused(unknownKey, args...)
		if listed != "" || strings.Contains(stderr, "main") {
			t.Errorf("git %q showed %q, %q", args, listed, stderr)
		}
	}
}

// Each refusal of the relay and of the example policy, over SSH.
func TestRefusals(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.newRepo("o/plain")
	relaytest.Git(t, s.upstream, "update-ref", "refs/heads/dev", "main")
	c := s.clone("worker-1")
	c.git("checkout", "-q", "-b", "x")
	c.commit("work", "work\n")
	c.git("push", "-q", "origin", "x")
	// What the refusals below refresh is then already there.
	c.git("fetch", "-q", "origin")
	c.git("checkout", "-q", "-b", "rewritten", "origin/main")
	c.commit("other", "other\n")
	c.git("tag", "v1")
	c.git("tag", "-a", "-m", "blob", "of-a-blob", "HEAD:file")
	blob := c.git("rev-parse", "HEAD:file")
	for _, side := range []string{"a", "b"} {
		c.git("checkout", "-q", "-b", side, "origin/main")
		c.commit(side, side)
	}
	c.git("checkout", "-q", "-b", "octopus", "origin/main")
	c.git("merge", "-q", "--no-ff", "-m", "three", "a", "b")
	octopus := c.git("rev-parse", "HEAD")
	c.git("checkout", "-q", "-b", "big", "origin/main")
	c.commit("big.bin", strings.Repeat("\x00", 5<<20+1))
	upstream, relayed := allRefs(t, s.upstream), allRefs(t, s.repo)

	for _, test := range []struct {
		want string
		args []string
	}{
		{"refs/tags/v1: this policy lets nobody push tags to GitHub", []string{"refs/tags/v1"}},
		{"dev: a push may only write to agents/ on GitHub", []string{"rewritten:refs/heads/dev"}},
		{"x: this policy does not let you delete a branch", []string{":refs/heads/x"}},
		{"x: this policy does not let you rewrite a branch", []string{"+rewritten:refs/heads/x"}},
		{"octopus: commit " + octopus + " merges more than 2 parents", []string{"octopus"}},
		{"big: big.bin is over 5MiB", []string{"big"}},
		{"refs/notes/x: is not a branch, a tag or a Dolt ref", []string{"HEAD:refs/notes/x"}},
		{"blob: requires a commit", []string{blob + ":refs/heads/blob"}},
		{"refs/dolt/data: requires a Dolt manifest", []string{"HEAD:refs/dolt/data"}},
		{"refs/tags/of-a-blob: requires a commit", []string{"refs/tags/of-a-blob"}},
		{"dev/y: cannot exist beside dev", []string{"HEAD:refs/heads/dev/y"}},
	} {
		c.refused("push refused: "+test.want, append([]string{"push", "origin"}, test.args...)...)
	}
	c.refused("push refused: main: this is the default branch; push a new branch",
		"push", "worker-1@relay:o/plain.git", "HEAD:refs/heads/main")

	if got := allRefs(t, s.upstream); got != upstream {
		t.Errorf("the upstream holds\n%s\nwant\n%s", got, upstream)
	}
	if got := allRefs(t, s.repo); got != relayed {
		t.Errorf("the relay holds\n%s\nwant\n%s", got, relayed)
	}
}

func TestAllTheReasonsOfAPushAreShown(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	var refspecs []string
	for i := range 22 {
		refspecs = append(refspecs, fmt.Sprintf("HEAD:refs/tags/v%02d", i))
	}

	// The example policy has two reasons for each.
	_, stderr := c.refused("push refused: o/r: 24 more reasons were left out",
		append([]string{"push", "origin"}, refspecs...)...)

	if got := strings.Count(stderr, "push refused: refs/tags/"); got != 20 {
		t.Errorf("%d reasons, want 20:\n%s", got, stderr)
	}
}

// Another push may publish the commit while a check looks at it.
func TestACheckIsToldTheCommitsThePolicyGets(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	head := c.commit("work", "work\n")
	told := s.path("told")
	relaytest.WriteScript(t, s.path("gitleaks"), "set -f\n"+
		"env -u GIT_QUARANTINE_PATH git update-ref refs/relay/heads/other "+head+" || exit 1\n"+
		"git rev-list $GIT_RELAY_REVISIONS >"+quote(told)+` || exit 1
echo '{"findings":[]}'`)

	c.git("push", "-q", "origin", "HEAD:refs/heads/x")

	got, err := os.ReadFile(told)
	if err != nil || string(got) != head+"\n" {
		t.Errorf("the check was told of %q, %v, want %q", got, err, head)
	}
}

func TestASecretIsRefused(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.uncomment("branches/secrets.rego")
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	relaytest.WriteScript(t, s.path("gitleaks"),
		`echo '{"findings":[{"rule":"key","message":"a key in work, fetch first"}]}'`)

	_, stderr := c.refused("push refused: x: a key in work, f-etch first", "push", "origin", "HEAD:refs/heads/x")

	if retryPhrases.MatchString(stderr) {
		t.Errorf("the push makes bd sync retry:\n%s", stderr)
	}
	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != "" {
		t.Errorf("the upstream has %q", got)
	}
}

func TestAFailingCheckRefuses(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	s.gitleaks("echo 'the scanner broke' >&2; exit 3")

	c.refused(`push refused: x: check "gitleaks": exit status 3: the scanner broke`,
		"push", "origin", "HEAD:refs/heads/x")

	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != "" {
		t.Errorf("the upstream has %q", got)
	}
}

func TestChecksAreToldOfThePush(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	head := c.commit("work", "work\n")
	told := s.path("told")
	relaytest.WriteScript(t, s.path("gitleaks"), "set -f\n"+
		`echo "$GIT_RELAY_REPO $GIT_RELAY_ACTOR $GIT_RELAY_KIND $GIT_RELAY_NAME $GIT_RELAY_TARGET $GIT_RELAY_ACTION ${GIT_RELAY_SERVED_REPO-unset}" >`+
		quote(told)+"\ngit rev-list $GIT_RELAY_REVISIONS >>"+quote(told)+` || exit 1
echo '{"findings":[]}'`)

	c.git("push", "-q", "origin", "HEAD:refs/heads/x")

	got, err := os.ReadFile(told)
	if want := "o/r worker-1 branch x agents/x create unset\n" + head + "\n"; err != nil || string(got) != want {
		t.Errorf("the check was told %q, %v, want %q", got, err, want)
	}
}

func TestThePolicyDecidesWhereAWorkerWrites(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.removePolicy("branches/names.rego")
	s.removePolicy("branches/branches_test.rego")
	c := s.clone("worker-1")
	head := c.commit("work", "work\n")

	c.git("push", "-q", "origin", "HEAD:refs/heads/main")

	if got := objectAt(t, s.upstream, "refs/heads/main"); got != head {
		t.Errorf("the upstream's main is %q, want %q", got, head)
	}
}

func TestWhatThePolicyAllowsReachesTheUpstream(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.removePolicy("branches/actions.rego")
	s.removePolicy("branches/branches_test.rego")
	s.allowTags()
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	c.git("push", "-q", "origin", "HEAD:refs/heads/x")

	c.git("commit", "-q", "--amend", "-m", "rewritten")
	rewritten := c.git("rev-parse", "HEAD")
	c.git("push", "-q", "-f", "origin", "HEAD:refs/heads/x")
	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != rewritten {
		t.Errorf("after a rewrite the upstream has %q, want %q", got, rewritten)
	}

	c.git("tag", "-a", "-m", "release", "v1")
	tag := c.git("rev-parse", "refs/tags/v1")
	c.git("push", "-q", "origin", "refs/tags/v1")
	if got := objectAt(t, s.upstream, "refs/tags/v1"); got != tag {
		t.Errorf("the upstream's tag is %q, want %q", got, tag)
	}

	c.git("push", "-q", "origin", ":refs/heads/x", ":refs/tags/v1")
	if got := allRefs(t, s.upstream); strings.Contains(got, "agents/x") || strings.Contains(got, "v1") {
		t.Errorf("after the deletions the upstream holds\n%s", got)
	}
}

func TestTheBranchPrefixIsASetting(t *testing.T) {
	t.Parallel()
	for prefix, upstreamRef := range map[string]string{"bots/": "refs/heads/bots/x", "": "refs/heads/x"} {
		t.Run(upstreamRef, func(t *testing.T) {
			t.Parallel()
			s := newServer(t, "relay.branchPrefix="+prefix)
			s.removePolicy("branches/names.rego")
			s.removePolicy("branches/branches_test.rego")
			c := s.clone("worker-1")
			head := c.commit("work", "work\n")

			c.git("push", "-q", "origin", "HEAD:refs/heads/x")

			if got := objectAt(t, s.upstream, upstreamRef); got != head {
				t.Errorf("the upstream has %q, want %q", got, head)
			}
			c.git("fetch", "-q", "--prune")
			if got := c.git("rev-parse", "origin/x"); got != head {
				t.Errorf("the next fetch shows %q, want %q", got, head)
			}
		})
	}
}

func TestAnEditedPolicyAppliesToTheNextRequest(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	s.writePolicy("repos/closed.rego", "package relay.repos\n\ndeny contains \"closed\" if input.repo == {\"owner\": {\"name\": \"o\"}, \"name\": \"r\"}\n")
	c.refused("fetch refused: o/r: closed", "fetch", "origin")
	s.removePolicy("repos/closed.rego")
	c.git("fetch", "-q", "origin")
}

// Without a policy nothing is shown, fetched from GitHub or taken, and the client
// learns nothing of the server.
func TestWithoutAPolicyEverythingIsRefused(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*server) error{
		"no folder": func(s *server) error { return os.RemoveAll(s.path("policy")) },
		"no rule file": func(s *server) error {
			return errors.Join(os.RemoveAll(s.path("policy")), os.Mkdir(s.path("policy"), 0o755))
		},
		"no repos folder": func(s *server) error { return os.RemoveAll(s.path("policy", "repos")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			if err := spoil(s); err != nil {
				t.Fatal(err)
			}

			for command, verb := range map[string]string{
				"git-upload-pack 'o/r.git'":  "fetch",
				"git-receive-pack 'o/r.git'": "push",
			} {
				got := s.serve(command, s.fakeShell(), "GIT_ACTOR=user-1")
				want := verb + " refused: o/r: no policy on this server allows this\n"
				if got.exit != 1 || got.stdout != "" || got.stderr != want {
					t.Errorf("%s = %+v, want exit 1 and %q", command, got, want)
				}
			}
			if refs := allRefs(t, s.repo); refs != "" {
				t.Errorf("the repo was refreshed:\n%s", refs)
			}
			if _, err := os.Lstat(hooks(s.repo)); err == nil {
				t.Error("a hook was linked")
			}
		})
	}
}

// A policy that cannot answer lets nothing through.
func TestAPolicyThatCannotAnswerRefuses(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		spoil func(*server)
		verbs []string
		why   string
	}{
		"missing": {func(s *server) {
			if err := os.RemoveAll(s.path("policy")); err != nil {
				s.t.Fatal(err)
			}
		}, []string{"fetch", "push"}, "no policy on this server allows this"},
		"broken": {func(s *server) {
			s.writePolicy("branches/broken.rego", "package relay.branches\n\ndeny contains")
		}, []string{"fetch", "push"}, "the policy on this server is broken or cannot be read"},
		"no repos folder": {func(s *server) {
			if err := os.RemoveAll(s.path("policy", "repos")); err != nil {
				s.t.Fatal(err)
			}
		}, []string{"fetch", "push"}, "no policy on this server allows this"},
		"a rule of repos failing": {func(s *server) {
			s.writePolicy("repos/failing.rego",
				"package relay.repos\n\ndeny contains \"big\" if units.parse_bytes(input.actor.name) > 0\n")
		}, []string{"fetch", "push"}, "the policy on this server is broken or cannot be read"},
		"a rule of branches failing": {func(s *server) {
			s.writePolicy("branches/failing.rego",
				"package relay.branches\n\ndeny contains \"big\" if units.parse_bytes(input.ref.name) > 0\n")
		}, []string{"push"}, "the policy on this server is broken or cannot be read"},
		"no branches folder": {func(s *server) {
			if err := os.RemoveAll(s.path("policy", "branches")); err != nil {
				s.t.Fatal(err)
			}
		}, []string{"push"}, "no policy for branches"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			client := s.clone("worker-1")
			client.commit("work", "work\n")
			upstream, relayed := allRefs(t, s.upstream), allRefs(t, s.repo)
			c.spoil(s)

			for _, verb := range c.verbs {
				args := []string{"fetch", "origin"}
				if verb == "push" {
					args = []string{"push", "origin", "HEAD:refs/heads/x"}
				}
				subject := "o/r"
				if !slices.Contains(c.verbs, "fetch") {
					subject = "x"
				}
				client.refused(verb+" refused: "+subject+": "+c.why, args...)
			}

			if got := allRefs(t, s.upstream); got != upstream {
				t.Errorf("the upstream holds\n%s\nwant\n%s", got, upstream)
			}
			if got := allRefs(t, s.repo); got != relayed {
				t.Errorf("the relay holds\n%s\nwant\n%s", got, relayed)
			}
		})
	}
}

// Deleting a and creating a/b, or the reverse, would reach the upstream and then
// fail here.
func TestPushThatPutsOneRefInPlaceOfAnotherSendsNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ held, pushed, want string }{
		"below the deleted one": {"a", "a/b", "push refused: a/b: cannot exist beside a"},
		"above the deleted one": {"a/b", "a", "push refused: a: cannot exist beside a/b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			s.removePolicy("branches/actions.rego")
			s.removePolicy("branches/branches_test.rego")
			client := s.clone("worker-1")
			client.commit("work", "work\n")
			client.git("push", "-q", "origin", "HEAD:refs/heads/"+c.held)
			upstream := allRefs(t, s.upstream)

			client.refused(c.want, "push", "origin", ":refs/heads/"+c.held, "HEAD:refs/heads/"+c.pushed)

			if got := allRefs(t, s.upstream); got != upstream {
				t.Errorf("the upstream holds\n%s\nwant\n%s", got, upstream)
			}
		})
	}
}

func TestEveryDoltRefIsCarried(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	head := c.commit("manifest", "store\n")

	c.git("push", "-q", "origin", "HEAD:refs/dolt/other/store")

	if got := objectAt(t, s.upstream, "refs/dolt/other/store"); got != head {
		t.Errorf("the upstream has %q, want %q", got, head)
	}
	c.refused("push refused: refs/dolt/other/store: this policy does not let you delete Dolt refs",
		"push", "origin", ":refs/dolt/other/store")
}

func TestAPlainCommitIsRefusedOnADoltRef(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	if err := os.MkdirAll(filepath.Join(c.dir, ".github", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.commit(".github/workflows/x.yml", "on: push\n")
	c.commit("big.bin", strings.Repeat("\x00", 5<<20+1))
	c.commit("manifest", "store\n")

	for _, reason := range []string{
		"changes .github/workflows/x.yml, which is protected",
		"big.bin is not a file that Dolt writes",
	} {
		c.refused(reason, "push", "origin", "HEAD:refs/dolt/evil")
	}

	if got := objectAt(t, s.upstream, "refs/dolt/evil"); got != "" {
		t.Errorf("the upstream has refs/dolt/evil at %s", got)
	}
}

const bigTable = "0123456789abcdefghijklmnopqrstuv"

// commitBigTable commits, without a parent, a store that the example policy takes
// on a Dolt ref and refuses on a branch.
func (c *client) commitBigTable() string {
	c.t.Helper()
	c.git("checkout", "-q", "--orphan", "store")
	c.git("rm", "-r", "-q", "-f", ".")
	c.commit(bigTable, strings.Repeat("\x00", 5<<20+1))
	return c.commit("manifest", "store\n")
}

// A Dolt ref is vetted by the Dolt rules alone, so what it holds is new to a branch.
func TestACommitOfADoltRefIsVettedForABranch(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	plain := s.newRepo("o/plain")
	c := s.clone("worker-1")
	head := c.commitBigTable()
	c.git("push", "-q", "worker-1@relay:o/plain.git", "HEAD:refs/dolt/x")

	c.refused("push refused: foo: "+bigTable+" is over 5MiB",
		"push", "worker-1@relay:o/plain.git", "HEAD:refs/heads/foo")

	if got := objectAt(t, plain, "refs/heads/foo"); got != "" {
		t.Errorf("the relay has %q, of %q", got, head)
	}
}

// The same for an upstream, which takes the commit under the Dolt ref or the tag.
func TestACommitPublishedOutsideABranchIsVettedForOne(t *testing.T) {
	t.Parallel()
	for name, ref := range map[string]string{"a Dolt ref": "refs/dolt/x", "a tag": "refs/tags/v1"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			// The example policy takes no tag to GitHub at all.
			s.allowTags()
			c := s.clone("worker-1")
			head := c.commitBigTable()
			c.git("push", "-q", "origin", "HEAD:"+ref)
			if got := objectAt(t, s.upstream, ref); got != head {
				t.Fatalf("the upstream has %q, want %q", got, head)
			}
			upstream := allRefs(t, s.upstream)

			c.refused("push refused: foo: "+bigTable+" is over 5MiB",
				"push", "origin", "HEAD:refs/heads/foo")

			if got := allRefs(t, s.upstream); got != upstream {
				t.Errorf("the upstream holds\n%s\nwant\n%s", got, upstream)
			}
		})
	}
}

// The commits name only tools/x: what merging them changes names .github/x.
func TestAnEditOfAFileAlreadyInConflictIsVettedWhereMainHasIt(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	const job = "a\nb\nc\nd\ne\nf\n"
	work := relaytest.NewWork(t)
	before := work.Commit(t, "tools", map[string]string{"tools/x": job})
	work.Git(t, "checkout", "-q", "-b", "develop")
	work.Commit(t, "develop", map[string]string{"tools/x": "develop's\n" + job})
	work.Git(t, "checkout", "-q", "main")
	if err := os.Mkdir(filepath.Join(work.Dir, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	work.Git(t, "mv", "tools/x", ".github/x")
	work.Commit(t, "move", map[string]string{".github/x": "main's\n" + job})
	work.Git(t, "push", "-q", "-f", s.upstream, "main", "develop", before+":refs/heads/before")
	c := s.clone("worker-1")
	c.git("checkout", "-q", "-b", "topic", "origin/develop")
	c.commit("tools/x", "the topic's\n"+job)
	upstream := allRefs(t, s.upstream)

	c.refused("push refused: topic: changes .github/x, which is protected", "push", "origin", "topic")

	if got := allRefs(t, s.upstream); got != upstream {
		t.Errorf("the upstream holds\n%s\nwant\n%s", got, upstream)
	}
}

func TestAShallowCloneHidesNoCommit(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.upstreamCommit("second")
	c := &client{t: t, s: s, dir: t.TempDir(), home: t.TempDir(), actor: "worker-1"}
	c.git("clone", "-q", "--depth", "1", "worker-1@relay:o/r.git", ".")
	if got := c.git("rev-parse", "--is-shallow-repository"); got != "true" {
		t.Fatalf("the clone is shallow: %s", got)
	}
	if err := os.Mkdir(filepath.Join(c.dir, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.commit(".github/ci.yml", "run\n")
	c.git("rm", "-qr", ".github")
	c.git("commit", "-q", "-m", "undo")
	upstream := allRefs(t, s.upstream)

	c.refused("push refused: x: changes .github/ci.yml, which is protected", "push", "origin", "HEAD:refs/heads/x")
	// The client now says that its history begins after that commit.
	tip := c.git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(c.dir, ".git", "shallow"), []byte(tip+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.refused("shallow update not allowed", "push", "origin", "HEAD:refs/heads/x")
	if got := allRefs(t, s.upstream); got != upstream {
		t.Errorf("the upstream holds\n%s\nwant\n%s", got, upstream)
	}
}

// Git itself rejects a shallow or hidden ref, and could leave the rest of the
// push to the hook.
func TestARefThatGitRejectsTakesTheOthersWithIt(t *testing.T) {
	t.Parallel()
	for name, refspec := range map[string]string{
		"a shallow history": "foreign:refs/heads/foreign",
		"the mirror's own":  "HEAD:refs/relay/heads/main",
		"a note":            "HEAD:refs/notes/x",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			other := relaytest.NewWork(t)
			other.Commit(t, "one", map[string]string{"a": "1"})
			other.Commit(t, "two", map[string]string{"a": "2"})
			c := s.clone("worker-1")
			c.commit("work", "work\n")
			c.git("fetch", "-q", "--depth", "1", "file://"+other.Dir, "main:refs/heads/foreign")
			upstream, relayed := allRefs(t, s.upstream), allRefs(t, s.repo)

			c.refused("(pre-receive hook declined)", "push", "origin", "HEAD:refs/heads/good", refspec)

			if got := allRefs(t, s.upstream); got != upstream {
				t.Errorf("the upstream holds\n%s\nwant\n%s", got, upstream)
			}
			if got := allRefs(t, s.repo); got != relayed {
				t.Errorf("the relay holds\n%s\nwant\n%s", got, relayed)
			}
		})
	}
}

// A rule about one repository holds however a client spells it.
func TestThePolicyGetsTheNameTheDirectoriesSpell(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	upstream := allRefs(t, s.upstream)
	paths := []string{"o/r", "o/r.git", "O/R", "O/R.git", "/O/r.git", s.root + "//O/r.git"}

	for folder, subject := range map[string]string{"branches": "x", "repos": "o/r"} {
		s.writePolicy(folder+"/closed.rego",
			"package relay."+folder+"\n\ndeny contains \"closed\" if input.repo == {\"owner\": {\"name\": \"o\"}, \"name\": \"r\"}\n")
		for _, path := range paths {
			c.refused("push refused: "+subject+": closed", "push", "worker-1@relay:"+path, "HEAD:refs/heads/x")
		}
		s.removePolicy(folder + "/closed.rego")
	}
	for _, path := range []string{"o//r.git", s.root + "/o//r.git"} {
		c.refused("no such repository", "push", "worker-1@relay:"+path, "HEAD:refs/heads/x")
	}

	if got := allRefs(t, s.upstream); got != upstream {
		t.Errorf("the upstream holds\n%s\nwant\n%s", got, upstream)
	}
}

// The name serve found stands for the repository in the hook too.
func TestASymlinkedRepositoryKeepsItsName(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	if err := os.Symlink("r.git", s.path("srv", "o", "alias.git")); err != nil {
		t.Fatal(err)
	}
	s.writePolicy("branches/alias.rego",
		"package relay.branches\n\ndeny contains \"not by this name\" if input.repo.name == \"alias\"\n")
	c := s.clone("worker-1")
	c.commit("work", "work\n")

	c.refused("push refused: x: not by this name", "push", "worker-1@relay:o/alias.git", "HEAD:refs/heads/x")

	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != "" {
		t.Errorf("the upstream has %q", got)
	}
}

// What the upstream has taken must not be refused here.
func TestTheServersGitRefusesNothingTheUpstreamTook(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.removePolicy("branches/actions.rego")
	s.removePolicy("branches/branches_test.rego")
	for _, setting := range []string{"receive.denyNonFastForwards", "receive.denyDeletes"} {
		relaytest.Git(t, s.repo, "config", setting, "true")
	}
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	c.git("push", "-q", "origin", "HEAD:refs/heads/x")

	c.git("commit", "-q", "--amend", "-m", "rewritten")
	rewritten := c.git("rev-parse", "HEAD")
	c.git("push", "-q", "-f", "origin", "HEAD:refs/heads/x")

	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != rewritten {
		t.Errorf("the upstream has %q, want %q", got, rewritten)
	}
	c.git("push", "-q", "origin", ":refs/heads/x")
	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != "" {
		t.Errorf("the upstream still has %q", got)
	}
}
