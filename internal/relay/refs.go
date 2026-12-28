package relay

import (
	"path"
	"slices"
	"strings"
)

// namespace is a part of refs/ that a push may write to.
type namespace struct {
	prefix string
	kind   string // as checks are told it
	folder string // of the policy
}

var namespaces = []namespace{
	{branchPrefix, "branch", "branches"},
	{tagPrefix, "tag", "tags"},
	{doltPrefix, "dolt", "dolt"},
}

func namespaceOf(ref string) (namespace, bool) {
	for _, n := range namespaces {
		if strings.HasPrefix(ref, n.prefix) {
			return n, true
		}
	}
	return namespace{}, false
}

// ToVet is the part of a push that the upstream lacks, or without one the
// repository.
func ToVet(s Snapshot, u Update) Range {
	// Only branches count: Dolt refs are vetted by other rules, so what one holds
	// is still new to a branch or a tag. For the same reason a Dolt ref's own
	// content is exempt from its push alone.
	name, dolt := strings.CutPrefix(u.Ref, doltPrefix)
	if s.Upstream == "" {
		r := Range{New: u.New, Except: []string{branchPrefix + "*"}}
		if dolt && u.Old != "" {
			r.Except = append(r.Except, u.Old)
		}
		return r
	}
	r := Range{New: u.New, Except: []string{MirrorPrefix + "heads/*"}}
	// Git fails on an exclusion that does not exist.
	if _, exists := s.Dolt[name]; dolt && exists {
		r.Except = append(r.Except, MirrorPrefix+"dolt/"+name)
	}
	return r
}

// ToList is what a push brings to its ref: what New reaches and the ref's commit
// before, "" for none, does not. For a new branch or tag the default branch stands
// in; a Dolt ref has nothing in common with it.
func ToList(s Snapshot, u Update, before string) Range {
	if u.Old == "" && !strings.HasPrefix(u.Ref, doltPrefix) {
		before = defaultCommit(s)
	}
	r := Range{New: u.New}
	if before != "" {
		r.Except = []string{before}
	}
	return r
}

// defaultBranch is the name of the default branch, the upstream's or without one the
// repository's. It is "" when that is not known: what to do then is for the policy.
func defaultBranch(s Snapshot) string {
	if s.HeadGuessed {
		return ""
	}
	return s.Head
}

// defaultCommit is what the default branch holds, "" when it is not known or has no
// commit.
func defaultCommit(s Snapshot) string {
	if s.Upstream == "" {
		return s.LocalHead
	}
	head := defaultBranch(s)
	if commit, own := s.Heads[head]; own {
		return commit
	}
	if agent, below := strings.CutPrefix(head, s.BranchPrefix); below && s.BranchPrefix != "" {
		return s.Agents[agent]
	}
	return ""
}

// MergeOf is the merge of u into the default branch, the upstream's or without
// one the repository's, if it exists.
func MergeOf(s Snapshot, u Update) (m Merge, ok bool) {
	into := defaultCommit(s)
	if into == "" {
		return Merge{}, false
	}
	if s.Upstream == "" {
		// The other branches were pushed here, and vouch for nothing.
		return Merge{New: u.New, Into: into, Upstream: []string{into}}, true
	}
	m = Merge{New: u.New, Into: into, Upstream: []string{into}}
	// Not the agents' other branches: one pushed before the upstream moved a file would
	// pass on what it carries.
	for _, object := range s.Heads {
		m.Upstream = append(m.Upstream, object)
	}
	slices.Sort(m.Upstream)
	m.Upstream = slices.Compact(m.Upstream)
	return m, true
}

// Publishable limits what may be written upstream to well-formed branches, tags and
// Dolt refs. The publisher daemon trusts nothing the git user sends, so ref must not
// be able to split or widen a refspec.
func Publishable(ref string) bool {
	_, known := namespaceOf(ref)
	return known && wellFormed(ref)
}

// wellFormed applies the rules of git check-ref-format. Git skips a name that
// breaks one in packed-refs without a word.
func wellFormed(ref string) bool {
	unsafe := func(r rune) bool { return r <= ' ' || r >= 0x7f && r <= 0x9f }
	if path.Clean(ref) != ref || strings.ContainsFunc(ref, unsafe) || strings.ContainsAny(ref, `:*?[\^~`) ||
		strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".") {
		return false
	}
	return !slices.ContainsFunc(strings.Split(ref, "/"), func(part string) bool {
		return strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock")
	})
}
