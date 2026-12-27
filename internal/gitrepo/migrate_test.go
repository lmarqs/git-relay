package gitrepo

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// server is a git server as the Bash scripts run it, with one mirrored repo that
// can be switched to git-relay and back. The scripts are the copies in
// relaytest's testdata.
type server struct {
	t             *testing.T
	r             *Repo
	u             upstream
	root, bashDir string
	publisher     string // the Bash publisher's state
	env           []string
}

func newServer(t *testing.T) *server {
	t.Helper()
	r := newRepo(t)
	s := &server{
		t:         t,
		r:         r,
		u:         newUpstream(t, r),
		root:      filepath.Dir(filepath.Dir(r.Path())),
		bashDir:   t.TempDir(),
		publisher: t.TempDir(),
	}
	s.r.UsePublisherState(s.publisher)
	// The checkout's scripts need not be executable; the server installs them so.
	for _, hook := range []string{"pre-receive", "post-receive"} {
		relaytest.WriteScript(t, filepath.Join(s.bashDir, hook), "exec bash '"+relaytest.BashScript(t, "git-"+hook)+"'")
	}
	// The system's core.hooksPath, which a repository's own overrides.
	config := filepath.Join(t.TempDir(), "gitconfig")
	relaytest.Git(t, "", "config", "--file", config, "core.hooksPath", s.bashDir)
	gitleaks := filepath.Join(t.TempDir(), "gitleaks")
	relaytest.WriteScript(t, gitleaks, "exit 0")
	s.env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+config, "GIT_ROOT="+s.root, "GITLEAKS="+gitleaks,
		"GIT_SYNC="+relaytest.BashScript(t, "git-sync"), "PUBLISH_STATE="+s.publisher)
	return s
}

// script runs a script of the Bash server's in dir, with input on standard input.
func (s *server) script(dir, input, script string, env ...string) (string, error) {
	s.t.Helper()
	cmd := exec.Command("bash", relaytest.BashScript(s.t, script))
	cmd.Dir = dir
	cmd.Env = append(slices.Clip(s.env), env...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// sync runs the Bash server's inbound sync.
func (s *server) sync() {
	s.t.Helper()
	if out, err := s.script(s.root, "", "git-sync"); err != nil {
		s.t.Fatalf("git-sync: %v\n%s", err, out)
	}
}

// push pushes refspec to the Bash server with actor's key.
func (s *server) push(actor, refspec string) (string, error) {
	s.t.Helper()
	shim := filepath.Join(s.t.TempDir(), "ssh")
	relaytest.WriteScript(s.t, shim, `cd "$GIT_ROOT" || exit 1
GIT_ACTOR=`+actor+` SSH_ORIGINAL_COMMAND="$2" exec bash '`+relaytest.BashScript(s.t, "git-serve")+`'`)
	cmd := exec.Command("git", "push", actor+"@server:Medprev/app.git", refspec)
	cmd.Dir = s.u.work.Dir
	cmd.Env = append(slices.Clip(s.env), "GIT_SSH_COMMAND="+shim, "GIT_SSH_VARIANT=simple")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// publish runs one pass of the Bash server's publisher, the upstream standing in
// for the repository on GitHub.
func (s *server) publish() {
	s.t.Helper()
	dir := s.t.TempDir()
	app, github := filepath.Join(dir, "app"), filepath.Join(dir, "github")
	for _, made := range []string{app, filepath.Join(github, "Medprev")} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			s.t.Fatal(err)
		}
	}
	if err := os.Symlink(s.u.dir, filepath.Join(github, "Medprev", "app.git")); err != nil {
		s.t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		s.t.Fatal(err)
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	for name, content := range map[string][]byte{"key.pem": block, "app-id": []byte("1")} {
		if err := os.WriteFile(filepath.Join(app, name), content, 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	// GitHub's API, as far as git-publish asks it.
	relaytest.WriteScript(s.t, filepath.Join(dir, "curl"), `cat > /dev/null
for url; do :; done
case $url in
  */app/installations\?*) echo '[{"id":42,"account":{"login":"Medprev"}}]' ;;
  */installation) echo '{"id":42}' ;;
  *) echo '{"token":"ghs_test"}' ;;
esac
printf '\n200'`)
	// git-publish wants GitHub's address, which the pass then leaves again.
	url := relaytest.Git(s.t, s.r.Path(), "config", "remote.github.url")
	relaytest.Git(s.t, s.r.Path(), "config", "remote.github.url", "https://github.com/Medprev/app")
	defer relaytest.Git(s.t, s.r.Path(), "config", "remote.github.url", url)
	// GitHub runs none of the git server's hooks.
	relaytest.Git(s.t, s.u.dir, "config", "core.hooksPath", "hooks")

	out, err := s.script(s.root, "", "git-publish", "PATH="+dir+":"+os.Getenv("PATH"), "PUBLISH_APP="+app,
		"PUBLISH_GITHUB_BASE="+github, "PUBLISH_API=https://api.test")
	if err != nil {
		s.t.Fatalf("git-publish: %v\n%s", err, out)
	}
}

// accepted pushes refspec to the Bash server, which must take it.
func (s *server) accepted(actor, refspec string) {
	s.t.Helper()
	if out, err := s.push(actor, refspec); err != nil {
		s.t.Fatalf("push %s: %v: %s", refspec, err, out)
	}
}

// receipts returns what each of the publisher's branch receipts holds, by the
// name of its file.
func (s *server) receipts() map[string]string {
	s.t.Helper()
	files, err := filepath.Glob(filepath.Join(s.publisher, "marks", "*"))
	if err != nil {
		s.t.Fatal(err)
	}
	receipts := map[string]string{}
	for _, file := range files {
		if name := filepath.Base(file); !strings.HasPrefix(name, "ref-") {
			receipts[name] = strings.TrimSpace(readFile(s.t, file))
		}
	}
	return receipts
}

// receiptsOf is receipts() where git-publish has these branches, at these commits.
func (s *server) receiptsOf(branches map[string]string) map[string]string {
	s.t.Helper()
	// The repository's physical path, which git-publish names them after.
	dir, err := filepath.EvalSymlinks(s.r.Path())
	if err != nil {
		s.t.Fatal(err)
	}
	receipts := map[string]string{}
	for branch, object := range branches {
		receipts[fmt.Sprintf("%x", sha1.Sum([]byte(dir+" "+branch)))] = object
	}
	return receipts
}

// wantKept checks that ref holds object.
func (s *server) wantKept(ref, object string) {
	s.t.Helper()
	if got := refsIn(s.t, s.r.Path(), ref)[ref]; got != object {
		s.t.Errorf("%s = %q, want %s", ref, got, object)
	}
}

// switchOn switches the repo, and returns where each ref it kept went.
func (s *server) switchOn() map[string]string {
	s.t.Helper()
	kept, err := s.r.SwitchOn(context.Background(), anonymous)
	if err != nil {
		s.t.Fatalf("SwitchOn: %v", err)
	}
	legacy := map[string]string{}
	for _, k := range kept {
		legacy[k.Ref] = k.Legacy
	}
	return legacy
}

func (s *server) switchOff() {
	s.t.Helper()
	if err := s.r.SwitchOff(context.Background(), anonymous); err != nil {
		s.t.Fatalf("SwitchOff: %v", err)
	}
}

func (s *server) refresh() {
	s.t.Helper()
	if _, err := relay.Refresh(context.Background(), s.r.Mirror(anonymous)); err != nil {
		s.t.Fatalf("Refresh: %v", err)
	}
}

func (s *server) wantRelayed(want bool) {
	s.t.Helper()
	relayed, err := s.r.Relayed(context.Background())
	if err != nil || relayed != want {
		s.t.Errorf("Relayed = %v, %v; want %v", relayed, err, want)
	}
}

// put makes ref hold object in the server's repo, as an accepted push would.
func (s *server) put(ref, object string) {
	s.t.Helper()
	s.u.work.Git(s.t, "push", "--quiet", "--force", s.r.Path(), object+":refs/heads/incoming")
	relaytest.Git(s.t, s.r.Path(), "update-ref", ref, object)
	relaytest.Git(s.t, s.r.Path(), "update-ref", "-d", "refs/heads/incoming")
}

// local returns the settings of the repo's own config called key.
func (s *server) local(key string) []string {
	s.t.Helper()
	out, err := exec.Command("git", "config", "--file", filepath.Join(s.r.Path(), "config"), "--get-all", key).Output()
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		s.t.Fatal(err)
	}
	return strings.Fields(string(out))
}

// state is every ref of the repo and its config, to compare whole.
func (s *server) state() string {
	s.t.Helper()
	return relaytest.Git(s.t, s.r.Path(), "for-each-ref", "--format=%(refname) %(objectname)") + "\n" +
		relaytest.Git(s.t, s.r.Path(), "symbolic-ref", "HEAD") + "\n" +
		readFile(s.t, filepath.Join(s.r.Path(), "config"))
}

func (s *server) wantSwitched() {
	s.t.Helper()
	s.wantRelayed(true)
	// git-serve gives Git everything else per request.
	s.wantSettings(map[string][]string{"relay.enabled": {"true"}})
}

// wantSettings checks what of git-relay's the repo's own config holds.
func (s *server) wantSettings(want map[string][]string) {
	s.t.Helper()
	for _, key := range []string{"relay.enabled", "core.hooksPath", "transfer.hideRefs"} {
		if got := s.local(key); !slices.Equal(got, want[key]) {
			s.t.Errorf("%s = %q, want %q", key, got, want[key])
		}
	}
}

// commit returns a new commit on top of parent that holds files.
func (s *server) commit(parent, name string, files map[string]string) string {
	s.t.Helper()
	s.u.work.Git(s.t, "checkout", "--quiet", "--detach", parent)
	return s.u.work.Commit(s.t, name, files)
}

// store returns a new root commit shaped like a Dolt store.
func (s *server) store(name string) string {
	s.t.Helper()
	s.u.work.Git(s.t, "checkout", "--quiet", "--orphan", name)
	return s.u.work.Commit(s.t, name, map[string]string{"manifest": name})
}

func TestSwitchKeepsUnpublishedWork(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
	agent := s.commit(main, "published", map[string]string{"a": "2"})
	stored := s.store("stored")
	s.u.work.Git(t, "tag", "v1", main)
	s.u.work.Git(t, "tag", "-a", "-m", "release", "v2", main)
	s.u.push(t, main+":refs/heads/main", agent+":refs/heads/agents/done", "refs/tags/v1", "refs/tags/v2",
		stored+":refs/dolt/data")
	editPolicy(t, s.r, []string{"refs/dolt/data"}, nil)
	s.sync()

	unpublished := s.commit(main, "unpublished", map[string]string{"a": "3"})
	pending := s.store("pending")
	// A tag the upstream has at another object: the lightweight v2 of its commit.
	s.put("refs/heads/x", unpublished)
	s.put("refs/heads/done", agent)
	s.put("refs/tags/local", unpublished)
	s.put("refs/tags/v2", main)
	s.put("refs/dolt/data", pending)
	// Commits the upstream has, under names it does not have them by.
	s.put("refs/heads/alias", main)
	s.put("refs/dolt/spare", main)
	s.put("refs/heads/main", agent)
	// What git-publish has pushed as agents/done, and what it has not.
	s.put("refs/vetted/heads/done", agent)
	s.put("refs/vetted/heads/main", main)
	s.put("refs/vetted/heads/topic", unpublished)

	reported := s.switchOn()
	s.wantSwitched()
	kept := map[string]string{
		"refs/legacy/heads/x":     unpublished,
		"refs/legacy/heads/alias": main,
		"refs/legacy/heads/main":  agent,
		"refs/legacy/tags/local":  unpublished,
		"refs/legacy/tags/v2":     main,
		"refs/legacy/dolt/data":   pending,
		"refs/legacy/dolt/spare":  main,

		"refs/legacy/vetted/heads/main":  main,
		"refs/legacy/vetted/heads/topic": unpublished,
	}
	where := map[string]string{}
	for legacy := range kept {
		where["refs/"+strings.TrimPrefix(legacy, "refs/legacy/")] = legacy
	}
	if !maps.Equal(reported, where) {
		t.Errorf("SwitchOn reports %v, want %v", reported, where)
	}
	if got := refsIn(t, s.r.Path(), "refs/legacy"); !maps.Equal(got, kept) {
		t.Errorf("refs/legacy = %v, want %v", got, kept)
	}
	if got := refsIn(t, s.r.Path(), "refs/heads/x"); got["refs/heads/x"] != unpublished {
		t.Errorf("SwitchOn changed the branches: %v", got)
	}

	s.refresh()
	if got := refsIn(t, s.r.Path(), "refs/heads/x", "refs/heads/alias", "refs/tags/local", "refs/dolt"); !maps.Equal(got,
		map[string]string{"refs/dolt/data": stored}) {
		t.Errorf("the first refresh left %v", got)
	}
	if got := refsIn(t, s.r.Path(), "refs/legacy"); !maps.Equal(got, kept) {
		t.Errorf("after a refresh refs/legacy = %v, want %v", got, kept)
	}
	relaytest.Git(t, s.r.Path(), "cat-file", "-e", pending+"^{tree}")

	before := s.state()
	if reported := s.switchOn(); len(reported) > 0 {
		t.Errorf("a second SwitchOn reports %v", reported)
	}
	if got := s.state(); got != before {
		t.Errorf("a second SwitchOn changed\n%s\nto\n%s", before, got)
	}
}

// Switched on, off and on again, or interrupted, SwitchOn meets names that
// refs/legacy already holds.
func TestSwitchNeverOverwritesLegacy(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
	s.u.push(t, main+":refs/heads/main")
	s.sync()
	first := s.commit(main, "first", map[string]string{"a": "2"})
	second := s.commit(main, "second", map[string]string{"a": "3"})
	s.put("refs/heads/same", first)
	s.put("refs/heads/moved", first)
	s.put("refs/heads/dir", first)
	s.put("refs/heads/deep/er", first)
	s.switchOn()
	s.switchOff()

	for _, ref := range []string{"refs/heads/dir", "refs/heads/deep/er"} {
		relaytest.Git(t, s.r.Path(), "update-ref", "-d", ref)
	}
	s.put("refs/heads/moved", second)
	s.put("refs/heads/dir/under", second)
	s.put("refs/heads/deep", second)
	s.switchOn()

	want := map[string]string{
		"refs/legacy/heads/same":                     first,
		"refs/legacy/heads/moved":                    first,
		"refs/legacy/heads/dir":                      first,
		"refs/legacy/heads/deep/er":                  first,
		"refs/legacy/" + second + "/heads/moved":     second,
		"refs/legacy/" + second + "/heads/dir/under": second,
		"refs/legacy/" + second + "/heads/deep":      second,
	}
	if got := refsIn(t, s.r.Path(), "refs/legacy"); !maps.Equal(got, want) {
		t.Errorf("refs/legacy = %v, want %v", got, want)
	}
}

// What a mirror already holds under refs/relay is not git-relay's, and the first
// fetch takes those names.
func TestSwitchKeepsWhatWasUnderRefsRelay(t *testing.T) {
	t.Parallel()
	for name, interrupted := range map[string]bool{"a cycle": false, "a cycle whose on was interrupted": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
			s.u.work.Git(t, "tag", "v1", main)
			s.u.push(t, main+":refs/heads/main", "refs/tags/v1")
			s.sync()
			own := s.commit(main, "own", map[string]string{"a": "2"})
			// Beside the fetch's names, on one of them and above one.
			for _, ref := range []string{"refs/relay/mine", "refs/relay/heads/main", "refs/relay/tags/v1/sub"} {
				s.put(ref, own)
			}
			if interrupted {
				// git config cannot write while another holds its lock.
				held := filepath.Join(s.r.Path(), "config.lock")
				relaytest.WriteScript(t, held, "")
				if _, err := s.r.SwitchOn(context.Background(), anonymous); err == nil {
					t.Fatal("SwitchOn succeeded without writing the config")
				}
				if err := os.Remove(held); err != nil {
					t.Fatal(err)
				}
			}

			s.switchOn()
			s.switchOff()

			for _, ref := range []string{"mine", "heads/main", "tags/v1/sub"} {
				kept := "refs/legacy/relay/" + ref
				if got := refsIn(t, s.r.Path(), kept); got[kept] != own {
					t.Errorf("%s = %v, want %s", kept, got, own)
				}
			}
		})
	}
}

// A worker's push and the publisher's timer pass, after a repository has been
// switched there and back.
func TestSwitchOffRetiresThePublishQueue(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
	s.u.push(t, main+":refs/heads/main")
	s.sync()
	topic := s.commit(main, "topic", map[string]string{"a": "2"})
	s.put("refs/heads/topic", topic)
	s.put("refs/vetted/heads/topic", topic)
	s.switchOn()
	s.refresh()
	s.switchOff()

	// A branch below the old one's name, which its queue entry would block.
	sub := s.commit(main, "sub", map[string]string{"a": "3"})
	if out, err := s.push("worker-1", sub+":refs/heads/topic/sub"); err != nil || !strings.Contains(out, "publishing topic/sub") {
		t.Fatalf("push = %v: %s", err, out)
	}
	s.publish()

	want := map[string]string{"refs/heads/main": main, "refs/heads/agents/topic/sub": sub}
	if got := refsIn(t, s.u.dir); !maps.Equal(got, want) {
		t.Errorf("the upstream has %v, want %v", got, want)
	}
}

// What the README has the operator do once an older checkout has been installed
// over a switched repository, which its server then serves as its own.
func TestSwitchOnAgainKeepsWhatAnOlderServerTook(t *testing.T) {
	t.Parallel()
	for name, fetched := range map[string]bool{"at once": false, "after a client has fetched": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
			s.u.push(t, main+":refs/heads/main")
			s.sync()
			s.switchOn()
			s.refresh()

			// The older server ignores relay.enabled: a worker's push is queued, and
			// not yet published.
			relaytest.Git(t, s.r.Path(), "config", "--unset", "relay.enabled")
			pending := s.commit(main, "pending", map[string]string{"a": "2"})
			if out, err := s.push("worker-1", pending+":refs/heads/work"); err != nil {
				t.Fatalf("push: %v: %s", err, out)
			}
			relaytest.Git(t, s.r.Path(), "config", "relay.enabled", "true")

			aside := filepath.Join(t.TempDir(), "app.git")
			if out, err := exec.Command("cp", "-a", s.r.Path(), aside).CombinedOutput(); err != nil {
				t.Fatalf("copy: %v: %s", err, out)
			}
			if fetched {
				s.refresh()
			}
			s.switchOn()

			s.wantSwitched()
			relaytest.Git(t, aside, "cat-file", "-e", pending+"^{commit}")
			s.wantKept("refs/legacy/vetted/heads/work", pending)
			if !fetched {
				s.wantKept("refs/legacy/heads/work", pending)
			}
			s.switchOff()
			s.wantKept("refs/legacy/vetted/heads/work", pending)
		})
	}
}

// Switching on again copies nothing of what the upstream had, whatever it has
// done since.
func TestSwitchOnAgainCopiesNothingNew(t *testing.T) {
	t.Parallel()
	for name, fetched := range map[string]bool{"with no fetch in between": false, "with a fetch in between": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
			done := s.commit(main, "done", map[string]string{"a": "2"})
			s.u.work.Git(t, "tag", "v1", main)
			s.u.push(t, main+":refs/heads/main", done+":refs/heads/agents/done", "refs/tags/v1")
			s.sync()
			// git-publish keeps what it has published in its queue, with a receipt.
			s.accepted("worker-1", done+":refs/heads/done")
			s.publish()
			unpublished := s.commit(main, "unpublished", map[string]string{"a": "3"})
			s.put("refs/heads/x", unpublished)
			s.put("refs/vetted/heads/x", unpublished)
			s.switchOn()
			kept := refsIn(t, s.r.Path(), "refs/legacy")

			// GitHub moves on: the worker's branch is merged and deleted.
			moved := s.commit(main, "moved", map[string]string{"a": "4"})
			s.u.push(t, moved+":refs/heads/main", ":refs/heads/agents/done", ":refs/tags/v1")
			for range 2 {
				if fetched {
					s.refresh()
				}
				if reported := s.switchOn(); len(reported) > 0 {
					t.Errorf("SwitchOn again reports %v", reported)
				}
				if got := refsIn(t, s.r.Path(), "refs/legacy"); !maps.Equal(got, kept) {
					t.Errorf("refs/legacy = %v, want %v", got, kept)
				}
			}
		})
	}
}

// A branch of the server's called agents/x is agents/agents/x on GitHub.
func TestSwitchKeepsABranchNamedAsAWorkersOnGitHub(t *testing.T) {
	t.Parallel()
	for upstream, held := range map[string]bool{"refs/heads/agents/work": false, "refs/heads/agents/agents/work": true} {
		t.Run(upstream, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			main := s.u.work.Commit(t, "one", nil)
			s.u.push(t, main+":refs/heads/main", main+":"+upstream)
			s.sync()
			if out, err := s.push("user-1", main+":refs/heads/agents/work"); err != nil {
				t.Fatalf("push: %v: %s", err, out)
			}

			s.switchOn()

			want := map[string]string{"refs/legacy/heads/agents/work": main}
			if held {
				want = map[string]string{}
			}
			if got := refsIn(t, s.r.Path(), "refs/legacy"); !maps.Equal(got, want) {
				t.Errorf("refs/legacy = %v, want %v", got, want)
			}
		})
	}
}

// update-ref takes a ref called as a namespace is, which Git would go on showing
// among the mirrored refs and could store none below.
func TestSwitchOnMovesARefOnANamespacesName(t *testing.T) {
	t.Parallel()
	for _, root := range []string{"refs/dolt", "refs/heads", "refs/tags"} {
		t.Run(root, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
			stored := s.store("stored")
			s.u.work.Git(t, "tag", "v1", main)
			s.u.push(t, main+":refs/heads/main", "refs/tags/v1", stored+":refs/dolt/data")
			editPolicy(t, s.r, []string{"refs/dolt/data"}, nil)
			local := s.commit(main, "local", map[string]string{"a": "2"})
			s.u.work.Git(t, "push", "--quiet", s.r.Path(), local+":refs/keep/local")
			relaytest.Git(t, s.r.Path(), "update-ref", root, local)

			reported := s.switchOn()

			legacy := "refs/legacy/" + strings.TrimPrefix(root, "refs/")
			if want := map[string]string{root: legacy}; !maps.Equal(reported, want) {
				t.Errorf("SwitchOn reports %v, want %v", reported, want)
			}
			s.wantKept(legacy, local)
			s.refresh()
			want := map[string]string{"refs/heads/main": main, "refs/tags/v1": main, "refs/dolt/data": stored}
			if got := managedRefs(t, s.r); !maps.Equal(got, want) {
				t.Errorf("after a refresh the refs are %v, want %v", got, want)
			}
		})
	}
}

// The Bash server takes a tag only on a commit its publisher has a receipt for,
// under a branch it has queued. Switching must leave that as it was, or rebuild it.
func TestSwitchKeepsPublishedWorkRecognized(t *testing.T) {
	t.Parallel()
	for name, interrupted := range map[string]bool{"on and off": false, "an interrupted on": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
			s.u.push(t, main+":refs/heads/main")
			s.sync()
			relaytest.Git(t, s.r.Path(), "config", "--file", "publish-policy", "worker.publishRef", "refs/tags/")
			published := s.commit(main, "published", map[string]string{"a": "2"})
			s.accepted("worker-1", published+":refs/heads/topic")
			s.publish()
			unpublished := s.commit(main, "unpublished", map[string]string{"a": "3"})
			s.accepted("worker-1", unpublished+":refs/heads/later")
			queue := refsIn(t, s.r.Path(), "refs/vetted")

			var relayed string
			if interrupted {
				// git config cannot write while another holds its lock.
				held := filepath.Join(s.r.Path(), "config.lock")
				relaytest.WriteScript(t, held, "")
				if _, err := s.r.SwitchOn(context.Background(), anonymous); err == nil {
					t.Fatal("SwitchOn succeeded without writing the config")
				}
				if err := os.Remove(held); err != nil {
					t.Fatal(err)
				}
			} else {
				s.switchOn()
			}
			if got := refsIn(t, s.r.Path(), "refs/vetted"); !maps.Equal(got, queue) {
				t.Errorf("SwitchOn changed the queue from %v to %v", queue, got)
			}
			if !interrupted {
				// What git-relay publishes while the repository is switched.
				relayed = s.commit(main, "relayed", map[string]string{"a": "4"})
				s.u.push(t, relayed+":refs/heads/agents/relayed")
				s.switchOff()
				s.publish()
			}

			const refused = "requires a new lightweight tag on a published worker commit"
			s.accepted("worker-1", published+":refs/tags/v-published")
			if relayed != "" {
				s.accepted("worker-1", relayed+":refs/tags/v-relayed")
			}
			if out, err := s.push("worker-1", unpublished+":refs/tags/v-unpublished"); err == nil || !strings.Contains(out, refused) {
				t.Errorf("a tag on an unpublished tip = %v: %s", err, out)
			}
		})
	}
}

func TestSwitchOffLeavesTheReceiptsToThePublisher(t *testing.T) {
	t.Parallel()
	for name, interrupted := range map[string]bool{"at once": false, "after an interrupted off": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
			s.u.push(t, main+":refs/heads/main")
			s.sync()
			gone := s.commit(main, "gone", map[string]string{"a": "2"})
			moved := s.commit(main, "moved", map[string]string{"a": "3"})
			s.accepted("worker-1", gone+":refs/heads/gone")
			s.accepted("worker-1", moved+":refs/heads/moved")
			s.publish()
			s.accepted("worker-1", s.commit(main, "queued", map[string]string{"a": "4"})+":refs/heads/queued")
			s.switchOn()
			policy := filepath.Join(s.r.Path(), "publish-policy")
			relaytest.Git(t, s.r.Path(), "config", "--file", policy, "worker.publishRef", "refs/tags/")
			after := s.commit(moved, "after", map[string]string{"a": "5"})
			added := s.commit(main, "added", map[string]string{"a": "6"})
			s.u.push(t, ":refs/heads/agents/gone", after+":refs/heads/agents/moved", added+":refs/heads/agents/added")
			receipts := s.receipts()
			if interrupted {
				held := filepath.Join(s.r.Path(), "config.lock")
				relaytest.WriteScript(t, held, "")
				if err := s.r.SwitchOff(context.Background(), anonymous); err == nil {
					t.Fatal("SwitchOff succeeded without writing the config")
				}
				if err := os.Remove(held); err != nil {
					t.Fatal(err)
				}
			}

			s.switchOff()

			want := map[string]string{"refs/vetted/heads/moved": after, "refs/vetted/heads/added": added}
			if got := refsIn(t, s.r.Path(), "refs/vetted"); !maps.Equal(got, want) {
				t.Errorf("the queue is %v, want %v", got, want)
			}
			if got := s.receipts(); !maps.Equal(got, receipts) {
				t.Errorf("SwitchOff changed the receipts from %v to %v", receipts, got)
			}
			before := refsIn(t, s.u.dir)

			s.publish()

			if got := refsIn(t, s.u.dir); !maps.Equal(got, before) {
				t.Errorf("the publisher changed the upstream from %v to %v", before, got)
			}
			// That of the branch the upstream deleted stays, as when the Bash
			// server deletes one.
			published := s.receiptsOf(map[string]string{"moved": after, "added": added, "gone": gone})
			if got := s.receipts(); !maps.Equal(got, published) {
				t.Errorf("the receipts are %v, want %v", got, published)
			}
			s.accepted("worker-1", after+":refs/tags/v1")
		})
	}
}

// Three lives of a name, the last one a branch below it.
func TestSwitchFindsAFreeNameUnderLegacy(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
	s.u.push(t, main+":refs/heads/main")
	s.sync()
	first := s.commit(main, "first", map[string]string{"a": "2"})
	second := s.commit(main, "second", map[string]string{"a": "3"})
	s.put("refs/heads/topic", first)
	s.switchOn()
	s.switchOff()
	s.put("refs/heads/topic", second)
	s.switchOn()
	s.switchOff()
	s.put("refs/heads/topic/sub", second)

	s.switchOn()

	want := map[string]string{
		"refs/legacy/heads/topic":                      first,
		"refs/legacy/" + second + "/heads/topic":       second,
		"refs/legacy/" + second + "-2/heads/topic/sub": second,
	}
	if got := refsIn(t, s.r.Path(), "refs/legacy"); !maps.Equal(got, want) {
		t.Errorf("refs/legacy = %v, want %v", got, want)
	}

	// The same once more finds the copy it made.
	s.switchOff()
	s.put("refs/heads/topic/sub", second)
	reported := s.switchOn()

	if got, want := reported["refs/heads/topic/sub"], "refs/legacy/"+second+"-2/heads/topic/sub"; got != want {
		t.Errorf("SwitchOn reports %q, want %q", got, want)
	}
	if got := refsIn(t, s.r.Path(), "refs/legacy"); !maps.Equal(got, want) {
		t.Errorf("after the same again refs/legacy = %v, want %v", got, want)
	}
}

func TestSwitchOnNeedsUpstream(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.put("refs/heads/x", s.u.work.Commit(t, "one", nil))
	setUpstreamURL(t, s.r, filepath.Join(t.TempDir(), "missing.git"))
	before := s.state()

	_, err := s.r.SwitchOn(context.Background(), anonymous)

	if !errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("SwitchOn = %v, want ErrUnreachable", err)
	}
	if got := s.state(); got != before {
		t.Errorf("a failed SwitchOn changed\n%s\nto\n%s", before, got)
	}
}

func TestSwitchWithoutUpstream(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	commit := s.u.work.Commit(t, "one", nil)
	s.put("refs/heads/x", commit)
	s.put("refs/upstream/heads/old", commit)
	// Names git-relay uses in a mirror, which here are a user's.
	s.put("refs/relay/mine", commit)
	s.put("refs/relay/heads/x", commit)
	s.put("refs/vetted/heads/x", commit)
	relaytest.Git(t, s.r.Path(), "config", "--unset", "remote.github.url")
	refs := refsIn(t, s.r.Path())

	if reported := s.switchOn(); len(reported) > 0 {
		t.Errorf("SwitchOn reports %v", reported)
	}
	s.wantSwitched()
	if got := refsIn(t, s.r.Path()); !maps.Equal(got, refs) {
		t.Errorf("after SwitchOn refs = %v, want %v", got, refs)
	}
	s.switchOff()

	s.wantRelayed(false)
	if got := refsIn(t, s.r.Path()); !maps.Equal(got, refs) {
		t.Errorf("refs = %v, want them as they were: %v", got, refs)
	}
}

func TestSwitchOffHandsOver(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
	fix := s.commit(main, "fix", map[string]string{"a": "2"})
	stored := s.store("stored")
	s.u.work.Git(t, "tag", "v1", main)
	s.u.push(t, main+":refs/heads/main", main+":refs/heads/dev", main+":refs/heads/gone",
		fix+":refs/heads/agents/fix", "refs/tags/v1", stored+":refs/dolt/data")
	editPolicy(t, s.r, []string{"refs/dolt/data"}, nil)
	s.sync()
	s.switchOn()
	s.refresh()
	s.put("refs/vetted/heads/fix", fix)
	// What the Bash server had queued before the switch.
	if err := os.MkdirAll(filepath.Join(s.r.Path(), "publish-intents", "stale"), 0o755); err != nil {
		t.Fatal(err)
	}

	rewritten := s.commit(main, "rewritten", map[string]string{"a": "3"})
	restored := s.store("restored")
	s.u.work.Git(t, "tag", "v2", rewritten)
	s.u.push(t, "+"+rewritten+":refs/heads/dev", ":refs/heads/gone", main+":refs/heads/added",
		"refs/tags/v2", ":refs/tags/v1", "+"+restored+":refs/dolt/data")

	s.switchOff()

	s.wantRelayed(false)
	s.wantSettings(nil)
	if got := refsIn(t, s.r.Path(), "refs/relay"); len(got) > 0 {
		t.Errorf("git-relay's records are left: %v", got)
	}
	queued := map[string]string{"refs/vetted/heads/fix": fix}
	if got := refsIn(t, s.r.Path(), "refs/vetted"); !maps.Equal(got, queued) {
		t.Errorf("the publisher's queue is %v, want %v", got, queued)
	}
	for _, name := range []string{"publish-intents", "relay-outage", "relay-refreshed"} {
		if _, err := os.Stat(filepath.Join(s.r.Path(), name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is left: %v", name, err)
		}
	}
	upstreamHas := map[string]string{
		"refs/upstream/heads/main":  main,
		"refs/upstream/heads/dev":   rewritten,
		"refs/upstream/heads/added": main,
		"refs/upstream/tags/v2":     rewritten,
		"refs/upstream/dolt/data":   restored,
	}
	if got := refsIn(t, s.r.Path(), "refs/upstream"); !maps.Equal(got, upstreamHas) {
		t.Errorf("refs/upstream = %v, want %v", got, upstreamHas)
	}
	mirrored := map[string]string{"refs/mirrored/dolt/data": restored}
	if got := refsIn(t, s.r.Path(), "refs/mirrored"); !maps.Equal(got, mirrored) {
		t.Errorf("refs/mirrored = %v, want %v", got, mirrored)
	}

	s.sync()
	s.sync()
	visible := map[string]string{
		"refs/heads/main":  main,
		"refs/heads/dev":   rewritten,
		"refs/heads/added": main,
		"refs/heads/fix":   fix,
		"refs/tags/v2":     rewritten,
		"refs/dolt/data":   restored,
	}
	if got := managedRefs(t, s.r); !maps.Equal(got, visible) {
		t.Errorf("after two syncs the refs are %v, want %v", got, visible)
	}

	// A branch the upstream got while switched on is the upstream's still.
	later := s.store("later")
	s.u.push(t, ":refs/heads/added", "+"+later+":refs/dolt/data")
	s.sync()
	delete(visible, "refs/heads/added")
	visible["refs/dolt/data"] = later
	if got := managedRefs(t, s.r); !maps.Equal(got, visible) {
		t.Errorf("after the upstream changed again the refs are %v, want %v", got, visible)
	}

	zero := strings.Repeat("0", 40)
	out, err := s.script(s.r.Path(), zero+" "+main+" refs/heads/dev\n", "git-pre-receive",
		"GIT_DIR="+s.r.Path(), "GIT_ACTOR=worker-1")
	if err == nil || !strings.Contains(out, "dev belongs to GitHub; push a new branch") {
		t.Errorf("git-pre-receive on a branch of the upstream's = %v: %s", err, out)
	}
}

func TestSwitchOffNeedsUpstream(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	main := s.u.work.Commit(t, "one", nil)
	s.u.push(t, main+":refs/heads/main")
	s.sync()
	s.switchOn()
	s.refresh()
	if err := os.Rename(s.u.dir, s.u.dir+".away"); err != nil {
		t.Fatal(err)
	}
	before := s.state()

	err := s.r.SwitchOff(context.Background(), anonymous)

	if !errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("SwitchOff = %v, want ErrUnreachable", err)
	}
	if got := s.state(); got != before {
		t.Errorf("a failed SwitchOff changed\n%s\nto\n%s", before, got)
	}
}

// relay.enabled goes last, so that a SwitchOff that stopped halfway is run again.
func TestSwitchOffFinishesAnInterruptedOne(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
	s.u.push(t, main+":refs/heads/main")
	s.sync()
	s.switchOn()
	s.refresh()
	// git config cannot write while another holds its lock.
	held := filepath.Join(s.r.Path(), "config.lock")
	relaytest.WriteScript(t, held, "")
	if err := s.r.SwitchOff(context.Background(), anonymous); err == nil {
		t.Fatal("SwitchOff succeeded without writing the config")
	}
	s.wantRelayed(true)
	if err := os.Remove(held); err != nil {
		t.Fatal(err)
	}

	s.switchOff()

	s.wantRelayed(false)
	s.wantSettings(nil)
	if got := refsIn(t, s.r.Path(), "refs/upstream", "refs/relay"); !maps.Equal(got,
		map[string]string{"refs/upstream/heads/main": main}) {
		t.Errorf("the records are %v", got)
	}
}

func TestSwitchOffLeavesAnUnswitchedRepoAlone(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.u.push(t, s.u.work.Commit(t, "one", nil)+":refs/heads/main")
	s.sync()
	s.put("refs/legacy/heads/old", s.u.work.Git(t, "rev-parse", "HEAD"))
	setUpstreamURL(t, s.r, filepath.Join(t.TempDir(), "missing.git"))
	before := s.state()

	s.switchOff()

	if got := s.state(); got != before {
		t.Errorf("SwitchOff changed\n%s\nto\n%s", before, got)
	}
}

func TestSwitchOffRestoresBash(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
	s.u.push(t, main+":refs/heads/main")
	s.sync()
	s.switchOn()
	s.refresh()
	s.switchOff()

	worker := s.commit(main, "worker", map[string]string{"a": "2"})

	out, err := s.push("worker-1", worker+":refs/heads/x")
	if err != nil || !strings.Contains(out, "publishing x to GitHub as agents/x") {
		t.Fatalf("push = %v: %s", err, out)
	}
	if got := refsIn(t, s.r.Path(), "refs/vetted"); got["refs/vetted/heads/x"] != worker {
		t.Errorf("post-receive recorded %v", got)
	}
	if out, err := s.push("worker-1", "+"+worker+":refs/heads/main"); err == nil || !strings.Contains(out, "main belongs to GitHub") {
		t.Errorf("push to a branch of the upstream's = %v: %s", err, out)
	}
}

func TestInstallRecordsWhenItSucceeded(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	if at, ok := s.r.RefreshedAt(); ok {
		t.Errorf("RefreshedAt before any refresh = %v", at)
	}
	s.u.push(t, s.u.work.Commit(t, "one", nil)+":refs/heads/main")
	before := time.Now()
	s.refresh()
	at, ok := s.r.RefreshedAt()
	if !ok || at.Before(before.Add(-time.Second)) || at.After(time.Now()) {
		t.Errorf("RefreshedAt = %v, %v; want about %v", at, ok, before)
	}

	// A failed Install records nothing.
	err := s.r.Install(context.Background(), relay.View{Refs: map[string]string{"refs/heads/x": strings.Repeat("1", 40)}})
	if again, _ := s.r.RefreshedAt(); err == nil || !again.Equal(at) {
		t.Errorf("after a failed Install: %v, RefreshedAt = %v, want %v", err, again, at)
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	main := s.u.work.Commit(t, "one", map[string]string{"a": "1"})
	other := s.commit(main, "two", map[string]string{"a": "2"})
	s.put("refs/heads/main", main)
	s.put("refs/heads/moved", main)
	s.put("refs/heads/extra", main)
	s.put("refs/dolt/data", main)
	s.put("refs/legacy/heads/kept", main)
	relaytest.Git(t, s.r.Path(), "symbolic-ref", "refs/heads/alias", "refs/heads/main")

	got, err := s.r.Compare(context.Background(), relay.View{Refs: map[string]string{
		"refs/heads/main": main, "refs/heads/moved": other, "refs/heads/missing": main, "refs/heads/alias": main,
		"refs/dolt/data": main,
	}})
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{
		"refs/heads/main": true, "refs/heads/moved": false, "refs/heads/missing": false,
		"refs/heads/extra": false, "refs/heads/alias": false, "refs/dolt/data": true,
	}
	if !maps.Equal(got, want) {
		t.Errorf("Compare = %v, want %v", got, want)
	}
}

func TestRelayed(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{"": false, "true": true, "yes": true, "false": false} {
		r := newRepo(t)
		if value != "" {
			relaytest.Git(t, r.Path(), "config", "relay.enabled", value)
		}
		if got, err := r.Relayed(context.Background()); err != nil || got != want {
			t.Errorf("relay.enabled=%q: Relayed = %v, %v; want %v", value, got, err, want)
		}
	}
	r := newRepo(t)
	relaytest.Git(t, r.Path(), "config", "relay.enabled", "maybe")
	if got, err := r.Relayed(context.Background()); err == nil {
		t.Errorf("relay.enabled=maybe: Relayed = %v, want an error", got)
	}
}

func TestSwitchOnRefusesAnUpstreamItHasNoLoginFor(t *testing.T) {
	t.Parallel()
	for _, url := range []string{
		"https://gitlab.example.test/o/r.git", "git@github.com:o/r.git", "ssh://git@github.com/o/r.git",
		"https://me:s3cret@github.com/o/r.git",
	} {
		r := newRepo(t)
		setUpstreamURL(t, r, url)
		fakeGit(t, r, on("ls-remote", "echo reached >&2; exit 1"))

		_, err := r.SwitchOn(context.Background(), anonymous)

		if err == nil || !strings.Contains(err.Error(), "no login for the address in remote.github.url") {
			t.Errorf("SwitchOn with %s = %v", url, err)
		}
		if on, err := r.Relayed(context.Background()); err != nil || on {
			t.Errorf("with %s the repository is switched: %t, %v", url, on, err)
		}
	}
}

// A host served without a token, as a public repository on GitHub without an
// App, can still be switched: the refusal is for hosts git-relay cannot serve.
func TestSwitchOnTakesAHostItKnowsWithoutAToken(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	setUpstreamURL(t, r, "https://github.com/o/r")
	fakeGit(t, r, on("ls-remote", "echo reached >&2; exit 1"))

	_, err := r.SwitchOn(context.Background(), func(context.Context, string) (relay.Login, error) {
		return relay.Login{Host: "github.com"}, nil
	})

	if err == nil || !strings.Contains(err.Error(), "reached") {
		t.Errorf("SwitchOn = %v, want the upstream asked", err)
	}
}

// The caller of SwitchOn holds a lock that every request on the server needs.
func TestSwitchOnWaitsForALoginNoLongerThanAFetch(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	setUpstreamURL(t, r, "https://github.com/o/r")
	r.LimitFetch(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_, err := r.SwitchOn(ctx, func(ctx context.Context, _ string) (relay.Login, error) {
		<-ctx.Done()
		return relay.Login{}, ctx.Err()
	})

	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Errorf("SwitchOn = %v, the caller's context: %v", err, ctx.Err())
	}
}
