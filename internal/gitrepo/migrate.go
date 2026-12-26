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
	relayedKey = "relay.enabled"
	hooksKey   = "core.hooksPath"
	hideKey    = "transfer.hideRefs"

	// Where the Bash server's work that the upstream lacks is kept.
	legacyPrefix = "refs/legacy/"
	// The Bash server's records of what the upstream holds and of what it was
	// still to publish.
	upstreamHeads = "refs/upstream/heads/"
	upstreamTags  = "refs/upstream/tags/"
	upstreamDolt  = "refs/upstream/dolt/"
	mirroredDolt  = "refs/mirrored/dolt/"
	intentsDir    = "publish-intents"
)

// hiddenRefs are what a switched repository shows no client.
var hiddenRefs = []string{"refs/legacy", "refs/relay", "refs/upstream"}

// Relayed reports whether git-relay serves the repository, and not the Bash
// scripts.
func (r *Repo) Relayed(ctx context.Context) (bool, error) {
	on, _, err := r.relayFlag(ctx)
	return on, err
}

// relayFlag reads relay.enabled from the repository's own config. It is set and
// off only where a SwitchOff stopped halfway.
func (r *Repo) relayFlag(ctx context.Context) (on, set bool, err error) {
	// git config answers "no" to a file it cannot read, which would hand a
	// switched repository to the Bash scripts.
	if _, err := os.ReadFile(r.configPath()); errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	} else if err != nil {
		return false, false, err
	}
	out, err := r.git(ctx, "config", "--file", r.configPath(), "--type=bool", "--get", relayedKey)
	if saidNo(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return out == "true\n", true, nil
}

// SwitchOn hands the repository to git-relay, whose pre-receive hook is in
// hooks, keeping under refs/legacy what the upstream lacks. It changes nothing
// when the upstream cannot be read.
func (r *Repo) SwitchOn(ctx context.Context, t Token, hooks string) error {
	// Git runs no hook where it finds none, and then takes every push.
	if info, err := os.Stat(filepath.Join(hooks, "pre-receive")); err != nil || info.Mode()&0o111 == 0 {
		return fmt.Errorf("there is no pre-receive hook in %s", hooks)
	}
	lock, err := r.locked(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()

	on, err := r.Relayed(ctx)
	if err != nil {
		return err
	}
	// A switched repository's refs are the upstream's: nothing to keep.
	if !on {
		upstream, err := r.Mirror(t).Fetch(ctx)
		if err != nil {
			return err
		}
		// Before the first refresh, which deletes what the upstream lacks.
		if upstream.Upstream != "" {
			if err := r.keepUnpublished(ctx); err != nil {
				return err
			}
		}
	}
	return r.configure(ctx, hooks)
}

// keepUnpublished copies under refs/legacy every branch, tag and Dolt ref that
// holds something the last fetch did not find upstream, in one transaction and
// over no ref.
func (r *Repo) keepUnpublished(ctx context.Context) error {
	local, err := r.refs(ctx, "refs/heads", "refs/tags", "refs/dolt")
	if err != nil {
		return err
	}
	held, err := r.heldRefs(ctx)
	if err != nil {
		return err
	}
	legacy, err := r.refs(ctx, strings.TrimSuffix(legacyPrefix, "/"))
	if err != nil {
		return err
	}
	onUpstream := map[string]bool{}
	for _, value := range held {
		onUpstream[value.object] = true
	}

	var creations strings.Builder
	for _, ref := range slices.Sorted(maps.Keys(local)) {
		object, name := local[ref].object, strings.TrimPrefix(ref, "refs/")
		var published bool
		if strings.HasPrefix(ref, tagPatternPrefix) {
			// A tag is its name and object: the upstream's must be the very same.
			published = held[relayPrefix+name].object == object
		} else if published, err = r.published(ctx, object, onUpstream); err != nil {
			return err
		}
		if published {
			continue
		}
		target, err := legacyName(legacy, name, object)
		if err != nil {
			return err
		}
		if target != "" {
			legacy[target] = refValue{object: object}
			fmt.Fprintf(&creations, "create %s %s\n", target, object)
		}
	}
	return r.updateRefs(ctx, creations.String())
}

// published reports whether the upstream has object, a ref's own or a commit
// behind one of the upstream's.
func (r *Repo) published(ctx context.Context, object string, onUpstream map[string]bool) (bool, error) {
	if onUpstream[object] {
		return true, nil
	}
	objectType, err := r.git(ctx, "cat-file", "-t", object)
	// rev-list would list nothing for a blob or a tree, as for a published commit.
	if err != nil || objectType != "commit\n" {
		return false, err
	}
	lacked, err := r.git(ctx, "rev-list", "--max-count=1", object, "--not", "--glob="+relayPrefix+"*")
	return err == nil && lacked == "", err
}

// legacyName is the ref under refs/legacy that is to keep object, which
// refs/<name> holds, or "" when one already does.
func legacyName(legacy map[string]refValue, name, object string) (string, error) {
	for _, target := range []string{legacyPrefix + name, legacyPrefix + object + "/" + name} {
		if legacy[target].object == object {
			return "", nil
		}
		if free(legacy, target) {
			return target, nil
		}
	}
	return "", fmt.Errorf("cannot keep refs/%s at %s: its names under refs/legacy are taken", name, object)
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

// configure makes the three settings of a switched repository, relay.enabled
// last: it must not be true while the Bash hooks would still run.
func (r *Repo) configure(ctx context.Context, hooks string) error {
	hidden, err := r.configValues(ctx, hideKey)
	if err != nil {
		return err
	}
	for _, ref := range hiddenRefs {
		if !slices.Contains(hidden, ref) {
			if err := r.config(ctx, "--add", hideKey, ref); err != nil {
				return err
			}
		}
	}
	if err := r.config(ctx, "--replace-all", hooksKey, hooks); err != nil {
		return err
	}
	return r.config(ctx, "--replace-all", relayedKey, "true")
}

// SwitchOff gives the repository back to the Bash scripts, with their records
// matching what the upstream holds now. It changes nothing when the upstream
// cannot be read, and keeps refs/legacy.
func (r *Repo) SwitchOff(ctx context.Context, t Token) error {
	lock, err := r.locked(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()

	on, set, err := r.relayFlag(ctx)
	if err != nil || !set {
		return err
	}
	// Once off, the Bash server may have taken pushes that a refresh would
	// delete: only the settings are left to remove.
	if on {
		if err := r.handBack(ctx, t); err != nil {
			return err
		}
		if err := r.config(ctx, "--replace-all", relayedKey, "false"); err != nil {
			return err
		}
	}
	return r.unconfigure(ctx)
}

// handBack refreshes a last time, records for the Bash scripts what the upstream
// holds and removes git-relay's own records.
func (r *Repo) handBack(ctx context.Context, t Token) error {
	if _, err := relay.Refresh(ctx, r.Mirror(t)); err != nil {
		return err
	}
	s, err := r.Snapshot(ctx)
	if err != nil {
		return err
	}
	// Without an upstream the Bash server records nothing about one.
	if s.Upstream != "" {
		if err := r.restoreBashRecords(ctx, s); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(filepath.Join(r.dir, intentsDir)); err != nil {
		return err
	}
	for _, path := range []string{r.outagePath(), r.refreshedPath()} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return r.dropRelayRefs(ctx)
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

func (r *Repo) dropRelayRefs(ctx context.Context) error {
	// for-each-ref lists no symbolic ref whose target is gone.
	if _, err := r.git(ctx, "update-ref", "--no-deref", "-d", relayHeadRef); err != nil {
		return err
	}
	held, err := r.refs(ctx, relayPrefix)
	if err != nil {
		return err
	}
	var deletions strings.Builder
	for ref := range held {
		fmt.Fprintf(&deletions, "delete %s\n", ref)
	}
	return r.updateRefs(ctx, deletions.String())
}

// unconfigure removes what configure made, core.hooksPath first: relay.enabled,
// off, marks the repository as not yet done until the end.
func (r *Repo) unconfigure(ctx context.Context) error {
	if err := r.unset(ctx, hooksKey); err != nil {
		return err
	}
	for _, ref := range hiddenRefs {
		if err := r.unset(ctx, hideKey, ref); err != nil {
			return err
		}
	}
	return r.unset(ctx, relayedKey)
}

// config changes the repository's own config.
func (r *Repo) config(ctx context.Context, args ...string) error {
	_, err := r.git(ctx, append([]string{"config", "--file", r.configPath()}, args...)...)
	return err
}

func (r *Repo) configValues(ctx context.Context, key string) ([]string, error) {
	out, err := r.git(ctx, "config", "--file", r.configPath(), "-z", "--get-all", key)
	if saidNo(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"), nil
}

// unset removes key, or only its values that are value.
func (r *Repo) unset(ctx context.Context, key string, value ...string) error {
	held, err := r.configValues(ctx, key)
	// Git fails to unset what is not there.
	if err != nil || len(held) == 0 || len(value) > 0 && !slices.Contains(held, value[0]) {
		return err
	}
	if len(value) > 0 {
		return r.config(ctx, "--fixed-value", "--unset-all", key, value[0])
	}
	return r.config(ctx, "--unset-all", key)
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
