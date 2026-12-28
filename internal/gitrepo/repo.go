// Package gitrepo connects git-relay to one bare repository through system git.
package gitrepo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
)

// ErrNotFound says that no repository has the name asked for.
var ErrNotFound = errors.New("no such repository")

const (
	branchPrefix = "refs/heads/"

	DefaultFetchTimeout = 30 * time.Second
)

var (
	ownerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	repoName  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// Repo is one bare repository.
type Repo struct {
	dir                    string
	branchPrefix           string // of the upstream's branches that were pushed here; "" for none
	fetchTimeout, lockWait time.Duration
	gitPath                string // "" is git from PATH; only tests set it
	// context.WithTimeout; only tests replace it, to start the clock later.
	withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

func repoAt(dir string) *Repo {
	return &Repo{
		dir: dir, branchPrefix: relay.DefaultBranchPrefix,
		fetchTimeout: DefaultFetchTimeout, lockWait: defaultLockWait, withTimeout: context.WithTimeout,
	}
}

// Find returns the repository <root>/OWNER/REPO.git that name, OWNER/REPO,
// stands for: a name ending in .git is that of another repository. GitHub's names
// ignore case, so it does too.
func Find(root, name string) (*Repo, error) {
	owner, repo, _ := strings.Cut(name, "/")
	if !named(owner, repo) {
		return nil, ErrNotFound
	}
	for _, ownerDir := range subdirectories(root, owner) {
		if dirs := subdirectories(ownerDir, repo+".git"); len(dirs) > 0 {
			return repoAt(dirs[0]), nil
		}
	}
	return nil, ErrNotFound
}

func named(owner, repo string) bool {
	return ownerName.MatchString(owner) && repoName.MatchString(repo) && !strings.Contains(owner+"/"+repo, "..")
}

// Open returns the repository at dir, for a hook that Git started there. Its
// Path is absolute, with every symbolic link resolved.
func Open(dir string) (*Repo, error) {
	if !filepath.IsAbs(dir) {
		working, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		// Not filepath.Join, which drops "a/.." even when a is a link.
		dir = working + string(filepath.Separator) + dir
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	r := repoAt(resolved)
	if _, err := r.git(context.Background(), "rev-parse", "--git-dir"); err != nil {
		return nil, fmt.Errorf("open %s: %w", resolved, err)
	}
	return r, nil
}

// List returns the repositories <root>/OWNER/REPO.git, each directory once
// whatever symbolic links reach it.
func List(root string) ([]*Repo, error) {
	owners, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var repos []*Repo
	var listed []os.FileInfo
	for _, owner := range owners {
		ownerDir := filepath.Join(root, owner.Name())
		// An entry that is no readable directory holds no repository, as for Find.
		entries, _ := os.ReadDir(ownerDir)
		for _, entry := range entries {
			name, bare := strings.CutSuffix(entry.Name(), ".git")
			if !bare || !named(owner.Name(), name) {
				continue
			}
			dir := filepath.Join(ownerDir, entry.Name())
			info, err := os.Stat(dir)
			if err != nil || !info.IsDir() {
				continue
			}
			if slices.ContainsFunc(listed, func(other os.FileInfo) bool { return os.SameFile(other, info) }) {
				continue
			}
			listed = append(listed, info)
			repos = append(repos, repoAt(dir))
		}
	}
	return repos, nil
}

// Path is the bare repository's directory.
func (r *Repo) Path() string { return r.dir }

// LimitFetch sets how long a fetch may take; 0 keeps 30 s.
func (r *Repo) LimitFetch(d time.Duration) {
	if d > 0 {
		r.fetchTimeout = d
	}
}

// SetBranchPrefix sets which of the upstream's branches are shown without it, as
// the ones pushed here: those below prefix, or none when it is "".
func (r *Repo) SetBranchPrefix(prefix string) { r.branchPrefix = prefix }

// Snapshot returns what the last fetch saw, without contacting the upstream. A
// fetch that failed after listing the upstream may already have dropped the refs
// the upstream no longer lists.
func (r *Repo) Snapshot(ctx context.Context) (relay.Snapshot, error) {
	url, err := r.upstreamURL(ctx)
	if err != nil {
		return relay.Snapshot{}, err
	}
	head, err := r.symrefBranch(ctx, "HEAD", branchPrefix)
	if err != nil {
		return relay.Snapshot{}, err
	}
	s := relay.Snapshot{Upstream: url, Head: head, BranchPrefix: r.branchPrefix}
	if url == "" {
		s.LocalHead, err = r.held(ctx, branchPrefix+head)
		return s, err
	}

	upstreamHead, err := r.symrefBranch(ctx, relayHeadRef, relayBranchPrefix)
	if err != nil {
		return relay.Snapshot{}, err
	}
	if upstreamHead != "" {
		s.Head = upstreamHead
	}
	held, err := r.heldRefs(ctx)
	if err != nil {
		return relay.Snapshot{}, err
	}
	s.Heads, s.Agents, s.Tags, s.Dolt = map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	byNamespace := map[string]map[string]string{"heads": s.Heads, "tags": s.Tags, "dolt": s.Dolt}
	for ref, held := range held {
		object := held.object
		namespace, name, _ := strings.Cut(strings.TrimPrefix(ref, relayPrefix), "/")
		if agent, below := r.belowPrefix(name); namespace == "heads" && below {
			s.Agents[agent] = object
			continue
		}
		byNamespace[namespace][name] = object
	}
	return s, nil
}

// held returns what ref holds, "" when there is no such ref.
func (r *Repo) held(ctx context.Context, ref string) (string, error) {
	refs, err := r.refs(ctx, ref)
	return refs[ref].object, err
}

// belowPrefix returns what the branch name is shown as when it is one below the
// prefix. One that would be left with no name Git takes, as "bot-" and "bot-.x"
// would under the prefix "bot-", is not.
func (r *Repo) belowPrefix(name string) (shown string, below bool) {
	shown, below = strings.CutPrefix(name, r.branchPrefix)
	return shown, below && r.branchPrefix != "" && shown != "" && !strings.ContainsAny(shown[:1], "./")
}

// Installed maps every branch, tag and Dolt ref to what it holds.
func (r *Repo) Installed(ctx context.Context) (map[string]string, error) {
	held, err := r.refs(ctx, "refs/heads", "refs/tags", "refs/dolt")
	if err != nil {
		return nil, err
	}
	installed := map[string]string{}
	for ref, value := range held {
		installed[ref] = value.object
	}
	return installed, nil
}

// Install makes the refs that relay.Managed accepts equal v.Refs, points HEAD at
// the branch v.Head when v.Refs has it, and records when it did.
func (r *Repo) Install(ctx context.Context, v relay.View) error {
	if err := r.install(ctx, v); err != nil {
		return err
	}
	return os.WriteFile(r.refreshedPath(), []byte(time.Now().Format(time.RFC3339Nano)), 0o644)
}

// RefreshedAt is when Install last succeeded, if it ever did.
func (r *Repo) RefreshedAt() (time.Time, bool) {
	content, err := os.ReadFile(r.refreshedPath())
	if err != nil {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, string(content))
	return at, err == nil
}

func (r *Repo) refreshedPath() string { return filepath.Join(r.dir, "relay-refreshed") }

func (r *Repo) install(ctx context.Context, v relay.View) error {
	current, err := r.refs(ctx, "refs/heads", "refs/tags", "refs/dolt")
	if err != nil {
		return err
	}
	if err := r.makeRefs(ctx, current, v.Refs); err != nil {
		return err
	}
	// The view may lack the upstream's default branch, as when it shows agents/fix
	// as fix: HEAD then stays, rather than name a branch that is not there.
	if _, shown := v.Refs[branchPrefix+v.Head]; !shown {
		return nil
	}
	_, err = r.git(ctx, "symbolic-ref", "HEAD", branchPrefix+v.Head)
	return err
}

// Compare says of every branch, tag and Dolt ref that the repository or v has
// whether Install would leave it as it is. The caller holds the repository's lock.
func (r *Repo) Compare(ctx context.Context, v relay.View) (map[string]bool, error) {
	current, err := r.refs(ctx, "refs/heads", "refs/tags", "refs/dolt")
	if err != nil {
		return nil, err
	}
	same := map[string]bool{}
	for ref := range v.Refs {
		same[ref] = false
	}
	for ref, held := range current {
		object, shown := v.Refs[ref]
		same[ref] = shown && held.object == object && !held.symbolic
	}
	return same, nil
}

// makeRefs makes the refs of current that relay.Managed accepts equal want,
// deleting those want lacks and leaving the others alone.
func (r *Repo) makeRefs(ctx context.Context, current map[string]refValue, want map[string]string) error {
	var deletions, updates strings.Builder
	for ref, held := range current {
		if _, kept := want[ref]; !kept && relay.Managed(ref) {
			fmt.Fprintf(&deletions, "delete %s %s\n", ref, held.object)
		}
	}
	for ref, object := range want {
		// A symbolic ref differs from what is wanted whatever it resolves to.
		if held := current[ref]; held.object != object || held.symbolic {
			fmt.Fprintf(&updates, "update %s %s\n", ref, object)
		}
	}
	// Apart, because Git cannot delete foo and create foo/bar in one transaction.
	if err := r.updateRefs(ctx, deletions.String()); err != nil {
		return err
	}
	return r.updateRefs(ctx, updates.String())
}

// upstreamURL returns "" for a repository that has no upstream.
func (r *Repo) upstreamURL(ctx context.Context) (string, error) {
	out, err := r.git(ctx, "config", "--get", "remote.github.url")
	if saidNo(err) {
		return "", nil
	}
	return strings.TrimSuffix(out, "\n"), err
}

// symrefBranch returns the branch under prefix that the symbolic ref names, or ""
// when it names none.
func (r *Repo) symrefBranch(ctx context.Context, symref, prefix string) (string, error) {
	out, err := r.git(ctx, "symbolic-ref", "--quiet", symref)
	if saidNo(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	branch, found := strings.CutPrefix(strings.TrimSuffix(out, "\n"), prefix)
	if !found {
		return "", nil
	}
	return branch, nil
}

// refValue is what a ref holds. A symbolic ref names another ref, and object is
// that one's.
type refValue struct {
	object   string
	symbolic bool
}

// refs maps each ref under the prefixes to what it holds. Git lists no symbolic
// ref whose target is gone.
func (r *Repo) refs(ctx context.Context, prefixes ...string) (map[string]refValue, error) {
	format := "--format=%(refname) %(objectname) %(symref)"
	out, err := r.git(ctx, append([]string{"for-each-ref", format}, prefixes...)...)
	if err != nil {
		return nil, err
	}
	refs := map[string]refValue{}
	for _, line := range strings.Split(out, "\n") {
		// Split on the format's own spaces: a name holds none, but may hold what
		// Unicode counts as one. The third field is empty unless the ref is symbolic.
		if fields := strings.Split(line, " "); len(fields) == 3 {
			refs[fields[0]] = refValue{object: fields[1], symbolic: fields[2] != ""}
		}
	}
	return refs, nil
}

// updateRefs applies update-ref's instructions in one transaction. A symbolic ref
// is replaced or deleted itself: following it would change its target, which may
// be a ref that has to be kept.
func (r *Repo) updateRefs(ctx context.Context, instructions string) error {
	if instructions == "" {
		return nil
	}
	call := r.command(ctx, "update-ref", "--no-deref", "--stdin")
	call.cmd.Stdin = strings.NewReader(instructions)
	_, err := call.run()
	return err
}

// subdirectories returns the directories in dir, symlinked ones included, that
// are called name in any case, the one spelled exactly so first.
func subdirectories(dir, name string) []string {
	// An unreadable directory holds no repository that could be served.
	entries, _ := os.ReadDir(dir)
	var found []string
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), name) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			continue
		}
		if entry.Name() == name {
			found = append([]string{path}, found...)
		} else {
			found = append(found, path)
		}
	}
	return found
}
