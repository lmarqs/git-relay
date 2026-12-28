// Package publisher pushes what the git user publishes, as the only user that
// holds the upstream's write credential.
package publisher

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
)

// LogIn returns the login for url, one without a token when url gets none. It
// serves both Server.PushLogin and Server.ReadLogin, which take its errors
// differently. For a push, one that matches relay.ErrNotAsked leaves no
// Outcome, one that matches relay.ErrRefused refuses the push, and any other
// means that the upstream could not be reached. For a read, only one that
// matches relay.ErrUnreachable means that, as for gitrepo.LogIn.
type LogIn func(ctx context.Context, url string) (relay.Login, error)

// Session is what one push of the git user comes with.
type Session struct{ Repo, URL, Quarantine string }

const (
	maxPublications = 100
	// How long a killed git may hold its pipes open before they are closed.
	pipeWait = 5 * time.Second
	// The upstream writes to stderr as much as it likes; stdout has room for a
	// line about each of the publications, however long their names.
	maxStderr = 64 << 10
	maxStdout = 1 << 20
)

// Every push takes the namespaces by wildcard, which leaves each name as it is.
var namespaces = []string{"refs/heads/*:refs/heads/*", "refs/tags/*:refs/tags/*", "refs/dolt/*:refs/dolt/*"}

// The shell reads the token from the environment when git runs the helper, so
// the token never appears in an argument list.
const credentialHelper = `!f() { if [ "$1" = get ]; then echo "password=$GIT_RELAY_TOKEN"; fi; }; f`

type pusher struct {
	root      string // git root: the session's paths lie inside it
	scratch   string // the daemon's own directory, where each push's repository is made
	logIn     LogIn
	protocols string   // the setting publisher.protocols
	extraEnv  []string // added to git's environment; only tests set it
	gitPath   string   // "" is git from PATH; only tests set it
}

// publish writes pubs upstream in one atomic push, each leased on its Old. The
// Detail of every result but Accepted says why, and never holds the token. An
// error, with a zero Outcome, means that the daemon failed before it asked the
// upstream anything.
func (p pusher) publish(ctx context.Context, s Session, pubs []relay.Publication) (relay.Outcome, error) {
	quarantine, objects, err := p.vet(s, pubs)
	if err != nil {
		return refused(err.Error()), nil
	}
	repo, err := stage(p.scratch, pubs)
	if err != nil {
		return relay.Outcome{}, fmt.Errorf("cannot make the repository to push from: %w", err)
	}
	// The views go with it.
	defer os.RemoveAll(repo)
	env := append(cleanEnv(repo), "GIT_DIR="+repo)
	var views []string
	for _, borrowed := range []struct{ variable, dir string }{
		{"GIT_OBJECT_DIRECTORY", quarantine},
		{"GIT_ALTERNATE_OBJECT_DIRECTORIES", objects},
	} {
		view, err := viewObjects(repo, borrowed.dir)
		if err != nil {
			return relay.Outcome{}, fmt.Errorf("cannot show git the pushed objects: %w", err)
		}
		views = append(views, filepath.Base(view))
		env = append(env, borrowed.variable+"="+view)
	}

	if err := readable(ctx, p.gitPath, env, pubs); err != nil {
		return relay.Outcome{}, err
	}
	login, err := p.logIn(ctx, s.URL)
	if err != nil {
		if errors.Is(err, relay.ErrNotAsked) {
			return relay.Outcome{}, err
		}
		return tokenFailure(err), nil
	}
	if login.Host == "" && strings.HasPrefix(s.URL, "https://") {
		return refused("git-relay has no login for the address in remote.github.url"), nil
	}
	protocols := "https"
	if p.protocols == "https:file" {
		protocols = p.protocols
	}
	env = append(env, "GIT_ALLOW_PROTOCOL="+protocols, "GIT_RELAY_TOKEN="+login.Token)
	u := upload{
		gitPath: p.gitPath, url: s.URL, env: append(env, p.extraEnv...), login: login, pubs: pubs, views: views,
	}
	if gone := deletions(pubs); len(gone) > 0 {
		if outcome, err := u.holdOld(ctx, gone); err != nil || outcome.Result != relay.Accepted {
			return outcome, err
		}
	}
	return u.push(ctx)
}

func deletions(pubs []relay.Publication) []relay.Publication {
	return slices.DeleteFunc(slices.Clone(pubs), func(p relay.Publication) bool { return p.New != "" })
}

// vet refuses what must not reach the upstream, and returns the two object
// directories the session lends. It trusts nothing of s and pubs.
func (p pusher) vet(s Session, pubs []relay.Publication) (quarantine, objects string, err error) {
	if err := checkCount(pubs); err != nil {
		return "", "", err
	}
	listed := map[string]bool{}
	for _, pub := range pubs {
		switch {
		case !relay.Publishable(pub.Ref):
			return "", "", fmt.Errorf("%q cannot be published", pub.Ref)
		case listed[pub.Ref]:
			return "", "", fmt.Errorf("%s is listed twice", pub.Ref)
		case pub.New == "" && pub.Old == "":
			return "", "", fmt.Errorf("%s has neither an old nor a new object", pub.Ref)
		case pub.New != "" && !isObjectID(pub.New) || pub.Old != "" && !isObjectID(pub.Old):
			return "", "", fmt.Errorf("%s: malformed object ID", pub.Ref)
		}
		listed[pub.Ref] = true
	}
	if why := confusion(pubs, func(ref string) bool { return listed[ref] }); why != "" {
		return "", "", errors.New(why)
	}
	repo, err := p.confine(s.Repo)
	if err != nil {
		return "", "", err
	}
	objects, err = p.confine(filepath.Join(repo, "objects"))
	if err != nil {
		return "", "", err
	}
	quarantine, err = p.confine(s.Quarantine)
	if err != nil {
		return "", "", err
	}
	if err := p.checkURL(s.URL); err != nil {
		return "", "", err
	}
	return quarantine, objects, nil
}

func checkCount(pubs []relay.Publication) error {
	if len(pubs) == 0 || len(pubs) > maxPublications {
		return fmt.Errorf("a push publishes 1 to %d refs, not %d", maxPublications, len(pubs))
	}
	return nil
}

var objectID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// The zero ID stands for no object.
func isObjectID(id string) bool { return objectID.MatchString(id) && strings.Trim(id, "0") != "" }

// confine resolves path, which must lie inside the git root.
func (p pusher) confine(path string) (string, error) {
	outside := fmt.Errorf("%q is not a directory inside the git root", path)
	if !filepath.IsAbs(path) {
		return "", outside
	}
	root, err := filepath.EvalSymlinks(p.root)
	if err != nil {
		return "", outside
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", outside
	}
	relative, err := filepath.Rel(root, resolved)
	// A colon or a line feed would split a list of object directories.
	if err != nil || relative == "." || !filepath.IsLocal(relative) || strings.ContainsAny(resolved, ":\n") {
		return "", outside
	}
	return resolved, nil
}

// checkURL allows https, and file for tests. Its error does not quote raw, which
// may hold a password.
func (p pusher) checkURL(raw string) error {
	parsed, err := url.Parse(raw)
	allowed := strings.HasPrefix(raw, "https://") || p.protocols == "https:file" && strings.HasPrefix(raw, "file://")
	if err != nil || !allowed || parsed.User != nil {
		return errors.New("the upstream URL must be an https URL without credentials")
	}
	return nil
}

// readable fails unless git can read what each of pubs pushes. git push finds out
// too late: it fails as it does for an upstream it cannot reach.
func readable(ctx context.Context, gitPath string, env []string, pubs []relay.Publication) error {
	var ids strings.Builder
	for _, pub := range pubs {
		if pub.New != "" {
			ids.WriteString(pub.New + "\n")
		}
	}
	cmd := gitCommand(ctx, gitPath, env, "cat-file", "--batch-check")
	answers := &capped{max: maxStdout}
	cmd.Stdin, cmd.Stdout = strings.NewReader(ids.String()), answers
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("cannot read the pushed objects: %w", cmp.Or(ctx.Err(), err))
	}
	for _, answer := range strings.Split(answers.String(), "\n") {
		if id, missing := strings.CutSuffix(answer, " missing"); missing {
			return fmt.Errorf("cannot read %s", id)
		}
	}
	return nil
}

func refused(detail string) relay.Outcome {
	return relay.Outcome{Result: relay.Refused, Detail: detail}
}

// unfinished is the outcome of a push that ctx ended: the upstream did not
// confirm it.
func unfinished(ctx context.Context, said string) relay.Outcome {
	detail := strings.TrimSuffix("the push did not finish: "+ctx.Err().Error()+"; "+said, "; ")
	return relay.Outcome{Result: relay.Unreachable, Detail: detail}
}

func tokenFailure(err error) relay.Outcome {
	if errors.Is(err, relay.ErrRefused) {
		return refused(err.Error())
	}
	return relay.Outcome{Result: relay.Unreachable, Detail: err.Error()}
}

// upload is one vetted push on its way upstream.
type upload struct {
	gitPath string
	url     string
	env     []string
	login   relay.Login
	pubs    []relay.Publication
	views   []string // names of the directories that show git the pushed objects
}

// git runs git against the upstream, with the login on offer to its own host only.
func (u upload) git(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	config := []string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper="}
	if u.login.Token != "" {
		at := "credential.https://" + u.login.Host
		config = append(config, "-c", at+".username="+u.login.User, "-c", at+".helper="+credentialHelper)
	}
	return runGit(ctx, u.gitPath, u.env, append(config, args...)...)
}

// push returns an error, and no Outcome, if git push never ran.
func (u upload) push(ctx context.Context) (relay.Outcome, error) {
	args := []string{"push", "--porcelain", "--atomic", "--no-verify", "--no-follow-tags", "--no-recurse-submodules"}
	args = append(append(args, leases(u.pubs)...), "--", u.url)
	args = append(args, namespaces...)
	for _, pub := range deletions(u.pubs) {
		args = append(args, ":"+pub.Ref)
	}
	stdout, stderr, err := u.git(ctx, args...)
	if err != nil {
		return u.failed(ctx, stdout, stderr, err)
	}
	if ref, found := u.leftOut(stdout); found {
		return refused("git did not push " + ref), nil
	}
	return relay.Outcome{Result: relay.Accepted}, nil
}

// failed is the outcome of a git push that ended with err.
func (u upload) failed(ctx context.Context, stdout, stderr string, err error) (relay.Outcome, error) {
	if outcome, ended, err := u.cutShort(ctx, stdout, stderr, err); ended {
		return outcome, err
	}
	why := u.detail(stderr, stdout, false)
	result, settled := u.classify(stdout, stderr)
	var at map[string]string
	if !settled {
		result, at = u.compare(ctx)
		// A listing cut short says nothing about the upstream.
		if ctx.Err() != nil {
			return unfinished(ctx, why), nil
		}
	}
	// The pusher is shown a refusal, so it holds only what the upstream said.
	if result == relay.Refused {
		exists := func(ref string) bool { return at[ref] != "" }
		why = cmp.Or(u.detail(stderr, stdout, true), confusion(u.pubs, exists))
	}
	return relay.Outcome{Result: result, Detail: cmp.Or(why, err.Error())}, nil
}

// cutShort answers for a git that never ran, or that ctx ended.
func (u upload) cutShort(ctx context.Context, stdout, stderr string, err error) (outcome relay.Outcome, ended bool, _ error) {
	var unrun notStarted
	if errors.As(err, &unrun) {
		return relay.Outcome{}, true, fmt.Errorf("git did not start: %w", err)
	}
	if ctx.Err() != nil {
		return unfinished(ctx, u.detail(stderr, stdout, false)), true, nil
	}
	return relay.Outcome{}, false, nil
}

// holdOld is Accepted if the upstream has each of pubs at its Old, and Moved if not.
func (u upload) holdOld(ctx context.Context, pubs []relay.Publication) (relay.Outcome, error) {
	at, stderr, err := u.list(ctx, pubs)
	if err != nil {
		if outcome, ended, err := u.cutShort(ctx, "", stderr, err); ended {
			return outcome, err
		}
		why := cmp.Or(u.detail(stderr, "", false), err.Error())
		return relay.Outcome{Result: relay.Unreachable, Detail: why}, nil
	}
	for _, pub := range pubs {
		if at[pub.Ref] != pub.Old {
			return relay.Outcome{Result: relay.Moved, Detail: pub.Ref + " is not at " + pub.Old}, nil
		}
	}
	return relay.Outcome{Result: relay.Accepted}, nil
}

// refReport reads a line of git push --porcelain about a ref.
func refReport(line string) (flag, ref, summary string, ok bool) {
	fields := strings.Split(line, "\t")
	if len(fields) != 3 {
		return "", "", "", false
	}
	_, ref, _ = strings.Cut(fields[1], ":")
	return fields[0], ref, fields[2], true
}

func (u upload) publishes(ref string) bool {
	return slices.ContainsFunc(u.pubs, func(p relay.Publication) bool { return p.Ref == ref })
}

// leftOut names a publication that a successful push does not report. Git skips
// a ref it cannot read and succeeds with the others.
func (u upload) leftOut(report string) (ref string, found bool) {
	pushed := map[string]bool{}
	for _, line := range strings.Split(report, "\n") {
		if flag, ref, _, ok := refReport(line); ok && flag != "!" {
			pushed[ref] = true
		}
	}
	for _, pub := range u.pubs {
		if !pushed[pub.Ref] {
			return pub.Ref, true
		}
	}
	return "", false
}

// What git says, in place of a report, when a ref to push and a lookalike are both upstream.
const ambiguous = "matches more than one"

// classify reads what a failed push reported. settled is false when only the
// upstream's refs can tell what happened.
func (u upload) classify(report, stderr string) (result relay.Result, settled bool) {
	reached, stale := strings.Contains(stderr, ambiguous), false
	for _, line := range strings.Split(report, "\n") {
		flag, ref, summary, ok := refReport(line)
		if !ok {
			continue
		}
		reached = true
		// The upstream may have applied a push whose reply was lost.
		if strings.HasPrefix(summary, "[remote failure]") {
			return relay.Unreachable, true
		}
		stale = stale || u.publishes(ref) && flag == "!" && summary == "[rejected] (stale info)"
	}
	switch {
	case !reached:
		return relay.Unreachable, true
	case stale:
		return relay.Moved, true
	}
	return 0, false
}

// list is where the upstream has pubs, and other refs whose names end as theirs do.
func (u upload) list(ctx context.Context, pubs []relay.Publication) (at map[string]string, stderr string, err error) {
	args := []string{"ls-remote", "--refs", "--", u.url}
	for _, pub := range pubs {
		args = append(args, pub.Ref)
	}
	stdout, stderr, err := u.git(ctx, args...)
	if err != nil {
		return nil, stderr, err
	}
	at = map[string]string{}
	for _, line := range strings.Split(stdout, "\n") {
		if object, ref, found := strings.Cut(line, "\t"); found {
			at[ref] = object
		}
	}
	return at, stderr, nil
}

// compare tells a ref that moved from a refusal by where the upstream's refs are
// now: a ref that moves after the upstream advertised it is rejected like any
// other failure.
func (u upload) compare(ctx context.Context) (result relay.Result, at map[string]string) {
	at, _, err := u.list(ctx, u.pubs)
	if err != nil {
		return relay.Refused, nil
	}
	result = relay.Accepted
	for _, pub := range u.pubs {
		switch now := at[pub.Ref]; {
		case pub.New != "" && now == pub.New:
		case now == pub.Old:
			result = relay.Refused
		default:
			return relay.Moved, at
		}
	}
	return result, at
}

// detail is what git said, on one line and without the token. It drops what git
// said of a borrowed file: the git user may have linked it to any file, and git
// prints the version it reads there. With upstreamOnly it keeps what the
// upstream said and drops git's own messages.
func (u upload) detail(stderr, stdout string, upstreamOnly bool) string {
	var kept []string
	keep := func(output string, fromUpstream func(string) bool) {
		for _, line := range strings.Split(output, "\n") {
			if upstreamOnly && !fromUpstream(line) || u.namesBorrowed(line) {
				continue
			}
			line = strings.TrimSpace(strings.ReplaceAll(line, "\t", " "))
			if line == "" || line == "Done" || strings.HasPrefix(line, "To ") || strings.HasPrefix(line, "hint:") {
				continue
			}
			kept = append(kept, line)
		}
	}
	keep(stderr, func(line string) bool { return strings.HasPrefix(line, "remote:") })
	keep(stdout, func(line string) bool {
		_, ref, _, ok := refReport(line)
		return ok && u.publishes(ref)
	})
	text := strings.Join(kept, "; ")
	if u.login.Token != "" {
		text = strings.ReplaceAll(text, u.login.Token, "***")
	}
	return text
}

func (u upload) namesBorrowed(line string) bool {
	return slices.ContainsFunc(u.views, func(view string) bool { return strings.Contains(line, view) })
}

// cleanEnv is the environment of git, built from nothing so that no one's
// configuration applies.
func cleanEnv(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}
}

// gitCommand is git in its own process group, so that cancelling ctx also kills
// the helpers git started.
func gitCommand(ctx context.Context, gitPath string, env []string, args ...string) *exec.Cmd {
	// The git user could link these files to any file the daemon reads. Git
	// echoes a line it cannot parse in the chain file of either index, and bytes
	// of a bitmap without naming it.
	unindexed := []string{"-c", "core.multiPackIndex=false", "-c", "core.commitGraph=false", "-c", "pack.useBitmaps=false"}
	cmd := exec.CommandContext(ctx, cmp.Or(gitPath, "git"), append(unindexed, args...)...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = pipeWait
	return cmd
}

// notStarted is the error of a git that never ran.
type notStarted struct{ error }

// runGit runs git to its end.
func runGit(ctx context.Context, gitPath string, env []string, args ...string) (stdout, stderr string, err error) {
	cmd := gitCommand(ctx, gitPath, env, args...)
	out, errs := &capped{max: maxStdout}, &capped{max: maxStderr}
	cmd.Stdout, cmd.Stderr = out, errs
	if err := cmd.Start(); err != nil {
		return "", "", notStarted{err}
	}
	err = cmd.Wait()
	// Git itself succeeded; only something it left behind kept a pipe open.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return out.String(), errs.String(), err
}

// capped keeps the first max bytes written to it.
type capped struct {
	max  int
	kept []byte
	cut  bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := min(len(p), c.max-len(c.kept))
	c.kept = append(c.kept, p[:n]...)
	c.cut = c.cut || n < len(p)
	return len(p), nil
}

// String leaves out a last line that was cut short: it could hold part of the
// token, which would not be recognised.
func (c *capped) String() string {
	if c.cut {
		return string(c.kept[:bytes.LastIndexByte(c.kept, '\n')+1])
	}
	return string(c.kept)
}
