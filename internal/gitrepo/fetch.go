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

	"github.com/lmarqs/git-relay/internal/relay"
)

// LogIn returns the login that reads url, one without a token to fetch
// anonymously. It gives up when ctx ends, which counts against the fetch's
// time. An error that matches relay.ErrUnreachable says the upstream could not
// be reached, and is remembered as an outage. A read tells no other kind apart,
// unlike a push (see publisher.LogIn): any other error fails this fetch and
// leaves no mark.
type LogIn func(ctx context.Context, url string) (relay.Login, error)

// The upstream's refs, kept apart from those that clients see.
const (
	relayPrefix       = relay.MirrorPrefix
	relayBranchPrefix = relayPrefix + "heads/"
	relayHeadRef      = relayPrefix + "HEAD"
)

const (
	outageFile   = "relay-outage"
	outageMemory = 30 * time.Second
	// How long putting back the refs a failed fetch left dropped may take.
	restoreTimeout = 5 * time.Second

	tokenVariable = "GIT_RELAY_TOKEN"
	// The helper reads the token from the environment, which keeps it out of the arguments.
	credentialHelper = `!f() { test "$1" = get || return 0; ` +
		`printf 'password=%s\n' "$` + tokenVariable + `"; }; f`
)

// Mirror returns the repository as a relay.Mirror that reads its upstream with
// logIn's logins.
func (r *Repo) Mirror(logIn LogIn) relay.Mirror { return mirror{Repo: r, logIn: logIn} }

type mirror struct {
	*Repo
	logIn LogIn
}

// Fetch reads the upstream in the time a fetch may take, every step counted but
// putting back the dropped refs, which has a limit of its own.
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
		var lost unrestored
		if errors.As(err, &lost) {
			return relay.Snapshot{}, errors.Join(context.Canceled, lost)
		}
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
		if unreached, err := m.download(ctx, upstream); err != nil {
			return s, unreached, err
		}
		if err := os.Remove(m.outagePath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return s, false, err
		}
	}
	s, err = m.Snapshot(ctx)
	return s, false, err
}

// loginFor asks for a login only where Git would offer it: a login is for https,
// and a URL with a user has its own.
func loginFor(ctx context.Context, upstream string, logIn LogIn) (relay.Login, error) {
	parsed, err := url.Parse(upstream)
	// What does not parse as a URL is a path or an scp-like address.
	if err != nil || parsed.Scheme != "https" || parsed.User != nil {
		return relay.Login{}, nil
	}
	return logIn(ctx, upstream)
}

// download brings the upstream into refs/relay. unreached reports a failure that
// says the upstream could not be reached.
func (m mirror) download(ctx context.Context, upstream string) (unreached bool, err error) {
	login, err := loginFor(ctx, upstream, m.logIn)
	if err != nil {
		// Without a login the upstream is out of reach, but only its source knows
		// whether that is an outage.
		return errors.Is(err, relay.ErrUnreachable), fmt.Errorf("%w: %w", relay.ErrUnreachable, err)
	}
	listing, err := m.authenticated(ctx, login, "ls-remote", "--symref", upstream).run()
	if err != nil {
		return true, unreachable(login.Token, err)
	}
	listed, defaultBranch := parseListing(listing)
	dropped, err := m.dropStale(ctx, listed)
	if err != nil {
		return false, err
	}
	args := []string{
		"fetch", "--quiet", "--atomic", "--prune", "--no-tags", "--no-write-fetch-head", upstream,
		refspec("heads"), refspec("tags"), refspec("dolt"),
	}
	if _, err := m.authenticated(ctx, login, args...).run(); err != nil {
		failure := unreachable(login.Token, err)
		if err := m.restore(ctx, dropped); err != nil {
			// Not wrapped: what failed is the fetch, and errors.Is must find only that.
			failure = errors.Join(failure, unrestored{fmt.Errorf("restore the dropped refs: %v", err)})
		}
		return true, failure
	}
	return false, m.keepDefaultBranch(ctx, defaultBranch)
}

// unrestored says that the dropped refs could not be put back.
type unrestored struct{ error }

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

// dropStale deletes the refs the upstream no longer has, and every symbolic one,
// which the fetch would leave as it is. The fetch's own pruning comes too late: in
// one transaction Git cannot delete foo and create foo/bar. It returns what each
// deleted ref that was not symbolic held, for restore.
func (m mirror) dropStale(ctx context.Context, listed map[string]bool) (dropped map[string]string, err error) {
	held, err := m.heldRefs(ctx)
	if err != nil {
		return nil, err
	}
	dropped = map[string]string{}
	var deletions strings.Builder
	for ref, held := range held {
		source := "refs/" + strings.TrimPrefix(ref, relayPrefix)
		if held.symbolic || !listed[source] {
			fmt.Fprintf(&deletions, "delete %s\n", ref)
			if !held.symbolic {
				dropped[ref] = held.object
			}
		}
	}
	if err := m.updateRefs(ctx, deletions.String()); err != nil {
		return nil, err
	}
	return dropped, nil
}

// restore creates again the refs that dropStale deleted. ctx has usually ended
// with the fetch, so it does not limit this.
func (m mirror) restore(ctx context.Context, dropped map[string]string) error {
	// A process killed before this leaves them dropped until the next refresh.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTimeout)
	defer cancel()
	var creations strings.Builder
	for ref, object := range dropped {
		fmt.Fprintf(&creations, "create %s %s\n", ref, object)
	}
	return m.updateRefs(ctx, creations.String())
}

// authenticated prepares a Git call that may show the upstream login, and no
// other credential.
func (r *Repo) authenticated(ctx context.Context, login relay.Login, args ...string) *gitCommand {
	// The empty value drops every helper configured so far.
	settings := []string{"-c", "credential.helper="}
	if login.Token != "" {
		at := "credential.https://" + login.Host
		settings = append(settings, "-c", at+".username="+login.User, "-c", at+".helper="+credentialHelper)
	}
	call := r.command(ctx, append(settings, args...)...)
	if login.Token != "" {
		call.cmd.Env = append(call.cmd.Env, tokenVariable+"="+login.Token)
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
