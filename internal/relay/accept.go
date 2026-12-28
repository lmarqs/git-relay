package relay

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Kind is what a pushed object is.
type Kind int

const (
	NotCommit   Kind = iota // anything else, an annotated tag included
	PlainCommit             // a commit that is not a DoltStore
	DoltStore               // a commit with a blob named manifest at the root of its tree
)

// Commits answers questions about the objects of a push, which Git may still
// hold in quarantine. An error means there is no answer: the push is refused and
// the pusher is shown the error's text.
type Commits interface {
	// Kind takes a revision, such as "<id>^{}" for what a tag leads to.
	Kind(ctx context.Context, object string) (Kind, error)
	// IsAncestor reports whether commit new reaches commit old, so that moving a
	// ref from old to new is a fast-forward.
	IsAncestor(ctx context.Context, old, new string) (bool, error)
	// Resolve returns the commits of r as a range that excludes object ids alone,
	// so that a ref that moves later does not change what it selects.
	Resolve(ctx context.Context, r Range) (Range, error)
	// Peel follows the tag objects from object, the outermost first, to the commit
	// they lead to, which is "" when they lead to something else.
	Peel(ctx context.Context, object string) (tags []Annotation, commit string, err error)
	// List returns the commits of r, each with New false.
	List(ctx context.Context, r Range) ([]Commit, error)
	// Files returns the paths that the commits of r change. A merge counts only
	// where it differs from a clean merge of its parents or, when it has more than
	// two, from any of them. Renaming a file away changes its old path. A file is compared with the one in the commit's first
	// parent, also for a merge.
	Files(ctx context.Context, r Range) ([]File, error)
	// MergeFiles tries m and returns the paths it changes in m.Into. What the
	// upstream's commits that New builds on change by themselves does not count.
	// Without common history nothing is merged.
	MergeFiles(ctx context.Context, m Merge) (Preview, error)
}

// PushDeps is what AcceptPush needs from outside.
type PushDeps struct {
	Commits    Commits
	Ask        Ask
	RunChecks  RunChecks
	CheckNames []string // of the configured checks, which the policy reads by name
	// Lock takes the repository's lock and returns the refs read under it, name
	// to object. An error means nothing was sent, and the refusal carries its
	// text. The lock stays held after AcceptPush returns: the caller must keep it
	// until Git has updated the refs and ended, which relay cannot enforce.
	Lock    func(context.Context) (installed map[string]string, err error)
	Publish Publish
	// MarkOutage remembers that the upstream could not be reached. It returns no
	// error: a failure changes no answer.
	MarkOutage func()
}

// MaxRefs is how many refs one push may write.
const MaxRefs = 100

// AcceptPush asks the policy about every ref of a push, then publishes them
// together. An empty refusal accepts the push. bd sync retries on the refusal of
// a ref that moved upstream and on no other, whatever names, paths or messages a
// refusal carries. remote is what s.Upstream names.
func AcceptPush(
	ctx context.Context, repo string, remote Remote, actor string, s Snapshot, us []Update, d PushDeps,
) (refusal string) {
	p := push{repo: repo, remote: remote, actor: actor, snapshot: s, deps: d}
	// What cannot work is found before any policy or check is asked.
	reasons := p.impossible(ctx, us)
	if len(reasons) == 0 {
		reasons = p.judge(ctx, us)
	}
	if len(reasons) > 0 {
		return refusalText("push", repo, reasons)
	}
	return p.publishTogether(ctx, us)
}

// push is one push being decided.
type push struct {
	repo, actor string
	remote      Remote
	snapshot    Snapshot
	deps        PushDeps
}

// impossible returns why refs of us could not be written, whatever the policy
// says.
func (p push) impossible(ctx context.Context, us []Update) []reason {
	// Looking at each would cost as much as the push likes.
	if len(us) > MaxRefs {
		return []reason{{p.repo, fmt.Sprintf("pushes %d refs; %d at most", len(us), MaxRefs)}}
	}
	if why := unknownDefault(p.snapshot); why != "" {
		return []reason{{p.repo, why}}
	}
	taken := refsBeside(p.snapshot, us)
	var found []reason
	for _, u := range us {
		n, known := namespaceOf(u.Ref)
		if !known {
			found = append(found, reason{subjectOf(u.Ref), "is not a branch, a tag or a Dolt ref"})
			continue
		}
		for _, why := range []string{blocked(u, taken), p.wrongObject(ctx, n, u)} {
			if why != "" {
				found = append(found, reason{subjectOf(u.Ref), why})
			}
		}
	}
	return found
}

// unknownDefault says why the default branch cannot be told, which a policy has to
// know. An upstream without a branch has none to take another for.
func unknownDefault(s Snapshot) string {
	switch {
	case s.Head == "":
		return "cannot tell the default branch: HEAD names none"
	case s.HeadGuessed && len(s.Heads)+len(s.Agents) > 0:
		return "the upstream has branches and names none of them as its default; set its default branch"
	}
	return ""
}

// refsBeside are the refs that a new one of a push has to be stored beside. Those
// the push deletes count: Git cannot delete foo and create foo/bar at once.
func refsBeside(s Snapshot, us []Update) []string {
	refs := slices.Clone(s.LocalRefs)
	for ref := range ViewOf(s).Refs {
		refs = append(refs, ref)
	}
	for _, u := range us {
		refs = append(refs, u.Ref)
	}
	return refs
}

// blocked says why u cannot create its ref beside those taken.
func blocked(u Update, taken []string) string {
	if u.Old != "" || u.New == "" {
		return ""
	}
	var conflicts []string
	for _, other := range taken {
		if cannotCoexist(u.Ref, other) {
			conflicts = append(conflicts, other)
		}
	}
	if len(conflicts) == 0 {
		return ""
	}
	return "cannot exist beside " + subjectOf(slices.Min(conflicts))
}

// wrongObject says why the ref cannot hold what u gives it.
func (p push) wrongObject(ctx context.Context, n namespace, u Update) string {
	if u.New == "" {
		return ""
	}
	object := u.New
	if n.prefix == tagPrefix {
		object += "^{}"
	}
	kind, err := p.deps.Commits.Kind(ctx, object)
	switch {
	case err != nil:
		return uncheckable(err).Error()
	case kind == NotCommit:
		return "requires a commit"
	case n.prefix == doltPrefix && kind != DoltStore:
		return "requires a Dolt manifest"
	}
	return ""
}

func uncheckable(err error) error { return fmt.Errorf("cannot check the commits: %w", err) }

// judge asks the policy about every ref, so that the pusher sees all reasons.
func (p push) judge(ctx context.Context, us []Update) []reason {
	var found []reason
	for _, u := range us {
		reasons, err := p.ask(ctx, u)
		if err != nil {
			reasons = []string{err.Error()}
		}
		for _, why := range reasons {
			found = append(found, reason{subjectOf(u.Ref), why})
		}
	}
	return found
}

func (p push) ask(ctx context.Context, u Update) ([]string, error) {
	n, _ := namespaceOf(u.Ref)
	input, err := p.facts(ctx, n, u)
	if err != nil {
		return nil, err
	}
	return p.deps.Ask(ctx, n.folder, input)
}

// target is the name u has upstream.
func (p push) target(n namespace, u Update) string {
	name := strings.TrimPrefix(u.Ref, n.prefix)
	if n.prefix != branchPrefix || p.snapshot.Upstream == "" {
		return name
	}
	if _, own := p.snapshot.Heads[name]; own {
		return name
	}
	return p.snapshot.BranchPrefix + name
}

func (p push) action(ctx context.Context, before, after Tip) (string, error) {
	switch {
	case after.ID == "":
		return "delete", nil
	case before.ID == "":
		return "create", nil
	case before.Commit.ID == "":
		// What the ref held is no commit, so no commit can hold it.
		return "rewrite", nil
	}
	ancestor, err := p.deps.Commits.IsAncestor(ctx, before.Commit.ID, after.Commit.ID)
	if err != nil || ancestor {
		return "update", err
	}
	return "rewrite", nil
}

// facts is what the policy is told of u.
func (p push) facts(ctx context.Context, n namespace, u Update) (RefInput, error) {
	name := strings.TrimPrefix(u.Ref, n.prefix)
	in := RefInput{
		Actor: Named{p.actor}, Repo: RepoNamed(p.repo), Remote: p.remote,
		Ref: Ref{Type: n.kind, Name: name}, Target: Named{p.target(n, u)}, DefaultBranch: Named{p.snapshot.Head},
		Commits: []Commit{}, Files: []File{}, Merge: MergeResult{MergeNone}, Checks: map[string]CheckResult{},
	}
	var err error
	if in.Before, _, err = p.tip(ctx, n, u.Old); err != nil {
		return RefInput{}, uncheckable(err)
	}
	if in.After, in.Annotations, err = p.tip(ctx, n, u.New); err != nil {
		return RefInput{}, uncheckable(err)
	}
	if in.Action, err = p.action(ctx, in.Before, in.After); err != nil {
		return RefInput{}, uncheckable(err)
	}
	if u.New == "" {
		// A deletion brings nothing, so there is nothing for a check to look at.
		for _, name := range p.deps.CheckNames {
			in.Checks[name] = checkResult(nil)
		}
		return in, nil
	}
	// Once: another push may publish these commits while this one is judged.
	toVet, err := p.deps.Commits.Resolve(ctx, ToVet(p.snapshot, u))
	if err != nil {
		return RefInput{}, uncheckable(err)
	}
	if err := p.addContent(ctx, &in, n, u, toVet); err != nil {
		return RefInput{}, uncheckable(err)
	}
	ran, err := p.deps.RunChecks(ctx, Request{
		Repo: p.repo, Actor: p.actor, Kind: n.kind, Name: name, Target: in.Target.Name, Action: in.Action,
		Revisions: strings.Join(toVet.Revisions(), " "),
	})
	if err != nil {
		return RefInput{}, err
	}
	// Only what ran: the policy refuses to answer without a configured check.
	for name, findings := range ran {
		in.Checks[name] = checkResult(findings)
	}
	return in, nil
}

// tip is what a ref of n that holds object leads to. Git lets only a branch hold
// nothing but commits; upstream, a Dolt ref can hold what no push here gives one.
func (p push) tip(ctx context.Context, n namespace, object string) (Tip, []Annotation, error) {
	if object == "" || n.prefix == branchPrefix {
		return Tip{ID: object, Commit: CommitRef{object}}, []Annotation{}, nil
	}
	tags, commit, err := p.deps.Commits.Peel(ctx, object)
	return Tip{ID: object, Commit: CommitRef{commit}}, append([]Annotation{}, tags...), err
}

// addContent adds to in the commits of u, the files that those of toVet change,
// and what merging a branch would change on top: a merge can carry an edit of a
// file to where the default branch has moved it.
func (p push) addContent(ctx context.Context, in *RefInput, n namespace, u Update, toVet Range) error {
	added, err := p.deps.Commits.List(ctx, toVet)
	if err != nil {
		return err
	}
	brought, err := p.deps.Commits.List(ctx, ToList(p.snapshot, u, in.Before.Commit.ID))
	if err != nil {
		return err
	}
	in.Commits = append(in.Commits, allCommits(brought, added)...)
	files, err := p.deps.Commits.Files(ctx, toVet)
	if err != nil {
		return err
	}
	in.Files = append(in.Files, files...)
	if m, ok := MergeOf(p.snapshot, u); ok && n.prefix == branchPrefix {
		preview, err := p.deps.Commits.MergeFiles(ctx, m)
		if err != nil {
			return err
		}
		in.Files = append(in.Files, preview.Files...)
		in.Merge.Status = preview.Status
	}
	return nil
}

// allCommits returns brought and then what added holds besides, which a tag that
// moves back has. Those of added are new.
func allCommits(brought, added []Commit) []Commit {
	left := map[string]bool{}
	for _, commit := range added {
		left[commit.ID] = true
	}
	var all []Commit
	for _, commit := range brought {
		commit.New = left[commit.ID]
		delete(left, commit.ID)
		all = append(all, commit)
	}
	for _, commit := range added {
		if left[commit.ID] {
			commit.New = true
			all = append(all, commit)
		}
	}
	return all
}
