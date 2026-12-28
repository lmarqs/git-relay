package relay

import (
	"slices"
	"strings"
)

const (
	branchPrefix = "refs/heads/"
	tagPrefix    = "refs/tags/"
	doltPrefix   = "refs/dolt/"
)

// ViewOf maps the upstream's refs to the ones clients see.
func ViewOf(s Snapshot, prefix BranchPrefix) View {
	v := View{Refs: map[string]string{}}
	own, pushed := prefix.split(s.Branches)
	for name, object := range own {
		v.Refs[branchPrefix+name] = object
		if name == s.Head {
			v.Head = name
		}
	}
	for name, object := range pushed {
		if _, shadowed := own[name]; shadowed {
			continue
		}
		if conflictsWithAny(name, own) {
			v.Skipped = append(v.Skipped, name)
			continue
		}
		v.Refs[branchPrefix+name] = object
		if prefix.upstream(name, s.Branches) == s.Head {
			v.Head = name
		}
	}
	slices.Sort(v.Skipped)
	for name, object := range s.Tags {
		v.Refs[tagPrefix+name] = object
	}
	for name, object := range s.Dolt {
		v.Refs[doltPrefix+name] = object
	}
	return v
}

// Managed reports whether a refresh may change or delete ref.
func Managed(ref string) bool {
	_, known := namespaceOf(ref)
	return known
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
