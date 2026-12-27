package relay

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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
	Kind(ctx context.Context, object string) (Kind, error)
	// IsAncestor reports whether commit new reaches commit old, so that moving a
	// ref from old to new is a fast-forward.
	IsAncestor(ctx context.Context, old, new string) (bool, error)
	// HasOctopus reports whether a commit of r has more than two parents.
	HasOctopus(ctx context.Context, r Range) (bool, error)
	// Touches returns the first of paths that a commit of r changes, or changes a
	// file below or a submodule or link above, "" when none does. A merge counts only where it differs from a
	// clean merge of its parents, and renaming a file away changes its old path.
	Touches(ctx context.Context, r Range, paths []string) (path string, err error)
	// MergeTouches returns the first of paths that m changes in m.Into, as Touches
	// does, "" when none does. What the merge of an upstream commit that New builds
	// on changes alike does not count, nor does a merge without common history.
	MergeTouches(ctx context.Context, m Merge, paths []string) (path string, err error)
	// BlobOver returns the path of a blob of r larger than bytes, "" when none is.
	BlobOver(ctx context.Context, r Range, bytes int64) (path string, err error)
}

// Findings is what a secret scan found. The pusher is shown the Fingerprints,
// so they locate each secret without holding it.
type Findings struct {
	Found        bool
	Fingerprints []string
}

// Scan looks for secrets in what the commits of r add, merge resolutions
// included, and heeds no allow mark in the pushed content. An error means the
// scan did not finish, and the pusher is shown the last lines of its text.
type Scan func(ctx context.Context, r Range) (Findings, error)

// Result is what became of a publication.
type Result int

const (
	Accepted    Result = iota + 1 // the upstream holds every New; 0 is left out so that a zero Outcome does not accept
	Moved                         // a ref is no longer at its Old
	Unreachable                   // the upstream did not confirm the push, and may or may not have applied it
	Refused                       // the upstream rejected the push
)

// Outcome is the upstream's answer to a push.
type Outcome struct {
	Result Result
	// Detail is why the push was Refused. The pusher is shown it, so it holds no
	// credential. A ref that moved is Moved, never Refused: bd sync is kept from
	// retrying on whatever Detail says.
	Detail string
}

// Publish writes every publication to the upstream in one atomic push, each
// leased on its Old, which is "" for a ref that must not exist yet. An upstream
// that already holds New has Accepted it. An error means the upstream did not
// confirm the push, and relay does not show it: whoever implements Publish tells
// the pusher why. One that matches ErrNotSent is the exception.
type Publish func(ctx context.Context, p []Publication) (Outcome, error)

// ErrNotSent marks an error of a Publish that sent nothing. The refusal carries
// the error's text.
var ErrNotSent = errors.New("nothing was sent")

// PushDeps is what AcceptPush needs from outside.
type PushDeps struct {
	Commits Commits
	Scan    Scan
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

const (
	maxBlob = 5 << 20
	// Dolt compacts its store into parts of 50 MiB; GitHub refuses a file over 100 MiB.
	maxDoltBlob = 100 << 20
	// A failing scanner says why in its last lines.
	scanErrorLines = 5
)

// AcceptPush judges and vets every ref of a push, then publishes them together.
// An empty refusal accepts the push. bd sync retries on the refusal of a ref
// that moved upstream and on no other, whatever names, paths or messages of Git
// a refusal carries.
func AcceptPush(ctx context.Context, actor string, s Snapshot, us []Update, d PushDeps) (refusal string) {
	// Every ref is judged before any is vetted: vetting is what costs.
	decisions, refusal := judgeAll(actor, s, us)
	if refusal == "" {
		refusal = vetAll(ctx, s, us, decisions, d)
	}
	if refusal != "" {
		return WithoutRetryPhrases(refusal)
	}
	return publishTogether(ctx, d, us, publications(decisions))
}

func judgeAll(actor string, s Snapshot, us []Update) ([]Decision, string) {
	decisions := make([]Decision, len(us))
	// A new branch must coexist with the visible ones and with the ones this push publishes before it.
	branches := branchNames(ViewOf(s))
	for i, u := range us {
		decisions[i] = judge(actor, s, u, branches)
		if decisions[i].Refusal != "" {
			return nil, decisions[i].Refusal
		}
		if name, branch := strings.CutPrefix(u.Ref, branchPrefix); branch && decisions[i].Publish != nil {
			branches = append(branches, name)
		}
	}
	return decisions, ""
}

func vetAll(ctx context.Context, s Snapshot, us []Update, decisions []Decision, d PushDeps) string {
	for i, u := range us {
		if !decisions[i].Vet {
			continue
		}
		c := candidate{update: u, snapshot: s, toVet: ToVet(s, u), protected: s.ProtectedPaths, deps: d}
		if refusal := c.vet(ctx); refusal != "" {
			return refusal
		}
	}
	return ""
}

// candidate is one pushed ref under vetting.
type candidate struct {
	update    Update
	snapshot  Snapshot
	toVet     Range
	protected []string
	deps      PushDeps
}

func (c candidate) vet(ctx context.Context) string {
	checks := []func(context.Context) string{c.kind, c.fastForward, c.octopus, c.protectedPaths, c.protectedPathsOnceMerged, c.blobSize, c.secrets}
	for _, check := range checks {
		if refusal := check(ctx); refusal != "" {
			return refusal
		}
	}
	return ""
}

// name is the ref as refusals show it.
func (c candidate) name() string { return strings.TrimPrefix(c.update.Ref, branchPrefix) }

func (c candidate) dolt() bool { return strings.HasPrefix(c.update.Ref, doltPrefix) }

func (c candidate) kind(ctx context.Context) string {
	kind, err := c.deps.Commits.Kind(ctx, c.update.New)
	switch {
	case err != nil:
		return c.uncheckable(err)
	case kind == NotCommit:
		return c.update.Ref + " requires a commit"
	case c.dolt() && kind != DoltStore:
		return c.update.Ref + " requires a Dolt manifest"
	}
	return ""
}

// fastForward lets Dolt refs be replaced: only branches keep their history.
func (c candidate) fastForward(ctx context.Context) string {
	if c.dolt() || c.update.Old == "" {
		return ""
	}
	ancestor, err := c.deps.Commits.IsAncestor(ctx, c.update.Old, c.update.New)
	switch {
	case err != nil:
		return c.uncheckable(err)
	case !ancestor:
		return "push refused: " + c.name() + " rewrites commits already pushed; push a new branch"
	}
	return ""
}

func (c candidate) octopus(ctx context.Context) string {
	found, err := c.deps.Commits.HasOctopus(ctx, c.toVet)
	switch {
	case err != nil:
		return c.uncheckable(err)
	case found:
		return "push refused: " + c.name() + " has an octopus merge; workers may merge two parents at most"
	}
	return ""
}

func (c candidate) protectedPaths(ctx context.Context) string {
	if len(c.protected) == 0 {
		return ""
	}
	path, err := c.deps.Commits.Touches(ctx, c.toVet, c.protected)
	switch {
	case err != nil:
		return c.uncheckable(err)
	case path != "":
		return "push refused: " + c.name() + " changes " + path + ", a protected path"
	}
	return ""
}

// protectedPathsOnceMerged finds the change to a file's old path that a merge
// carries to a protected path the upstream moved it to.
func (c candidate) protectedPathsOnceMerged(ctx context.Context) string {
	merge, ok := MergeOf(c.snapshot, c.update)
	if !ok || c.dolt() || len(c.protected) == 0 {
		return ""
	}
	path, err := c.deps.Commits.MergeTouches(ctx, merge, c.protected)
	switch {
	case err != nil:
		return c.uncheckable(err)
	case path != "":
		return "push refused: " + c.name() + " changes " + path + ", a protected path, once merged into " + c.snapshot.Head
	}
	return ""
}

func (c candidate) blobSize(ctx context.Context) string {
	limit := int64(maxBlob)
	if c.dolt() {
		limit = maxDoltBlob
	}
	path, err := c.deps.Commits.BlobOver(ctx, c.toVet, limit)
	switch {
	case err != nil:
		return c.uncheckable(err)
	case path != "":
		return fmt.Sprintf("push refused: %s adds %s, over %d MiB", c.name(), path, limit>>20)
	}
	return ""
}

func (c candidate) secrets(ctx context.Context) string {
	findings, err := c.deps.Scan(ctx, c.toVet)
	switch {
	case err != nil:
		lines := strings.Split(strings.TrimSuffix(err.Error(), "\n"), "\n")
		last := lines[max(len(lines)-scanErrorLines, 0):]
		return "push refused: " + c.name() + " secret scanner unavailable" + indented(last)
	case findings.Found:
		return "push refused: " + c.name() + " carries a secret gitleaks found; remove it from history" + indented(findings.Fingerprints)
	}
	return ""
}

func (c candidate) uncheckable(err error) string {
	return fmt.Sprintf("push refused: %s: cannot check the commits: %v", c.name(), err)
}

// indented puts each line on its own, under the refusal it belongs to.
func indented(lines []string) string {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString("\n  " + line)
	}
	return b.String()
}

func publications(decisions []Decision) []Publication {
	var p []Publication
	for _, decision := range decisions {
		if decision.Publish != nil {
			p = append(p, *decision.Publish)
		}
	}
	return p
}

// publishTogether publishes p under the repository's lock, unless a refresh
// since the push was judged has left no room for it.
func publishTogether(ctx context.Context, d PushDeps, us []Update, p []Publication) string {
	if len(p) == 0 {
		return ""
	}
	refs := refNames(us)
	installed, err := d.Lock(ctx)
	if err != nil {
		return errorRefusal(refs, err)
	}
	if !roomFor(installed, us) {
		return outcomeRefusal(Outcome{Result: Moved}, refs)
	}
	outcome, err := d.Publish(ctx, p)
	switch {
	case errors.Is(err, ErrNotSent):
		return errorRefusal(refs, err)
	case err != nil:
		// It may have gone out: the zero Outcome leaves it unconfirmed.
		outcome = Outcome{}
	case outcome.Result == Unreachable:
		d.MarkOutage()
	}
	return outcomeRefusal(outcome, refs)
}

// errorRefusal refuses a push that was never sent.
func errorRefusal(refs string, err error) string {
	return WithoutRetryPhrases("push refused: " + refs + ": " + err.Error())
}

func outcomeRefusal(o Outcome, refs string) string {
	prefix := "push refused: " + refs + ": "
	switch o.Result {
	case Accepted:
		return ""
	case Moved:
		// A pull and another push can win this one, so bd sync has to retry it.
		return prefix + "the upstream changed (non-fast-forward); fetch, merge and push again"
	case Refused:
		return WithoutRetryPhrases(prefix + "the upstream refused it: " + o.Detail)
	}
	return WithoutRetryPhrases(prefix + "the upstream did not confirm the push; push again later")
}

// pushRacePattern is the pattern of bd 1.4.0 (cmd/bd/sync.go) by which bd sync
// takes a refusal for a race that a pull and another push would win.
var pushRacePattern = regexp.MustCompile(
	`(?i)behind|fast.?forward|not\s+(an\s+)?ancestor|stale\s+info|fetch\s+first|contains\s+work\s+that\s+you\s+do\s+not\s+have`)

// WithoutRetryPhrases splits each phrase bd would retry on, leaving it readable.
func WithoutRetryPhrases(text string) string {
	for pushRacePattern.MatchString(text) {
		text = pushRacePattern.ReplaceAllStringFunc(text, hyphenated)
	}
	return text
}

// hyphenated puts a hyphen after the first letter of phrase.
func hyphenated(phrase string) string {
	letters := []rune(phrase)
	return string(letters[0]) + "-" + string(letters[1:])
}

func refNames(us []Update) string {
	names := make([]string, len(us))
	for i, u := range us {
		names[i] = u.Ref
	}
	return strings.Join(names, ", ")
}
