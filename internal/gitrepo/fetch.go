package gitrepo

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lmarqs/worker/internal/relay"
)

// Token returns the token that reads url, or "" to fetch anonymously. It gives up
// when ctx ends, which counts against the fetch's time. An error that matches
// relay.ErrUnreachable says the upstream could not be reached, and is remembered
// as an outage. A read tells no other kind apart, unlike a push (see
// publisher.Token): any other error fails this fetch and leaves no mark.
type Token func(ctx context.Context, url string) (string, error)

// The upstream's refs/<name> is kept as relayPrefix<name>, apart from what the
// Bash server records about the upstream, which it must find as it left it.
const (
	relayPrefix       = relay.MirrorPrefix
	relayBranchPrefix = relayPrefix + "heads/"
	relayHeadRef      = relayPrefix + "HEAD"
)

const (
	outageFile   = "relay-outage"
	outageMemory = 30 * time.Second

	tokenVariable = "GIT_RELAY_TOKEN"
	// The helper reads the token from the environment, which keeps it out of the arguments.
	credentialHelper = `!f() { test "$1" = get || return 0; ` +
		`printf 'username=x-access-token\npassword=%s\n' "$` + tokenVariable + `"; }; f`
)

// Mirror returns the repository as a relay.Mirror that reads its upstream with t's tokens.
func (r *Repo) Mirror(t Token) relay.Mirror { return mirror{Repo: r, token: t} }

type mirror struct {
	*Repo
	token Token
}

// Fetch reads the upstream in the time a fetch may take, every step counted.
func (m mirror) Fetch(caller context.Context) (relay.Snapshot, error) {
	if m.recentOutage() {
		return relay.Snapshot{}, fmt.Errorf("%w: it failed less than %v ago", relay.ErrUnreachable, outageMemory)
	}
	limit, cancel := m.withTimeout(caller, m.fetchTimeout)
	defer cancel()

	s, unreached, err := m.read(limit)
	switch {
	case err == nil:
		return s, nil
	case cancelled(caller):
		return relay.Snapshot{}, context.Canceled
	case limit.Err() != nil:
		// The upstream was not read in time, whatever step the time ran out in.
		if !errors.Is(err, relay.ErrUnreachable) {
			err = fmt.Errorf("%w: %w", relay.ErrUnreachable, err)
		}
	case !unreached:
		return relay.Snapshot{}, err
	}
	return relay.Snapshot{}, errors.Join(err, m.MarkOutage(time.Now()))
}

// read brings the upstream in and returns what it has. unreached reports a
// failure that says the upstream could not be reached.
func (m mirror) read(ctx context.Context) (s relay.Snapshot, unreached bool, err error) {
	upstream, err := m.upstreamURL(ctx)
	if err != nil {
		return s, false, err
	}
	if upstream != "" {
		policy, err := m.doltPolicy(ctx)
		if err != nil {
			return s, false, err
		}
		if unreached, err := m.download(ctx, upstream, len(policy) > 0); err != nil {
			return s, unreached, err
		}
		if err := os.Remove(m.outagePath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return s, false, err
		}
	}
	s, err = m.Snapshot(ctx)
	return s, false, err
}

// tokenFor asks for a token only where the credential helper would send it.
func (m mirror) tokenFor(ctx context.Context, upstream string) (string, error) {
	parsed, err := url.Parse(upstream)
	// What does not parse as a URL is a path or an scp-like address, which takes no token.
	if err != nil || parsed.Scheme != "https" || !strings.EqualFold(parsed.Host, "github.com") {
		return "", nil
	}
	return m.token(ctx, upstream)
}

// download brings the upstream into refs/relay. unreached reports a failure that
// says the upstream could not be reached.
func (m mirror) download(ctx context.Context, upstream string, dolt bool) (unreached bool, err error) {
	token, err := m.tokenFor(ctx, upstream)
	if err != nil {
		// Without a token the upstream is out of reach, but only its source knows
		// whether that is an outage.
		return errors.Is(err, relay.ErrUnreachable), fmt.Errorf("%w: %w", relay.ErrUnreachable, err)
	}
	listing, err := m.authenticated(ctx, token, "ls-remote", "--symref", upstream).run()
	if err != nil {
		return true, unreachable(token, err)
	}
	listed, defaultBranch := parseListing(listing)
	if err := m.dropStale(ctx, listed, dolt); err != nil {
		return false, err
	}
	args := []string{
		"fetch", "--quiet", "--atomic", "--prune", "--no-tags", "--no-write-fetch-head", upstream,
		refspec("heads"), refspec("tags"),
	}
	if dolt {
		args = append(args, refspec("dolt"))
	}
	if _, err := m.authenticated(ctx, token, args...).run(); err != nil {
		return true, unreachable(token, err)
	}
	return false, m.keepDefaultBranch(ctx, defaultBranch)
}

// keepDefaultBranch records the branch the upstream names as its default, and
// forgets the one kept when it names none.
func (m mirror) keepDefaultBranch(ctx context.Context, branch string) error {
	if branch == "" {
		_, err := m.git(ctx, "update-ref", "--no-deref", "-d", relayHeadRef)
		return err
	}
	_, err := m.git(ctx, "symbolic-ref", relayHeadRef, relayBranchPrefix+branch)
	return err
}

func refspec(namespace string) string {
	return "+refs/" + namespace + "/*:" + relayPrefix + namespace + "/*"
}

// parseListing reads what ls-remote --symref printed: the refs the upstream has
// and its default branch, "" when it names none.
func parseListing(listing string) (listed map[string]bool, defaultBranch string) {
	listed = map[string]bool{}
	for _, line := range strings.Split(listing, "\n") {
		value, ref, _ := strings.Cut(line, "\t")
		target, symbolic := strings.CutPrefix(value, "ref: ")
		if !symbolic {
			listed[ref] = true
		} else if branch, found := strings.CutPrefix(target, branchPrefix); found && ref == "HEAD" {
			defaultBranch = branch
		}
	}
	return listed, defaultBranch
}

// heldRefs maps each ref kept of the upstream to what it holds.
func (r *Repo) heldRefs(ctx context.Context) (map[string]refValue, error) {
	return r.refs(ctx, relayPrefix+"heads", relayPrefix+"tags", relayPrefix+"dolt")
}

// dropStale deletes the refs the upstream no longer has, every Dolt one when none
// is opted in, and every symbolic one, which the fetch would leave as it is. The
// fetch's own pruning comes too late: in one transaction Git cannot delete foo and
// create foo/bar.
func (m mirror) dropStale(ctx context.Context, listed map[string]bool, dolt bool) error {
	held, err := m.heldRefs(ctx)
	if err != nil {
		return err
	}
	var deletions strings.Builder
	for ref, held := range held {
		source := "refs/" + strings.TrimPrefix(ref, relayPrefix)
		if held.symbolic || !listed[source] || !dolt && strings.HasPrefix(source, doltPatternPrefix) {
			fmt.Fprintf(&deletions, "delete %s\n", ref)
		}
	}
	return m.updateRefs(ctx, deletions.String())
}

// authenticated prepares a Git call that may show the upstream token, and no
// other credential.
func (r *Repo) authenticated(ctx context.Context, token string, args ...string) *gitCommand {
	// The empty value drops every helper configured so far.
	settings := []string{"-c", "credential.helper="}
	if token != "" {
		settings = append(settings, "-c", "credential.https://github.com.helper="+credentialHelper)
	}
	call := r.command(ctx, append(settings, args...)...)
	if token != "" {
		call.cmd.Env = append(call.cmd.Env, tokenVariable+"="+token)
	}
	return call
}

// cancelled reports that the caller gave up. A deadline of the caller's that ran
// out is a limit on the fetch, like its own.
func cancelled(caller context.Context) bool { return errors.Is(caller.Err(), context.Canceled) }

// unreachable reports a failure to talk to the upstream.
func unreachable(token string, failure error) error {
	message := failure.Error()
	if token != "" {
		message = strings.ReplaceAll(message, token, "***")
	}
	// The failure is not wrapped: it holds the message as Git printed it.
	return fmt.Errorf("%w: %s", relay.ErrUnreachable, message)
}

// MarkOutage records that the upstream could not be reached at now, so that Fetch
// does not try it again for a while.
func (r *Repo) MarkOutage(now time.Time) error {
	return os.WriteFile(r.outagePath(), []byte(now.Format(time.RFC3339Nano)), 0o644)
}

func (r *Repo) recentOutage() bool {
	content, err := os.ReadFile(r.outagePath())
	if err != nil {
		return false
	}
	// A mark that cannot be read costs one more attempt, which rewrites it.
	marked, err := time.Parse(time.RFC3339Nano, string(content))
	if err != nil {
		return false
	}
	// A clock set back leaves the mark in the future, where it would never age.
	age := time.Since(marked)
	return age < outageMemory && age > -outageMemory
}

func (r *Repo) outagePath() string { return filepath.Join(r.dir, outageFile) }
