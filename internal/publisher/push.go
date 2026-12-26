// Package publisher pushes what the git user publishes, as the only user that
// holds the GitHub write credential.
package publisher

import (
	"bytes"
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
)

// The shell reads the token from the environment when git runs the helper, so
// the token never appears in an argument list.
const credentialHelper = `credential.https://github.com.helper=!f() { if [ "$1" = get ]; then echo username=x-access-token; echo "password=$GIT_RELAY_TOKEN"; fi; }; f`

type pusher struct {
	root      string // git root: the session's paths lie inside it
	gitDir    string // the daemon's own empty bare repo
	token     Token
	protocols string        // value of GIT_RELAY_PROTOCOLS
	timeout   time.Duration // for the upstream push; 0 is 120 s
	extraEnv  []string      // added to git's environment; only tests set it
}

// initRepo makes dir an empty bare repository, whatever it held before.
func initRepo(ctx context.Context, dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	_, stderr, err := runGit(ctx, cleanEnv(dir), "init", "--bare", "--quiet", "--template=", dir)
	if err != nil {
		return fmt.Errorf("git init %s: %w: %s", dir, err, strings.TrimSpace(stderr))
	}
	return nil
}

// publish writes pubs upstream in one atomic push, each leased on its Old. The
// Detail of every result but Accepted says why, and never holds the token.
func (p pusher) publish(ctx context.Context, s Session, pubs []relay.Publication) relay.Outcome {
	env, err := p.vet(s, pubs)
	if err != nil {
		return refused(err.Error())
	}
	if err := fastForwards(ctx, env, pubs); err != nil {
		return refused(err.Error())
	}
	token, err := p.token(ctx, s.URL)
	if err != nil {
		return tokenFailure(err)
	}
	protocols := "https"
	if p.protocols == "https:file" {
		protocols = p.protocols
	}
	env = append(env, "GIT_ALLOW_PROTOCOL="+protocols, "GIT_RELAY_TOKEN="+token)
	u := upload{url: s.URL, env: append(env, p.extraEnv...), token: token, pubs: pubs}

	timeout := p.timeout
	if timeout == 0 {
		timeout = pushTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return u.push(ctx)
}

// vet refuses what must not reach the upstream, and returns the environment in
// which git reads the session's objects. It trusts nothing of s and pubs.
func (p pusher) vet(s Session, pubs []relay.Publication) ([]string, error) {
	if len(pubs) == 0 || len(pubs) > maxPublications {
		return nil, fmt.Errorf("a push publishes 1 to %d refs, not %d", maxPublications, len(pubs))
	}
	for _, pub := range pubs {
		switch {
		case !relay.Publishable(pub.Ref):
			return nil, fmt.Errorf("%q cannot be published", pub.Ref)
		case pub.New == "":
			return nil, fmt.Errorf("%s cannot be deleted", pub.Ref)
		case !isObjectID(pub.New) || pub.Old != "" && !isObjectID(pub.Old):
			return nil, fmt.Errorf("%s: malformed object ID", pub.Ref)
		}
	}
	repo, err := p.confine(s.Repo)
	if err != nil {
		return nil, err
	}
	objects, err := p.confine(filepath.Join(repo, "objects"))
	if err != nil {
		return nil, err
	}
	quarantine, err := p.confine(s.Quarantine)
	if err != nil {
		return nil, err
	}
	if err := p.checkURL(s.URL); err != nil {
		return nil, err
	}
	env := append(cleanEnv(p.gitDir),
		"GIT_DIR="+p.gitDir,
		"GIT_OBJECT_DIRECTORY="+quarantine,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+objects,
	)
	return env, nil
}

var objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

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
	// Git splits GIT_ALTERNATE_OBJECT_DIRECTORIES at colons.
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
func fastForwards(ctx context.Context, env []string, pubs []relay.Publication) error {
	var commits *history
	for _, pub := range pubs {
		if !strings.HasPrefix(pub.Ref, "refs/heads/") || pub.Old == "" {
			continue
		}
		uncheckable := fmt.Errorf("cannot check %s", pub.Ref)
		if commits == nil {
			opened, err := openHistory(ctx, env)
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

func refused(detail string) relay.Outcome {
	return relay.Outcome{Result: relay.Refused, Detail: detail}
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
	url   string
	env   []string
	token string
	pubs  []relay.Publication
}

// git runs git against the upstream, with the token on offer to github.com only.
func (u upload) git(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	config := []string{"-c", "core.hooksPath=/dev/null", "-c", "credential.helper="}
	if u.token != "" {
		config = append(config, "-c", credentialHelper)
	}
	return runGit(ctx, u.env, append(config, args...)...)
}

func (u upload) push(ctx context.Context) relay.Outcome {
	args := []string{"push", "--porcelain", "--atomic", "--no-verify", "--no-follow-tags", "--no-recurse-submodules"}
	for _, pub := range u.pubs {
		args = append(args, "--force-with-lease="+pub.Ref+":"+pub.Old)
	}
	args = append(args, "--", u.url)
	for _, pub := range u.pubs {
		args = append(args, pub.New+":"+pub.Ref)
	}
	stdout, stderr, err := u.git(ctx, args...)
	if err == nil {
		return relay.Outcome{Result: relay.Accepted}
	}
	why := u.detail(stderr, stdout)
	if ctx.Err() != nil {
		why = strings.TrimSuffix("the push did not finish: "+ctx.Err().Error()+"; "+why, "; ")
		return relay.Outcome{Result: relay.Unreachable, Detail: why}
	}
	result, settled := classify(stdout, u.pubs)
	if !settled {
		result = u.compare(ctx)
	}
	if why == "" {
		why = err.Error()
	}
	return relay.Outcome{Result: result, Detail: why}
}

// classify reads what a failed push reported for each ref. settled is false when
// only the upstream's refs can tell what happened.
func classify(report string, pubs []relay.Publication) (result relay.Result, settled bool) {
	reported, stale := false, false
	for _, line := range strings.Split(report, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			continue
		}
		_, ref, _ := strings.Cut(fields[1], ":")
		if !slices.ContainsFunc(pubs, func(p relay.Publication) bool { return p.Ref == ref }) {
			continue
		}
		reported = true
		// The upstream may have applied a push whose reply was lost.
		if strings.HasPrefix(fields[2], "[remote failure]") {
			return relay.Unreachable, true
		}
		stale = stale || fields[0] == "!" && fields[2] == "[rejected] (stale info)"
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

// detail is what git said, on one line and without the token.
func (u upload) detail(stderr, stdout string) string {
	var kept []string
	for _, line := range strings.Split(stderr+"\n"+stdout, "\n") {
		line = strings.TrimSpace(strings.ReplaceAll(line, "\t", " "))
		if line == "" || line == "Done" || strings.HasPrefix(line, "To ") || strings.HasPrefix(line, "hint:") {
			continue
		}
		kept = append(kept, line)
	}
	text := strings.Join(kept, "; ")
	if u.token != "" {
		text = strings.ReplaceAll(text, u.token, "***")
	}
	return text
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
func gitCommand(ctx context.Context, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = pipeWait
	return cmd
}

// runGit runs git to its end.
func runGit(ctx context.Context, env []string, args ...string) (stdout, stderr string, err error) {
	cmd := gitCommand(ctx, env, args...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err = cmd.Run()
	// Git itself succeeded; only something it left behind kept a pipe open.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return out.String(), errs.String(), err
}
