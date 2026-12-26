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

// Token returns the token that reads url, or "" to fetch anonymously.
type Token func(ctx context.Context, url string) (string, error)

// The upstream's refs are kept in upstreamPrefix<namespace>/<short name>.
const (
	upstreamPrefix       = "refs/upstream/"
	upstreamBranchPrefix = upstreamPrefix + "heads/"
	upstreamHeadRef      = upstreamPrefix + "HEAD"
)

// upstreamSources maps each namespace to where the upstream keeps its refs.
var upstreamSources = map[string]string{
	"heads":  branchPrefix,
	"agents": branchPrefix + "agents/",
	"tags":   tagPatternPrefix,
	"dolt":   doltPatternPrefix,
}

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

func (m mirror) Fetch(ctx context.Context) (relay.Snapshot, error) {
	if m.recentOutage() {
		return relay.Snapshot{}, fmt.Errorf("%w: it failed less than %v ago", relay.ErrUnreachable, outageMemory)
	}
	upstream, err := m.upstreamURL(ctx)
	if err != nil {
		return relay.Snapshot{}, err
	}
	if upstream == "" {
		return m.Snapshot(ctx)
	}
	token, err := m.tokenFor(ctx, upstream)
	if err != nil {
		return relay.Snapshot{}, fmt.Errorf("%w: %w", relay.ErrUnreachable, err)
	}
	if err := m.bringIn(ctx, upstream, token); err != nil {
		return relay.Snapshot{}, err
	}
	if err := os.Remove(m.outagePath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return relay.Snapshot{}, err
	}
	return m.Snapshot(ctx)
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

// bringIn makes refs/upstream match the upstream, in the time a fetch may take.
func (m mirror) bringIn(caller context.Context, upstream, token string) error {
	policy, err := m.doltPolicy(caller)
	if err != nil {
		return err
	}
	dolt := len(policy) > 0
	ctx, cancel := context.WithTimeout(caller, m.fetchTimeout)
	defer cancel()

	listing, err := m.authenticated(ctx, token, "ls-remote", "--symref", upstream).run()
	if err != nil {
		return m.unreachable(caller, token, err)
	}
	listed, defaultBranch := parseListing(listing)
	if err := m.dropStale(ctx, listed, dolt); err != nil {
		return err
	}
	args := []string{
		"fetch", "--quiet", "--atomic", "--prune", "--no-tags", "--no-write-fetch-head", upstream,
		refspec("heads"), refspec("agents"), refspec("tags"),
	}
	if dolt {
		args = append(args, refspec("dolt"))
	}
	if _, err := m.authenticated(ctx, token, args...).run(); err != nil {
		return m.unreachable(caller, token, err)
	}
	if defaultBranch == "" {
		return nil
	}
	_, err = m.git(ctx, "symbolic-ref", upstreamHeadRef, upstreamBranchPrefix+defaultBranch)
	return err
}

func refspec(namespace string) string {
	return "+" + upstreamSources[namespace] + "*:" + upstreamPrefix + namespace + "/*"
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

type upstreamRef struct{ ref, namespace, name, object string }

func (r *Repo) upstreamRefs(ctx context.Context) ([]upstreamRef, error) {
	var prefixes []string
	for namespace := range upstreamSources {
		prefixes = append(prefixes, upstreamPrefix+namespace)
	}
	refs, err := r.refs(ctx, prefixes...)
	if err != nil {
		return nil, err
	}
	var held []upstreamRef
	for ref, object := range refs {
		namespace, name, _ := strings.Cut(strings.TrimPrefix(ref, upstreamPrefix), "/")
		held = append(held, upstreamRef{ref: ref, namespace: namespace, name: name, object: object})
	}
	return held, nil
}

// dropStale deletes the refs the upstream no longer has, and every Dolt one when
// none is opted in. The fetch's own pruning comes too late: in one transaction Git
// cannot delete foo and create foo/bar.
func (m mirror) dropStale(ctx context.Context, listed map[string]bool, dolt bool) error {
	held, err := m.upstreamRefs(ctx)
	if err != nil {
		return err
	}
	var deletions strings.Builder
	for _, ref := range held {
		if !listed[upstreamSources[ref.namespace]+ref.name] || ref.namespace == "dolt" && !dolt {
			fmt.Fprintf(&deletions, "delete %s\n", ref.ref)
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

// unreachable reports a failure to talk to the upstream and remembers the outage,
// unless it was the caller who gave up.
func (m mirror) unreachable(caller context.Context, token string, failure error) error {
	if ended := caller.Err(); ended != nil {
		return ended
	}
	message := failure.Error()
	if token != "" {
		message = strings.ReplaceAll(message, token, "***")
	}
	// The failure is not wrapped: it holds the message as Git printed it.
	return errors.Join(fmt.Errorf("%w: %s", relay.ErrUnreachable, message), m.MarkOutage(time.Now()))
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
