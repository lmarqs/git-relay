package gitrepo

// A repository moves between the Bash server and git-relay one at a time, and
// back. Every step leaves a state that running the switch again completes.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lmarqs/worker/internal/relay"
)

const (
	// The one setting a switched repository stores.
	relayedKey = "relay.enabled"

	// Where the Bash server's work that the upstream lacks is kept.
	legacyPrefix = "refs/legacy/"
	// What the Bash server's hooks queue for its publisher.
	queuePrefix = "refs/vetted/"
	// The Bash server's records of what the upstream holds and of what it was
	// still to publish.
	upstreamHeads = "refs/upstream/heads/"
	upstreamTags  = "refs/upstream/tags/"
	upstreamDolt  = "refs/upstream/dolt/"
	mirroredDolt  = "refs/mirrored/dolt/"
	intentsDir    = "publish-intents"
)

// Relayed reports whether git-relay serves the repository, and not the Bash
// scripts, as relay.enabled of its own config says.
func (r *Repo) Relayed(ctx context.Context) (bool, error) {
	// git config answers "no" to a file it cannot read, which would hand a
	// switched repository to the Bash scripts.
	if _, err := os.ReadFile(r.configPath()); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	out, err := r.git(ctx, "config", "--file", r.configPath(), "--type=bool", "--get", relayedKey)
	if saidNo(err) {
		return false, nil
	}
	return out == "true\n", err
}

// Kept is a ref the upstream lacks, and the ref under refs/legacy that keeps
// what it holds.
type Kept struct {
	Ref, Legacy string
	before      bool // Legacy held it already
}

// SwitchOn hands the repository to git-relay. Where it has an upstream, it keeps
// under refs/legacy, and returns, what a refresh or SwitchOff would delete and
// the upstream lacks. On a switched repository it does so again, for what an older
// server has put there since, and returns what it has copied now. It hands nothing
// over when the upstream cannot be read.
func (r *Repo) SwitchOn(ctx context.Context, t Token) ([]Kept, error) {
	lock, err := r.locked(ctx)
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	switched, err := r.Relayed(ctx)
	if err != nil {
		return nil, err
	}
	url, err := r.upstreamURL(ctx)
	if err != nil {
		return nil, err
	}
	var kept []Kept
	if url != "" {
		keep := r.keepBeforeMirroring
		if switched {
			keep = r.keepAgain
		}
		if kept, err = keep(ctx, t); err != nil {
			return nil, err
		}
	}
	if switched {
		return kept, nil
	}
	return kept, r.config(ctx, "--replace-all", relayedKey, "true")
}

func (r *Repo) keepBeforeMirroring(ctx context.Context, t Token) ([]Kept, error) {
	// Before the first fetch, which takes these names for its own records.
	taken, err := r.keep(ctx, func(string, string) bool { return false }, relayPrefix)
	if err != nil {
		return nil, err
	}
	upstream, err := r.Mirror(t).Fetch(ctx)
	if err != nil {
		return nil, err
	}
	// Before the first refresh, which deletes what the upstream lacks.
	unpublished, err := r.keepUnpublished(ctx, upstream.Holds)
	return append(taken, unpublished...), err
}

// keepAgain keeps what a switched repository holds that the upstream neither has
// now nor had when git-relay last fetched it, then refreshes, so that the refs and
// that record agree the next time.
func (r *Repo) keepAgain(ctx context.Context, t Token) ([]Kept, error) {
	mirrored, err := r.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	upstream, err := r.Mirror(t).Fetch(ctx)
	if err != nil {
		return nil, err
	}
	kept, err := r.keepUnpublished(ctx, func(ref, object string) bool {
		return mirrored.Holds(ref, object) || upstream.Holds(ref, object)
	})
	if err != nil {
		return nil, err
	}
	kept = slices.DeleteFunc(kept, func(k Kept) bool { return k.before })
	return kept, r.Install(ctx, relay.ViewOf(upstream))
}

// keepUnpublished keeps what the Bash server has that held does not report.
func (r *Repo) keepUnpublished(ctx context.Context, held func(ref, object string) bool) ([]Kept, error) {
	return r.keep(ctx, held, "refs/heads", "refs/tags", "refs/dolt", queuePrefix)
}

// keep copies under refs/legacy every ref of namespaces that held does not report,
// over no ref. In the same transaction it takes from the publisher's queue what
// held does report, and removes a ref named as one of namespaces is.
func (r *Repo) keep(ctx context.Context, held func(ref, object string) bool, namespaces ...string) ([]Kept, error) {
	local, err := r.refs(ctx, namespaces...)
	if err != nil {
		return nil, err
	}
	legacy, err := r.refs(ctx, strings.TrimSuffix(legacyPrefix, "/"))
	if err != nil {
		return nil, err
	}

	var kept []Kept
	var changes strings.Builder
	for _, ref := range slices.Sorted(maps.Keys(local)) {
		object := local[ref].object
		if held(ref, object) {
			// The Bash publisher leaves what it has published queued, which would
			// pass for unpublished once the upstream moves on.
			if strings.HasPrefix(ref, queuePrefix) {
				fmt.Fprintf(&changes, "delete %s %s\n", ref, object)
			}
			continue
		}
		target, there, err := legacyName(legacy, strings.TrimPrefix(ref, "refs/"), object)
		if err != nil {
			return nil, err
		}
		if !there {
			legacy[target] = refValue{object: object}
			fmt.Fprintf(&changes, "create %s %s\n", target, object)
		}
		// Among the mirrored refs it would stay visible, and Git could store none
		// below it.
		if slices.Contains(namespaces, ref) {
			fmt.Fprintf(&changes, "delete %s %s\n", ref, object)
		}
		kept = append(kept, Kept{Ref: ref, Legacy: target, before: there})
	}
	return kept, r.updateRefs(ctx, changes.String())
}

// legacyName is the ref under refs/legacy that is to keep object, which
// refs/<name> holds, and whether it already does.
func legacyName(legacy map[string]refValue, name, object string) (target string, held bool, err error) {
	for _, target := range []string{legacyPrefix + name, legacyPrefix + object + "/" + name} {
		if legacy[target].object == object {
			return target, true, nil
		}
		if free(legacy, target) {
			return target, false, nil
		}
	}
	return "", false, fmt.Errorf("cannot keep refs/%s at %s: its names under refs/legacy are taken", name, object)
}

// free reports whether Git can create target beside refs.
func free(refs map[string]refValue, target string) bool {
	for other := range refs {
		if other == target || strings.HasPrefix(other, target+"/") || strings.HasPrefix(target, other+"/") {
			return false
		}
	}
	return true
}

// SwitchOff gives the repository back to the Bash scripts. Where it has an
// upstream, it leaves their records matching what that holds now, and changes
// nothing when it cannot be read. It keeps refs/legacy.
func (r *Repo) SwitchOff(ctx context.Context, t Token) error {
	lock, err := r.locked(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()

	on, err := r.Relayed(ctx)
	if err != nil || !on {
		return err
	}
	url, err := r.upstreamURL(ctx)
	if err != nil {
		return err
	}
	if url != "" {
		if err := r.handBack(ctx, t); err != nil {
			return err
		}
	}
	// Last, so that a SwitchOff that stopped halfway is run again.
	return r.config(ctx, "--unset-all", relayedKey)
}

// handBack refreshes a last time, records for the Bash scripts what the upstream
// holds, and removes git-relay's own records and what the Bash server had still
// to publish.
func (r *Repo) handBack(ctx context.Context, t Token) error {
	if _, err := relay.Refresh(ctx, r.Mirror(t)); err != nil {
		return err
	}
	s, err := r.Snapshot(ctx)
	if err != nil {
		return err
	}
	if err := r.restoreBashRecords(ctx, s); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(r.dir, intentsDir)); err != nil {
		return err
	}
	for _, path := range []string{r.outagePath(), r.refreshedPath()} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	// for-each-ref lists no symbolic ref whose target is gone.
	if _, err := r.git(ctx, "update-ref", "--no-deref", "-d", relayHeadRef); err != nil {
		return err
	}
	return r.drop(ctx, relayPrefix, queuePrefix)
}

// restoreBashRecords makes refs/upstream and refs/mirrored what git-sync would
// have recorded of s.
func (r *Repo) restoreBashRecords(ctx context.Context, s relay.Snapshot) error {
	want := map[string]string{}
	for name, object := range s.Heads {
		want[upstreamHeads+name] = object
	}
	for name, object := range s.Tags {
		want[upstreamTags+name] = object
	}
	for ref, object := range relay.ViewOf(s).Refs {
		// git-sync takes over a Dolt ref only where it holds what was mirrored.
		if name, dolt := strings.CutPrefix(ref, doltPatternPrefix); dolt {
			want[upstreamDolt+name], want[mirroredDolt+name] = object, object
		}
	}
	current, err := r.refs(ctx, upstreamHeads, upstreamTags, upstreamDolt, mirroredDolt)
	if err != nil {
		return err
	}
	return r.makeRefs(ctx, current, want, func(string) bool { return true })
}

// drop deletes every ref of namespaces.
func (r *Repo) drop(ctx context.Context, namespaces ...string) error {
	held, err := r.refs(ctx, namespaces...)
	if err != nil {
		return err
	}
	var deletions strings.Builder
	for ref := range held {
		fmt.Fprintf(&deletions, "delete %s\n", ref)
	}
	return r.updateRefs(ctx, deletions.String())
}

// config changes the repository's own config.
func (r *Repo) config(ctx context.Context, args ...string) error {
	_, err := r.git(ctx, append([]string{"config", "--file", r.configPath()}, args...)...)
	return err
}

func (r *Repo) configPath() string { return filepath.Join(r.dir, "config") }

// locked takes the repository's lock, waiting for it until ctx ends. Closing the
// file gives the lock up.
func (r *Repo) locked(ctx context.Context) (*os.File, error) {
	file, err := r.OpenLock()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(r.lockWait)
	for {
		err := Lock(file, min(time.Until(deadline), 2*lockPoll))
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, ErrLocked) || ctx.Err() != nil || !time.Now().Before(deadline) {
			file.Close()
			return nil, cmp.Or(ctx.Err(), err)
		}
	}
}

// Compare says of every branch, tag and Dolt ref that the repository or v has
// whether Install would leave it as it is.
func (r *Repo) Compare(ctx context.Context, v relay.View) (map[string]bool, error) {
	current, err := r.refs(ctx, "refs/heads", "refs/tags", "refs/dolt")
	if err != nil {
		return nil, err
	}
	same := map[string]bool{}
	for ref := range v.Refs {
		same[ref] = false
	}
	for ref, held := range current {
		object, shown := v.Refs[ref]
		same[ref] = shown && held.object == object && !held.symbolic
	}
	return same, nil
}
