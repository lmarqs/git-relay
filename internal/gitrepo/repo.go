// Package gitrepo connects git-relay to one bare repository through system git.
package gitrepo

import (
	"context"
	"errors"
	"fmt"
	"maps"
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

// ErrLinked says that the name asked for leads through a symbolic link below the
// root, at the repository or its owner.
var ErrLinked = errors.New("the repository or its owner's directory is a symbolic link, which git-relay does not serve")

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
	fetchTimeout, lockWait time.Duration
	gitPath                string // "" is git from PATH; only tests set it
	// context.WithTimeout; only tests replace it, to start the clock later.
	withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)
}

func repoAt(dir string) *Repo {
	return &Repo{
		dir: dir, fetchTimeout: DefaultFetchTimeout, lockWait: defaultLockWait, withTimeout: context.WithTimeout,
	}
}

// Find returns the repository <root>/OWNER/REPO.git that name, OWNER/REPO,
// stands for: a name ending in .git is that of another repository. GitHub's names
// ignore case, so it does too. It follows no symbolic link below root: a name that
// spells one exactly, or that nothing else fits, is ErrLinked. A linked owner does
// not count beside a real one that name spells exactly.
func Find(root, name string) (*Repo, error) {
	owner, repo, _ := strings.Cut(name, "/")
	if !named(owner, repo) {
		return nil, ErrNotFound
	}
	missing, ownerIsReal := ErrNotFound, false
	for _, ownerEntry := range entriesNamed(root, owner) {
		exactOwner := ownerEntry.Name() == owner
		if isLink(ownerEntry) {
			if exactOwner {
				return nil, ErrLinked
			}
			if !ownerIsReal {
				missing = ErrLinked
			}
			continue
		}
		ownerIsReal = ownerIsReal || exactOwner
		ownerDir := filepath.Join(root, ownerEntry.Name())
		for _, entry := range entriesNamed(ownerDir, repo+".git") {
			if !isLink(entry) {
				return repoAt(filepath.Join(ownerDir, entry.Name())), nil
			}
			if exactOwner && entry.Name() == repo+".git" {
				return nil, ErrLinked
			}
			// Whatever its case, it is the entry this name stands for. As if there were
			// none, a new repository would be added beside it and hide what it leads to.
			missing = ErrLinked
		}
	}
	return nil, missing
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

// List returns the repositories <root>/OWNER/REPO.git that Find would, and so
// follows no symbolic link below root.
func List(root string) ([]*Repo, error) {
	owners, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var repos []*Repo
	for _, owner := range owners {
		if !owner.IsDir() {
			continue
		}
		ownerDir := filepath.Join(root, owner.Name())
		// An unreadable directory holds no repository, as for Find.
		entries, _ := os.ReadDir(ownerDir)
		for _, entry := range entries {
			name, bare := strings.CutSuffix(entry.Name(), ".git")
			if !bare || !entry.IsDir() || !named(owner.Name(), name) {
				continue
			}
			repos = append(repos, repoAt(filepath.Join(ownerDir, entry.Name())))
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

// Snapshot returns what the last fetch saw, without contacting the upstream.
func (r *Repo) Snapshot(ctx context.Context) (relay.Snapshot, error) {
	url, err := r.upstreamURL(ctx)
	if err != nil {
		return relay.Snapshot{}, err
	}
	head, err := r.symrefBranch(ctx, "HEAD", branchPrefix)
	if err != nil {
		return relay.Snapshot{}, err
	}
	s := relay.Snapshot{Upstream: url, Head: head}
	if url == "" {
		installed, err := r.Installed(ctx)
		if err != nil {
			return relay.Snapshot{}, err
		}
		s.LocalHead = installed[branchPrefix+head]
		s.LocalRefs = slices.Collect(maps.Keys(installed))
		return s, nil
	}

	upstreamHead, err := r.symrefBranch(ctx, relayHeadRef, relayBranchPrefix)
	if err != nil {
		return relay.Snapshot{}, err
	}
	if upstreamHead != "" {
		s.Head = upstreamHead
	} else {
		s.HeadGuessed = true
	}
	held, err := r.heldRefs(ctx)
	if err != nil {
		return relay.Snapshot{}, err
	}
	s.Branches, s.Tags, s.Dolt = map[string]string{}, map[string]string{}, map[string]string{}
	byNamespace := map[string]map[string]string{"heads": s.Branches, "tags": s.Tags, "dolt": s.Dolt}
	for ref, held := range held {
		namespace, name, _ := strings.Cut(strings.TrimPrefix(ref, relayPrefix), "/")
		byNamespace[namespace][name] = held.object
	}
	return s, nil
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
	// The view may lack the upstream's default branch, as when the upstream's own
	// fix hides agents/fix: HEAD then stays, rather than name a branch not there.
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

// entriesNamed returns the directories and symbolic links in dir that are called
// name in any case, the one spelled exactly so first.
func entriesNamed(dir, name string) []os.DirEntry {
	// An unreadable directory holds no repository that could be served.
	entries, _ := os.ReadDir(dir)
	var found []os.DirEntry
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), name) || !entry.IsDir() && !isLink(entry) {
			continue
		}
		if entry.Name() == name {
			found = slices.Insert(found, 0, entry)
		} else {
			found = append(found, entry)
		}
	}
	return found
}

func isLink(entry os.DirEntry) bool { return entry.Type()&os.ModeSymlink != 0 }
