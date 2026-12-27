package relay

// roomFor reports whether the updates of a push still fit the refs installed now,
// name to object: each ref holds what its update was based on, and none that is
// new stands below or above another. Git refuses the whole push otherwise, so
// publishing one that does not fit would leave the upstream ahead of its pusher.
func roomFor(installed map[string]string, us []Update) bool {
	refs := map[string]string{}
	for ref, object := range installed {
		refs[ref] = object
	}
	for _, u := range us {
		if refs[u.Ref] != u.Old || u.Old == "" && conflictsWithAny(u.Ref, refs) {
			return false
		}
		refs[u.Ref] = u.New
	}
	return true
}
