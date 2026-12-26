package relay

import (
	"slices"
	"strings"
)

const (
	branchPrefix      = "refs/heads/"
	agentBranchPrefix = "refs/heads/agents/"
	tagPrefix         = "refs/tags/"
	doltPrefix        = "refs/dolt/"
	queuedPrefix      = "refs/vetted/heads/" // where the Bash hooks queue a tip to publish
)

// ViewOf maps the upstream's refs to the ones clients see.
func ViewOf(s Snapshot) View {
	v := View{Refs: map[string]string{}, Head: s.Head}
	for name, object := range s.Heads {
		v.Refs[branchPrefix+name] = object
	}
	for name, object := range s.Agents {
		if _, shadowed := s.Heads[name]; shadowed {
			continue
		}
		if conflictsWithAny(name, s.Heads) {
			v.Skipped = append(v.Skipped, name)
			continue
		}
		v.Refs[branchPrefix+name] = object
	}
	slices.Sort(v.Skipped)
	for name, object := range s.Tags {
		v.Refs[tagPrefix+name] = object
	}
	for name, object := range s.Dolt {
		if ref := doltPrefix + name; optedIn(ref, s.DoltPolicy) {
			v.Refs[ref] = object
		}
	}
	return v
}

// Holds reports whether the upstream has object by the name it knows ref by, ref
// being a branch, tag or Dolt ref of the Bash server's, or a tip it had queued to
// publish. The upstream has a worker's branch N as agents/N.
func (s Snapshot) Holds(ref, object string) bool {
	if name, queued := strings.CutPrefix(ref, queuedPrefix); queued {
		return s.Agents[name] == object
	}
	if name, branch := strings.CutPrefix(ref, branchPrefix); branch {
		if worker, ok := strings.CutPrefix(ref, agentBranchPrefix); ok {
			return s.Agents[worker] == object
		}
		return s.Heads[name] == object || s.Agents[name] == object
	}
	if name, tag := strings.CutPrefix(ref, tagPrefix); tag {
		return s.Tags[name] == object
	}
	name, dolt := strings.CutPrefix(ref, doltPrefix)
	return dolt && s.Dolt[name] == object
}

// Managed reports whether a refresh may change or delete ref. The policy does not
// narrow it: a Dolt ref kept outside the view could block the name of an allowed one.
func Managed(ref string) bool {
	return strings.HasPrefix(ref, branchPrefix) || strings.HasPrefix(ref, tagPrefix) || strings.HasPrefix(ref, doltPrefix)
}

func optedIn(ref string, doltPolicy []string) bool {
	return strings.HasPrefix(ref, doltPrefix) && slices.ContainsFunc(doltPolicy, func(pattern string) bool {
		return ref == pattern || strings.HasSuffix(pattern, "/") && strings.HasPrefix(ref, pattern)
	})
}

// cannotCoexist reports whether Git cannot store both branches, one being a directory of the other.
func cannotCoexist(a, b string) bool {
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func conflictsWithAny(name string, branches map[string]string) bool {
	for other := range branches {
		if cannotCoexist(name, other) {
			return true
		}
	}
	return false
}
