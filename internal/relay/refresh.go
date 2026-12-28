package relay

import (
	"context"
	"errors"
)

var (
	// ErrUnreachable marks a Mirror.Fetch or a token that got no answer from the upstream.
	ErrUnreachable = errors.New("cannot reach the upstream")
	// ErrRefused marks a token that asking again cannot get.
	ErrRefused = errors.New("no token can be had")
	// ErrNotAsked marks a token that failed before the upstream was asked anything.
	ErrNotAsked = errors.New("the upstream was not asked")
)

// MirrorPrefix is where a Mirror keeps the upstream's refs/<name>, as MirrorPrefix<name>.
const MirrorPrefix = "refs/relay/"

// Mirror is one repo's local copy of its upstream. Whoever calls it holds the
// repo's lock.
type Mirror interface {
	// Fetch brings in the upstream's objects and returns what the upstream has
	// now, without changing any ref that Install manages. A repo without an
	// upstream contacts nothing and yields a Snapshot whose Upstream is "". When
	// the upstream cannot be reached the error matches ErrUnreachable, and after
	// a recent outage it does so at once.
	Fetch(ctx context.Context) (Snapshot, error)
	// Install makes the refs that Managed accepts equal v.Refs, deleting those
	// v.Refs lacks, leaves every other ref alone and points HEAD at the branch
	// v.Head when v.Refs has it, leaving HEAD as it is otherwise. A new ref may
	// need another deleted first, as foo/bar does foo.
	Install(ctx context.Context, v View) error
}

// Refresh makes the repo show what the upstream has. skipped names the branches
// below prefix, without it, that are left out because Git cannot store them beside
// one of the upstream's own.
func Refresh(ctx context.Context, m Mirror, prefix BranchPrefix) (skipped []string, err error) {
	s, err := m.Fetch(ctx)
	// Without an upstream the view is empty, and installing it would delete the repo's refs.
	if err != nil || s.Upstream == "" {
		return nil, err
	}
	v := ViewOf(s, prefix)
	if err := m.Install(ctx, v); err != nil {
		return nil, err
	}
	return v.Skipped, nil
}
