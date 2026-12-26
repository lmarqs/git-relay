// Package publisher pushes what the git user publishes, as the only user that
// holds the GitHub write credential.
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

	"github.com/lmarqs/worker/internal/relay"
)

// Token mints a GitHub token for url, "" when url gets none.
type Token func(ctx context.Context, url string) (string, error)

// Session is what one push of the git user comes with.
type Session struct{ Repo, URL, Quarantine string }

const (
	maxPublications = 100
	pushTimeout     = 120 * time.Second
	// How long a killed git may hold its pipes open before they are closed.
	pipeWait = 5 * time.Second
	// The upstream writes to stderr as much as it likes; stdout has room for a
	// line about each of the publications, however long their names.
	maxStderr = 64 << 10
	maxStdout = 1 << 20
)

// Every push takes both namespaces by wildcard, which leaves each name as it is.
var refspecs = []string{"refs/heads/agents/*:refs/heads/agents/*", "refs/dolt/*:refs/dolt/*"}

// The shell reads the token from the environment when git runs the helper, so
// the token never appears in an argument list.
const credentialHelper = `credential.https://github.com.helper=!f() { if [ "$1" = get ]; then echo username=x-access-token; echo "password=$GIT_RELAY_TOKEN"; fi; }; f`

type pusher struct {
	root      string // git root: the session's paths lie inside it
	scratch   string // the daemon's own directory, where each push's repository is made
	token     Token
	protocols string        // value of GIT_RELAY_PROTOCOLS
	timeout   time.Duration // for the upstream push; 0 is 120 s
	extraEnv  []string      // added to git's environment; only tests set it
	gitPath   string        // "" is git from PATH; only tests set it
	limit     timeLimit
}

// timeLimit is context.WithTimeout when nil; only tests set it, to start the
// clock later.
type timeLimit func(context.Context, time.Duration) (context.Context, context.CancelFunc)

func (l timeLimit) of(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if l == nil {
		return context.WithTimeout(ctx, d)
	}
	return l(ctx, d)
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

	timeout := p.timeout
	if timeout == 0 {
		timeout = pushTimeout
	}
	ctx, cancel := p.limit.of(ctx, timeout)
	defer cancel()
	if err := fastForwards(ctx, p.gitPath, env, pubs); err != nil {
		if ctx.Err() != nil {
			return relay.Outcome{}, fmt.Errorf("checking the history did not finish: %w", ctx.Err())
		}
		return refused(err.Error()), nil
	}
	if err := readable(ctx, p.gitPath, env, pubs); err != nil {
		return relay.Outcome{}, err
	}
	token, err := p.token(ctx, s.URL)
	if err != nil {
		var own interface{ Local() bool }
		if errors.As(err, &own) && own.Local() {
			return relay.Outcome{}, err
		}
		return tokenFailure(err), nil
	}
	protocols := "https"
	if p.protocols == "https:file" {
		protocols = p.protocols
	}
	env = append(env, "GIT_ALLOW_PROTOCOL="+protocols, "GIT_RELAY_TOKEN="+token)
	u := upload{
		gitPath: p.gitPath, url: s.URL, env: append(env, p.extraEnv...), token: token, pubs: pubs, views: views,
	}
	return u.push(ctx)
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
		case !relay.Publishable(pub.Ref) || !wellFormed(pub.Ref):
			return "", "", fmt.Errorf("%q cannot be published", pub.Ref)
		case listed[pub.Ref]:
			return "", "", fmt.Errorf("%s is listed twice", pub.Ref)
		case pub.New == "":
			return "", "", fmt.Errorf("%s cannot be deleted", pub.Ref)
		case !isObjectID(pub.New) || pub.Old != "" && !isObjectID(pub.Old):
			return "", "", fmt.Errorf("%s: malformed object ID", pub.Ref)
		}
		listed[pub.Ref] = true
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

// wellFormed applies what git check-ref-format refuses and relay.Publishable
// lets through. Git skips such a name in packed-refs without a word.
func wellFormed(ref string) bool {
	if strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".") {
		return false
	}
	return !slices.ContainsFunc(strings.Split(ref, "/"), func(part string) bool {
		return strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock")
	})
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

// fastForwards checks that no branch loses history; Dolt refs may be replaced.
// The upstream cannot check it: a lease lets a push rewrite.
func fastForwards(ctx context.Context, gitPath string, env []string, pubs []relay.Publication) error {
	var commits *history
	for _, pub := range pubs {
		if !strings.HasPrefix(pub.Ref, "refs/heads/") || pub.Old == "" {
			continue
		}
		uncheckable := fmt.Errorf("cannot check %s", pub.Ref)
		if commits == nil {
			opened, err := openHistory(ctx, gitPath, env)
			if err != nil {
				return uncheckable
			}
			defer opened.stop()
			commits = opened
		}
		switch reached, err := commits.reaches(pub.New, pub.Old); {
		case err != nil:
			return uncheckable
		case !reached:
			return fmt.Errorf("%s would rewrite history", pub.Ref)
		}
	}
	return nil
}

// readable fails unless git can read what each of pubs pushes. git push finds out
// too late: it fails as it does for an upstream it cannot reach.
func readable(ctx context.Context, gitPath string, env []string, pubs []relay.Publication) error {
	var ids strings.Builder
	for _, pub := range pubs {
		ids.WriteString(pub.New + "\n")
	}
	cmd := gitCommand(ctx, gitPath, env, "cat-file", "--batch-check")
	answers := &capped{max: maxStdout}
	cmd.Stdin, cmd.Stdout = strings.NewReader(ids.String()), answers
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("cannot read the pushed objects: %w", err)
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
	var final interface{ Refused() bool }
	if errors.As(err, &final) && final.Refused() {
		return refused(err.Error())
	}
	return relay.Outcome{Result: relay.Unreachable, Detail: err.Error()}
}

// upload is one vetted push on its way upstream.
type upload struct {
	gitPath string
	url     string
	env     []string
	token   string
	pubs    []relay.Publication
	views   []string // names of the directories that show git the pushed objects
}

// git runs git against the upstream, with the token on offer to github.com only.
func (u upload) git(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	config := []string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper="}
	if u.token != "" {
		config = append(config, "-c", credentialHelper)
	}
	return runGit(ctx, u.gitPath, u.env, append(config, args...)...)
}

// push returns an error, and no Outcome, if git push never ran.
func (u upload) push(ctx context.Context) (relay.Outcome, error) {
	args := []string{"push", "--porcelain", "--atomic", "--no-verify", "--no-follow-tags", "--no-recurse-submodules"}
	for _, pub := range u.pubs {
		args = append(args, "--force-with-lease="+pub.Ref+":"+pub.Old)
	}
	args = append(append(args, "--", u.url), refspecs...)
	stdout, stderr, err := u.git(ctx, args...)
	if err == nil {
		if ref, found := u.leftOut(stdout); found {
			return refused("git did not push " + ref), nil
		}
		return relay.Outcome{Result: relay.Accepted}, nil
	}
	var unrun notStarted
	if errors.As(err, &unrun) {
		return relay.Outcome{}, fmt.Errorf("git push did not start: %w", err)
	}
	why := u.detail(stderr, stdout, false)
	if ctx.Err() != nil {
		return unfinished(ctx, why), nil
	}
	result, settled := classify(stdout, u.pubs)
	if !settled {
		result = u.compare(ctx)
		// A listing cut short says nothing about the upstream.
		if ctx.Err() != nil {
			return unfinished(ctx, why), nil
		}
	}
	// The pusher is shown a refusal, so it holds only what the upstream said.
	if result == relay.Refused {
		why = u.detail(stderr, stdout, true)
	}
	if why == "" {
		why = err.Error()
	}
	return relay.Outcome{Result: result, Detail: why}, nil
}

// refReport reads a line of git push --porcelain about one of pubs.
func refReport(line string, pubs []relay.Publication) (flag, summary string, ok bool) {
	fields := strings.Split(line, "\t")
	if len(fields) != 3 {
		return "", "", false
	}
	_, ref, _ := strings.Cut(fields[1], ":")
	if !slices.ContainsFunc(pubs, func(p relay.Publication) bool { return p.Ref == ref }) {
		return "", "", false
	}
	return fields[0], fields[2], true
}

// leftOut names a publication that a successful push does not report. Git skips
// a ref it cannot read and succeeds with the others.
func (u upload) leftOut(report string) (ref string, found bool) {
	lines := strings.Split(report, "\n")
	for _, pub := range u.pubs {
		if !slices.ContainsFunc(lines, func(line string) bool {
			flag, _, ok := refReport(line, []relay.Publication{pub})
			return ok && flag != "!"
		}) {
			return pub.Ref, true
		}
	}
	return "", false
}

// classify reads what a failed push reported for each ref. settled is false when
// only the upstream's refs can tell what happened.
func classify(report string, pubs []relay.Publication) (result relay.Result, settled bool) {
	reported, stale := false, false
	for _, line := range strings.Split(report, "\n") {
		flag, summary, ok := refReport(line, pubs)
		if !ok {
			continue
		}
		reported = true
		// The upstream may have applied a push whose reply was lost.
		if strings.HasPrefix(summary, "[remote failure]") {
			return relay.Unreachable, true
		}
		stale = stale || flag == "!" && summary == "[rejected] (stale info)"
	}
	switch {
	case !reported:
		return relay.Unreachable, true
	case stale:
		return relay.Moved, true
	}
	return 0, false
}

// compare tells a ref that moved from a refusal by where the upstream's refs are
// now: a ref that moves after the upstream advertised it is rejected like any
// other failure.
func (u upload) compare(ctx context.Context) relay.Result {
	args := []string{"ls-remote", "--refs", "--", u.url}
	for _, pub := range u.pubs {
		args = append(args, pub.Ref)
	}
	stdout, _, err := u.git(ctx, args...)
	if err != nil {
		return relay.Refused
	}
	at := map[string]string{}
	for _, line := range strings.Split(stdout, "\n") {
		if object, ref, found := strings.Cut(line, "\t"); found {
			at[ref] = object
		}
	}
	result := relay.Accepted
	for _, pub := range u.pubs {
		switch at[pub.Ref] {
		case pub.New:
		case pub.Old:
			result = relay.Refused
		default:
			return relay.Moved
		}
	}
	return result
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
		_, _, ok := refReport(line, u.pubs)
		return ok
	})
	text := strings.Join(kept, "; ")
	if u.token != "" {
		text = strings.ReplaceAll(text, u.token, "***")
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
