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

// MergeOf is the merge of u into the default branch, the upstream's or without
// one the repository's, if it exists.
func MergeOf(s Snapshot, u Update) (m Merge, ok bool) {
	if s.Upstream == "" {
		// The other branches were pushed here, and vouch for nothing.
		if s.LocalHead == "" {
			return Merge{}, false
		}
		return Merge{New: u.New, Into: s.LocalHead, Upstream: []string{s.LocalHead}}, true
	}
	into, ok := s.Heads[s.Head]
	if agent, below := strings.CutPrefix(s.Head, s.BranchPrefix); !ok && below && s.BranchPrefix != "" {
		into, ok = s.Agents[agent]
	}
	if !ok {
		return Merge{}, false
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
