package relay

import (
	"path"
	"slices"
	"strings"
)

// Judge applies the name and ownership rules to one ref of a push.
func Judge(actor string, s Snapshot, u Update) Decision {
	return judge(actor, s, u, branchNames(ViewOf(s)))
}

// judge is Judge with the branches a new one must coexist with already listed, so
// that a push of many refs lists them once.
func judge(actor string, s Snapshot, u Update, branches []string) Decision {
	user := strings.HasPrefix(actor, "user-")
	if !user && !strings.HasPrefix(actor, "worker-") {
		return refuse("push refused: unknown git actor '" + actor + "'; the key's authorized_keys line must set GIT_ACTOR")
	}
	mirrored := s.Upstream != ""
	if user && !mirrored {
		return Decision{}
	}
	if optedIn(u.Ref, s.DoltPolicy) {
		if !mirrored || u.New == "" {
			return refuse("managed refs require a locked receive on a mirrored repo and cannot be deleted: " + u.Ref)
		}
		return publish(u.Ref, u)
	}
	name, branch := strings.CutPrefix(u.Ref, branchPrefix)
	switch {
	case !branch:
		return refuse("workers push only branches: " + u.Ref)
	case u.New == "":
		return refuse("workers cannot delete branches: " + name)
	case !mirrored:
		if name == s.Head {
			return refuse(name + " is the default branch; push a new branch")
		}
		return Decision{Vet: true}
	}
	if _, owned := s.Heads[name]; owned {
		return refuse(name + " belongs to the upstream; push a new branch")
	}
	if other := firstConflict(name, branches); other != "" {
		return refuse("push refused: " + name + " cannot exist beside " + other)
	}
	return publish(agentBranchPrefix+name, u)
}

func refuse(text string) Decision { return Decision{Refusal: text} }

func publish(upstreamRef string, u Update) Decision {
	return Decision{Vet: true, Publish: &Publication{Ref: upstreamRef, Old: u.Old, New: u.New}}
}

func branchNames(v View) []string {
	var names []string
	for ref := range v.Refs {
		if name, branch := strings.CutPrefix(ref, branchPrefix); branch {
			names = append(names, name)
		}
	}
	return names
}

func firstConflict(name string, branches []string) string {
	var conflicts []string
	for _, other := range branches {
		if cannotCoexist(name, other) {
			conflicts = append(conflicts, other)
		}
	}
	if len(conflicts) == 0 {
		return ""
	}
	return slices.Min(conflicts)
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
	if agent, isAgents := strings.CutPrefix(branchPrefix+s.Head, agentBranchPrefix); isAgents {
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
	return slices.ContainsFunc([]string{branchPrefix, tagPrefix, doltPrefix}, func(prefix string) bool {
		return strings.HasPrefix(ref, prefix)
	}) && wellFormed(ref)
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
