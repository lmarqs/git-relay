package gitrepo

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

func fetch(t *testing.T, r *Repo) relay.Snapshot {
	t.Helper()
	s, err := r.Mirror(anonymous).Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// fakeGit has r, and no other Repo, run in place of git a shell script that,
// unless it exits, hands the call to the real Git.
func fakeGit(t *testing.T, r *Repo, script string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	r.gitPath = filepath.Join(t.TempDir(), "git")
	relaytest.WriteScript(t, r.gitPath, script+"\nexec '"+realGit+"' \"$@\"")
}

// on is a fakeGit script that runs commands for one subcommand alone.
func on(subcommand, commands string) string {
	return "for arg do\n\tif [ \"$arg\" = " + subcommand + " ]; then\n" + commands + "\n\tfi\ndone"
}

func wantNoMark(t *testing.T, r *Repo) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(r.Path(), "relay-outage")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an outage is marked: %v", err)
	}
}

func TestSnapshotReadsTheLastFetch(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	relaytest.Git(t, u.dir, "symbolic-ref", "HEAD", "refs/heads/master")
	main := u.work.Commit(t, "one", map[string]string{"a": "1"})
	u.work.Git(t, "tag", "-a", "-m", "release", "v1")
	tag := u.work.Git(t, "rev-parse", "refs/tags/v1")
	u.push(t, main+":refs/heads/master", main+":refs/heads/agents/fix", "refs/tags/v1", main+":refs/dolt/data")

	fetched := fetch(t, r)
	u.push(t, main+":refs/heads/later", ":refs/tags/v1")
	got, err := r.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	want := relay.Snapshot{
		Upstream: u.dir,
		Head:     "master",
		Branches: map[string]string{"master": main, "agents/fix": main},
		Tags:     map[string]string{"v1": tag},
		Dolt:     map[string]string{"data": main},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Snapshot = %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(fetched, want) {
		t.Errorf("Fetch = %+v, want %+v", fetched, want)
	}
	if installed := managedRefs(t, r); len(installed) > 0 {
		t.Errorf("Fetch changed the refs Install manages: %v", installed)
	}
}

func TestFetchKeepsTheNamesThatBranchesHaveUpstream(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	main := u.work.Commit(t, "one", nil)
	want := map[string]string{}
	for _, name := range []string{"agents/fix", "bot-", "bot--y", "bot-.topic", "bots/x", "main"} {
		u.push(t, main+":refs/heads/"+name)
		want[name] = main
	}

	s := fetch(t, r)

	if !maps.Equal(s.Branches, want) {
		t.Errorf("Branches = %v, want %v", s.Branches, want)
	}
}

func TestFetchBringsEveryDoltRef(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	main := u.work.Commit(t, "one", nil)
	u.push(t, main+":refs/heads/main", main+":refs/dolt/data", main+":refs/dolt/other/store")

	s := fetch(t, r)

	want := map[string]string{"data": main, "other/store": main}
	if !maps.Equal(s.Dolt, want) {
		t.Errorf("Dolt = %v, want %v", s.Dolt, want)
	}
}

func TestFetchWithoutUpstream(t *testing.T) {
	t.Parallel()
	r := newRepo(t)

	s := fetch(t, r)

	if s.Upstream != "" || s.Head != "main" || s.Dolt != nil {
		t.Errorf("Fetch = %+v", s)
	}
	if count := len(s.Branches) + len(s.Tags) + len(s.Dolt); count != 0 {
		t.Errorf("Fetch = %+v, want no refs", s)
	}
}

func TestFetchEmptyUpstream(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	newUpstream(t, r)

	s := fetch(t, r)

	if count := len(s.Branches) + len(s.Tags) + len(s.Dolt); count != 0 {
		t.Errorf("Fetch = %+v, want no refs", s)
	}
	if s.Head != "main" {
		t.Errorf("Head = %q, want the local one, main", s.Head)
	}
}

func TestFetchFailureChangesNothing(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	main := u.work.Commit(t, "one", nil)
	u.push(t, main+":refs/heads/main")
	if _, err := relay.Refresh(context.Background(), r.Mirror(anonymous), "agents/"); err != nil {
		t.Fatal(err)
	}
	refs, head := refsIn(t, r.Path()), relaytest.Git(t, r.Path(), "symbolic-ref", "HEAD")

	missing := filepath.Join(t.TempDir(), "missing.git")
	setUpstreamURL(t, r, missing)
	_, err := r.Mirror(anonymous).Fetch(context.Background())

	if !errors.Is(err, relay.ErrUnreachable) || !strings.Contains(err.Error(), "missing.git") {
		t.Errorf("error = %v, want ErrUnreachable with Git's message", err)
	}
	if got := refsIn(t, r.Path()); !maps.Equal(got, refs) {
		t.Errorf("refs = %v, want %v", got, refs)
	}
	if got := relaytest.Git(t, r.Path(), "symbolic-ref", "HEAD"); got != head {
		t.Errorf("HEAD = %q, want %q", got, head)
	}
}

func TestFetchFailingAfterTheListingChangesNoManagedRef(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	main := u.work.Commit(t, "one", nil)
	u.push(t, main+":refs/heads/main", main+":refs/heads/dev")
	if _, err := relay.Refresh(context.Background(), r.Mirror(anonymous), "agents/"); err != nil {
		t.Fatal(err)
	}
	refs := managedRefs(t, r)
	u.push(t, ":refs/heads/dev")
	fakeGit(t, r, on("fetch", "exit 128"))

	_, err := relay.Refresh(context.Background(), r.Mirror(anonymous), "agents/")

	if !errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("error = %v, want ErrUnreachable", err)
	}
	if got := managedRefs(t, r); !maps.Equal(got, refs) {
		t.Errorf("refs = %v, want %v", got, refs)
	}
	if _, err := os.Stat(filepath.Join(r.Path(), "relay-outage")); err != nil {
		t.Errorf("no outage is marked: %v", err)
	}
}

// refreshThatFails fetches branches main and gone, has the upstream delete gone,
// and has r run script in place of the next git fetch. It returns gone's object.
func refreshThatFails(t *testing.T, r *Repo, script string) (gone string) {
	t.Helper()
	u := newUpstream(t, r)
	main := u.work.Commit(t, "one", nil)
	u.push(t, main+":refs/heads/main", main+":refs/heads/gone")
	fetch(t, r)
	u.push(t, ":refs/heads/gone")
	fakeGit(t, r, script)
	return main
}

func wantHead(t *testing.T, r *Repo, branch, object string) {
	t.Helper()
	s, err := r.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Branches[branch]; got != object {
		t.Errorf("Branches[%q] = %q, want %q", branch, got, object)
	}
}

func TestFetchThatFailsKeepsTheRefsItDropped(t *testing.T) {
	t.Parallel()
	stall := func(started string) string { return on("fetch", "(: > '"+started+"'; exec sleep 60); exit 128") }
	for name, c := range map[string]struct {
		script func(started string) string
		// fetch runs the fetch that fails, whose git fetch writes started if it stalls.
		fetch func(t *testing.T, r *Repo, started string) error
		want  error
	}{
		"git fetch exits non-zero": {
			script: func(string) string { return on("fetch", "exit 128") },
			fetch: func(_ *testing.T, r *Repo, _ string) error {
				_, err := r.Mirror(anonymous).Fetch(context.Background())
				return err
			},
			want: relay.ErrUnreachable,
		},
		"the time runs out": {
			script: stall,
			fetch: func(t *testing.T, r *Repo, started string) error {
				r.fetchTimeout = time.Second
				r.withTimeout = relaytest.ClockFrom(relaytest.Appears(t, started))
				_, err := r.Mirror(anonymous).Fetch(context.Background())
				return err
			},
			want: relay.ErrUnreachable,
		},
		"the caller cancels": {
			script: stall,
			fetch: func(t *testing.T, r *Repo, started string) error {
				_, err := r.Mirror(anonymous).Fetch(cancelOnce(t, started))
				return err
			},
			want: context.Canceled,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			started := filepath.Join(t.TempDir(), "started")
			gone := refreshThatFails(t, r, c.script(started))

			err := c.fetch(t, r, started)

			if !errors.Is(err, c.want) {
				t.Errorf("error = %v, want %v", err, c.want)
			}
			wantHead(t, r, "gone", gone)

			// The upstream answers again.
			r.gitPath, r.withTimeout, r.fetchTimeout = "", context.WithTimeout, DefaultFetchTimeout
			if err := r.MarkOutage(time.Now().Add(-31 * time.Second)); err != nil {
				t.Fatal(err)
			}
			fetch(t, r)
			wantHead(t, r, "gone", "")
		})
	}
}

func TestFetchThatCannotRestoreTheRefsSaysSo(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	failed := filepath.Join(t.TempDir(), "failed")
	refreshThatFails(t, r, on("fetch", ": > '"+failed+"'; exit 128")+"\n"+
		on("update-ref", "if [ -e '"+failed+"' ]; then echo 'no room' >&2; exit 1; fi"))

	_, err := r.Mirror(anonymous).Fetch(context.Background())

	var exit *exec.ExitError
	if !errors.Is(err, relay.ErrUnreachable) || errors.As(err, &exit) {
		t.Errorf("error = %v, want the fetch's ErrUnreachable alone", err)
	}
	if err == nil || !strings.Contains(err.Error(), "restore the dropped refs: git update-ref") ||
		!strings.Contains(err.Error(), "no room") {
		t.Errorf("error = %v, want the restore's failure in it", err)
	}
	if _, err := os.Stat(filepath.Join(r.Path(), "relay-outage")); err != nil {
		t.Errorf("no outage is marked: %v", err)
	}
}

func TestFetchCancelledThatCannotRestoreTheRefsSaysSo(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	started := filepath.Join(t.TempDir(), "started")
	refreshThatFails(t, r, on("fetch", "(: > '"+started+"'; exec sleep 60); exit 128")+"\n"+
		on("update-ref", "if [ -e '"+started+"' ]; then echo 'no room' >&2; exit 1; fi"))

	_, err := r.Mirror(anonymous).Fetch(cancelOnce(t, started))

	var exit *exec.ExitError
	if !errors.Is(err, context.Canceled) || errors.Is(err, relay.ErrUnreachable) || errors.As(err, &exit) {
		t.Errorf("error = %v, want context.Canceled and neither the fetch's nor the restore's cause", err)
	}
	if err == nil || !strings.Contains(err.Error(), "restore the dropped refs: git update-ref") ||
		!strings.Contains(err.Error(), "no room") {
		t.Errorf("error = %v, want the restore's failure in it", err)
	}
	wantNoMark(t, r)
}

func TestFetchTimesOut(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	if r.fetchTimeout != 30*time.Second {
		t.Fatalf("fetchTimeout = %v, want 30s", r.fetchTimeout)
	}
	newUpstream(t, r)
	r.fetchTimeout = time.Second
	listing := filepath.Join(t.TempDir(), "listing")
	// The trailing command keeps the shell from replacing itself with sleep.
	fakeGit(t, r, on("ls-remote", "(: > '"+listing+"'; exec sleep 60); exit 1"))
	r.withTimeout = relaytest.ClockFrom(relaytest.Appears(t, listing))

	_, err := r.Mirror(anonymous).Fetch(context.Background())

	if !errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("error = %v, want ErrUnreachable", err)
	}
	// A helper left running would hold git's pipes until gitWaitDelay closes them.
	if late := relaytest.Since(t, listing) - r.fetchTimeout; late >= gitWaitDelay/2 {
		t.Errorf("returned %v after the time ran out", late)
	}
}

// The time may run out in a step that does not talk to the upstream: reading the
// configuration before it, dropping stale refs or keeping the default branch
// during, or the snapshot after.
func TestFetchRunningOutOfTimeInALocalStepRecordsAnOutage(t *testing.T) {
	t.Parallel()
	for step, fake := range map[string]func(stall, dir string) string{
		"first config read": func(stall, _ string) string { return on("config", stall) },
		"stale refs":        func(stall, _ string) string { return on("for-each-ref", stall) },
		"default branch":    func(stall, _ string) string { return on("symbolic-ref", stall) },
		"final snapshot": func(stall, dir string) string {
			fetched := filepath.Join(dir, "fetched")
			return on("fetch", ": > '"+fetched+"'") + "\n" +
				on("for-each-ref", "if [ -e '"+fetched+"' ]; then "+stall+"; fi")
		},
	} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			u := newUpstream(t, r)
			u.push(t, u.work.Commit(t, "one", nil)+":refs/heads/main")
			r.fetchTimeout = time.Second
			dir := t.TempDir()
			stalled := filepath.Join(dir, "stalled")
			fakeGit(t, r, fake("(: > '"+stalled+"'; exec sleep 60); exit 128", dir))
			r.withTimeout = relaytest.ClockFrom(relaytest.Appears(t, stalled))

			_, err := r.Mirror(anonymous).Fetch(context.Background())

			if !errors.Is(err, relay.ErrUnreachable) {
				t.Errorf("error = %v, want ErrUnreachable", err)
			}
			relaytest.Since(t, stalled)
			calls := filepath.Join(dir, "calls")
			fakeGit(t, r, "printf '%s\\n' \"$*\" >> '"+calls+"'")
			if _, err := r.Mirror(anonymous).Fetch(context.Background()); !errors.Is(err, relay.ErrUnreachable) {
				t.Errorf("next fetch: error = %v, want ErrUnreachable", err)
			}
			if _, err := os.Stat(calls); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the next fetch ran Git: %v", err)
			}
		})
	}
}

func TestFetchCancelledRecordsNoOutage(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	newUpstream(t, r)
	started := filepath.Join(t.TempDir(), "started")
	fakeGit(t, r, on("ls-remote", "(: > '"+started+"'; exec sleep 60); exit 1"))

	_, err := r.Mirror(anonymous).Fetch(cancelOnce(t, started))

	if !errors.Is(err, context.Canceled) || errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("error = %v, want context.Canceled alone", err)
	}
	wantNoMark(t, r)
}

func TestRecentOutage(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	log := filepath.Join(t.TempDir(), "calls")
	fakeGit(t, r, "printf '%s\\n' \"$*\" >> '"+log+"'")
	mirror := r.Mirror(anonymous)
	ctx := context.Background()
	calls := func() int { return strings.Count(readFile(t, log), "\n") }

	setUpstreamURL(t, r, filepath.Join(t.TempDir(), "missing.git"))
	if _, err := mirror.Fetch(ctx); !errors.Is(err, relay.ErrUnreachable) {
		t.Fatalf("error = %v, want ErrUnreachable", err)
	}
	setUpstreamURL(t, r, u.dir)

	before := calls()
	if _, err := mirror.Fetch(ctx); !errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("right after a failure: error = %v, want ErrUnreachable", err)
	}
	if calls() != before {
		t.Errorf("right after a failure Git ran: %s", readFile(t, log))
	}

	if err := r.MarkOutage(time.Now().Add(-31 * time.Second)); err != nil {
		t.Fatal(err)
	}
	before = calls()
	if _, err := mirror.Fetch(ctx); err != nil {
		t.Fatalf("after the outage was forgotten: %v", err)
	}
	if calls() == before {
		t.Error("after the outage was forgotten Git did not run")
	}
	wantNoMark(t, r)

	if err := r.MarkOutage(time.Now()); err != nil {
		t.Fatal(err)
	}
	before = calls()
	if _, err := mirror.Fetch(ctx); !errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("after MarkOutage: error = %v, want ErrUnreachable", err)
	}
	if calls() != before {
		t.Errorf("after MarkOutage Git ran: %s", readFile(t, log))
	}
}

// A clock set back leaves the mark in the future, where it would never age.
func TestOutageMarkedInTheFutureIsNotRecent(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	newUpstream(t, r)
	if err := r.MarkOutage(time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	fetch(t, r)

	wantNoMark(t, r)
}

var githubLogin = relay.Login{Host: "github.com", User: "x-access-token", Token: "s3cret"}

func TestTokenStaysHidden(t *testing.T) {
	cases := map[string]struct {
		url, inherited string
		login          relay.Login
		asked          bool
	}{
		"github.com":        {url: "https://github.com/o/r", login: githubLogin, asked: true},
		"in any case":       {url: "HTTPS://GitHub.com/o/r", login: githubLogin, asked: true},
		"no login for it":   {url: "https://example.com/o/r", inherited: "ambient", asked: true},
		"not https":         {url: "http://github.com/o/r", inherited: "ambient"},
		"a user of its own": {url: "https://me:pw@github.com/o/r", inherited: "ambient"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			setUpstreamURL(t, r, c.url)
			if c.inherited != "" {
				t.Setenv("GIT_RELAY_TOKEN", c.inherited)
			}
			dir := t.TempDir()
			args, seen := filepath.Join(dir, "args"), filepath.Join(dir, "token")
			fakeGit(t, r, on("ls-remote", "printf '%s\\n' \"$*\" > '"+args+"'\n"+
				"printf '%s' \"$GIT_RELAY_TOKEN\" > '"+seen+"'\n"+
				"echo \"fatal: rejected token <$GIT_RELAY_TOKEN>\" >&2\n"+
				"exit 128"))
			asked := false
			logIn := func(_ context.Context, url string) (relay.Login, error) {
				asked = true
				if url != c.url {
					t.Errorf("token asked for %q, want %q", url, c.url)
				}
				return c.login, nil
			}

			_, err := r.Mirror(logIn).Fetch(context.Background())

			if !errors.Is(err, relay.ErrUnreachable) {
				t.Fatalf("error = %v, want ErrUnreachable", err)
			}
			if asked != c.asked {
				t.Errorf("token asked = %v, want %v", asked, c.asked)
			}
			logged := readFile(t, args)
			if !strings.Contains(logged, "-c credential.helper= ") || strings.Contains(logged, "s3cret") {
				t.Errorf("Git's arguments: %s", logged)
			}
			if got := readFile(t, seen); got != c.login.Token {
				t.Errorf("Git got the token %q, want %q", got, c.login.Token)
			}
			redacted := "rejected token <>"
			if c.login.Token != "" {
				redacted = "rejected token <***>"
			}
			if strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), redacted) {
				t.Errorf("error %q, want %q in it", err, redacted)
			}
		})
	}
}

func TestTheFetchGetsTheTokenToo(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	setUpstreamURL(t, r, "https://github.com/o/r")
	dir := t.TempDir()
	args, seen := filepath.Join(dir, "args"), filepath.Join(dir, "token")
	// ls-remote answers as an empty upstream, so that no test reaches GitHub.
	fakeGit(t, r, on("ls-remote", "exit 0")+"\n"+on("fetch", "printf '%s\\n' \"$*\" > '"+args+"'\n"+
		"printf '%s' \"$GIT_RELAY_TOKEN\" > '"+seen+"'\n"+
		"echo \"fatal: rejected token <$GIT_RELAY_TOKEN>\" >&2\n"+
		"exit 128"))

	_, err := r.Mirror(func(context.Context, string) (relay.Login, error) { return githubLogin, nil }).Fetch(context.Background())

	if !errors.Is(err, relay.ErrUnreachable) {
		t.Fatalf("error = %v, want ErrUnreachable", err)
	}
	logged := readFile(t, args)
	if !strings.Contains(logged, "-c credential.helper= -c credential.https://github.com.username=x-access-token -c credential.https://github.com.helper=") ||
		strings.Contains(logged, "s3cret") {
		t.Errorf("Git's arguments: %s", logged)
	}
	if got := readFile(t, seen); got != "s3cret" {
		t.Errorf("Git got the token %q, want s3cret", got)
	}
	if strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "rejected token <***>") {
		t.Errorf("error %q does not hide the token", err)
	}
}

// fetchWithToken fetches from a GitHub URL with the token source and fails the
// test if the upstream is contacted: no test may reach GitHub.
func fetchWithToken(t *testing.T, ctx context.Context, r *Repo, logIn LogIn) error {
	t.Helper()
	setUpstreamURL(t, r, "https://github.com/o/r")
	ran := filepath.Join(t.TempDir(), "ran")
	fakeGit(t, r, on("ls-remote", ": > '"+ran+"'; exit 1"))

	_, err := r.Mirror(logIn).Fetch(ctx)

	if _, statErr := os.Stat(ran); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("ls-remote ran: %v", statErr)
	}
	return err
}

// wantNextFetchAsks fetches once more and reports whether the token source was
// asked again, which a recorded outage rules out.
func wantNextFetchAsks(t *testing.T, r *Repo, want bool) {
	t.Helper()
	asked := false
	_, err := r.Mirror(func(context.Context, string) (relay.Login, error) {
		asked = true
		return relay.Login{}, errors.New("no token")
	}).Fetch(context.Background())
	if !errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("next fetch: error = %v, want ErrUnreachable", err)
	}
	if asked != want {
		t.Errorf("next fetch asked for a token = %v, want %v", asked, want)
	}
}

func TestTokenSourceThatCannotReachTheUpstreamRecordsAnOutage(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	failure := fmt.Errorf("GitHub's API: %w", relay.ErrUnreachable)

	err := fetchWithToken(t, context.Background(), r, func(context.Context, string) (relay.Login, error) { return relay.Login{}, failure })

	if !errors.Is(err, relay.ErrUnreachable) || !errors.Is(err, failure) {
		t.Errorf("error = %v, want ErrUnreachable and the token's", err)
	}
	wantNextFetchAsks(t, r, false)
}

// untilEnded is a token source that answers only once its context ends, and
// gives up on a fetch that sets no limit.
func untilEnded(ctx context.Context, _ string) (relay.Login, error) {
	select {
	case <-ctx.Done():
		return relay.Login{}, ctx.Err()
	case <-time.After(5 * time.Second):
		return relay.Login{}, errors.New("the token source was given no limit")
	}
}

func TestTokenThatUsesUpTheFetchsTimeRecordsAnOutage(t *testing.T) {
	r := newRepo(t)
	r.fetchTimeout = 100 * time.Millisecond
	asked := make(chan struct{})
	r.withTimeout = relaytest.ClockFrom(asked)

	err := fetchWithToken(t, context.Background(), r, func(limit context.Context, url string) (relay.Login, error) {
		close(asked)
		return untilEnded(limit, url)
	})

	if !errors.Is(err, relay.ErrUnreachable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want ErrUnreachable and the deadline's", err)
	}
	wantNextFetchAsks(t, r, false)
}

func TestCallerCancellingDuringTheTokenRecordsNoOutage(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	err := fetchWithToken(t, ctx, r, func(limit context.Context, url string) (relay.Login, error) {
		cancel()
		return untilEnded(limit, url)
	})

	if !errors.Is(err, context.Canceled) || errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("error = %v, want context.Canceled alone", err)
	}
	wantNoMark(t, r)
	wantNextFetchAsks(t, r, true)
}

func TestOtherTokenErrorRecordsNoOutage(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	failure := errors.New("no token today")

	err := fetchWithToken(t, context.Background(), r, func(context.Context, string) (relay.Login, error) { return relay.Login{}, failure })

	if !errors.Is(err, relay.ErrUnreachable) || !errors.Is(err, failure) {
		t.Errorf("error = %v, want ErrUnreachable and the token's", err)
	}
	wantNoMark(t, r)
	wantNextFetchAsks(t, r, true)
}

// A caller's deadline is a limit on the fetch, not a caller that went away.
func TestCallersDeadlineRunningOutRecordsAnOutage(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	newUpstream(t, r)
	listing := filepath.Join(t.TempDir(), "listing")
	fakeGit(t, r, on("ls-remote", "(: > '"+listing+"'; exec sleep 60); exit 1"))
	ctx, cancel := relaytest.ClockFrom(relaytest.Appears(t, listing))(context.Background(), time.Second)
	defer cancel()

	_, err := r.Mirror(anonymous).Fetch(ctx)

	if !errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("error = %v, want ErrUnreachable", err)
	}
	if _, err := os.Stat(filepath.Join(r.Path(), "relay-outage")); err != nil {
		t.Errorf("no outage is marked: %v", err)
	}
	relaytest.Since(t, listing)
}

func TestALoginIsOfferedToItsHostOnly(t *testing.T) {
	r := newRepo(t)
	global := filepath.Join(t.TempDir(), "gitconfig")
	relaytest.Git(t, "", "config", "--file", global, "credential.helper", "!echo password=ambient")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	fill := func(login relay.Login, protocol, host string) string {
		t.Helper()
		call := r.authenticated(context.Background(), login, "credential", "fill")
		call.cmd.Stdin = strings.NewReader("protocol=" + protocol + "\nhost=" + host + "\n\n")
		// Git fails when no helper answers and it may not prompt.
		out, _ := call.run()
		return out
	}

	for _, host := range []string{"github.com", "GitHub.com"} {
		out := fill(githubLogin, "https", host)
		if !strings.Contains(out, "username=x-access-token\n") || !strings.Contains(out, "password=s3cret\n") {
			t.Errorf("https://%s got %q", host, out)
		}
	}
	for _, other := range [][2]string{
		{"https", "example.com"}, {"https", "github.com.evil.test"}, {"http", "github.com"},
	} {
		if out := fill(githubLogin, other[0], other[1]); strings.Contains(out, "s3cret") || strings.Contains(out, "ambient") {
			t.Errorf("%s://%s got %q", other[0], other[1], out)
		}
	}

	elsewhere := relay.Login{Host: "git.example.test", User: "bot", Token: "s3cret"}
	if out := fill(elsewhere, "https", "git.example.test"); !strings.Contains(out, "username=bot\npassword=s3cret\n") {
		t.Errorf("https://git.example.test got %q", out)
	}
	if out := fill(elsewhere, "https", "github.com"); strings.Contains(out, "s3cret") {
		t.Errorf("github.com got the login of another host: %q", out)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestSnapshotWithoutAnUpstreamHoldsTheDefaultBranch(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	work := relaytest.NewWork(t)
	snapshot := func() relay.Snapshot {
		t.Helper()
		s, err := r.Snapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	main := work.Commit(t, "one", map[string]string{"a": "1"})
	// A branch below an unborn default branch is not that branch.
	work.Git(t, "push", "-q", r.Path(), "main:refs/heads/trunk/x")
	relaytest.Git(t, r.Path(), "symbolic-ref", "HEAD", "refs/heads/trunk")
	if got := snapshot().LocalHead; got != "" {
		t.Errorf("unborn: LocalHead = %q, want none", got)
	}

	work.Git(t, "push", "-q", r.Path(), "main")
	relaytest.Git(t, r.Path(), "symbolic-ref", "HEAD", "refs/heads/main")
	if got := snapshot().LocalHead; got != main {
		t.Errorf("LocalHead = %q, want %q", got, main)
	}
}

// Not parallel: it sets variables.
func TestARefreshRunsNoHook(t *testing.T) {
	inOwnHooks := func(r *Repo) string { return filepath.Join(r.Path(), "hooks") }
	elsewhere := func(r *Repo) string { return filepath.Join(r.Path(), "elsewhere") }
	for name, test := range map[string]struct {
		hooks func(*Repo) string
		name  func(t *testing.T, r *Repo, hooks string)
	}{
		"in the repository's hooks": {inOwnHooks, func(*testing.T, *Repo, string) {}},
		"where the repository's config points": {elsewhere, func(t *testing.T, r *Repo, hooks string) {
			relaytest.Git(t, r.Path(), "config", "core.hooksPath", hooks)
		}},
		"where the environment points": {elsewhere, func(t *testing.T, _ *Repo, hooks string) {
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
			t.Setenv("GIT_CONFIG_VALUE_0", hooks)
		}},
		"where a calling Git's -c points": {elsewhere, func(t *testing.T, _ *Repo, hooks string) {
			t.Setenv("GIT_CONFIG_PARAMETERS", "'core.hooksPath'='"+hooks+"'")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			u := newUpstream(t, r)
			u.push(t, u.work.Commit(t, "one", nil)+":refs/heads/main")
			ran := filepath.Join(t.TempDir(), "ran")
			for _, hook := range []string{"reference-transaction", "pre-auto-gc"} {
				relaytest.WriteScript(t, filepath.Join(test.hooks(r), hook), "echo "+hook+" >> '"+ran+"'")
			}
			test.name(t, r, test.hooks(r))

			fetch(t, r)

			if hooks, err := os.ReadFile(ran); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refresh ran %q, %v, want no hook", hooks, err)
			}
		})
	}
}
