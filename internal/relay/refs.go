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

// ToVet is the part of a push that the upstream lacks.
func ToVet(s Snapshot, u Update) Range {
	if s.Upstream == "" {
		return Range{New: u.New, Except: []string{"refs/*"}}
	}
	r := Range{New: u.New, Except: []string{MirrorPrefix + "heads/*"}}
	// Dolt blobs may be larger, so only the Dolt ref's own upstream content is exempt from its push,
	// and only when it exists: Git fails on an exclusion that does not.
	if name, dolt := strings.CutPrefix(u.Ref, doltPrefix); dolt {
		if _, exists := s.Dolt[name]; exists {
			r.Except = append(r.Except, MirrorPrefix+"dolt/"+name)
		}
	}
	return r
}

// MergeOf is the merge of u into the upstream's default branch, if it has one.
func MergeOf(s Snapshot, u Update) (m Merge, ok bool) {
	into, ok := s.Heads[s.Head]
	if agent, below := strings.CutPrefix(s.Head, s.BranchPrefix); below && s.BranchPrefix != "" {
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
