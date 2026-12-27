package gitrepo

// A repository moves between the Bash server and git-relay one at a time, and
// back. Every step leaves a state that running the switch again completes.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lmarqs/git-relay/internal/relay"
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

// SwitchOn hands the repository to git-relay. Where it has an upstream, it
// keeps under refs/legacy, and returns, what a refresh or SwitchOff would
// delete and the upstream lacks. On a switched repository it does so again, for
// what an older server has put there since, and returns what it has copied now.
// It hands nothing over when the upstream cannot be read, or is a host that
// git-relay has no login for. It takes the repository's lock; its caller holds
// the settings lock.
func (r *Repo) SwitchOn(ctx context.Context, logIn LogIn) ([]Kept, error) {
	lock, err := r.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer lock.Close()

	// Git keeps no ref below another, so legacyName would look for a free name
	// for ever.
	root := strings.TrimSuffix(legacyPrefix, "/")
	at, err := r.refs(ctx, root)
	if err != nil {
		return nil, err
	}
	if _, taken := at[root]; taken {
		return nil, fmt.Errorf("%s is a ref, so nothing can be kept below it: rename or delete it first", root)
	}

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
		if err := r.checkLogin(ctx, url, logIn); err != nil {
			return nil, err
		}
		keep := r.keepBeforeMirroring
		if switched {
			keep = r.keepAgain
		}
		if kept, err = keep(ctx, logIn); err != nil {
			return nil, err
		}
	}
	if switched {
		return kept, nil
	}
	return kept, r.config(ctx, "--replace-all", relayedKey, "true")
}

// checkLogin refuses an upstream that no push could reach. Its error does not
// quote url, which may hold a password.
func (r *Repo) checkLogin(caller context.Context, url string, logIn LogIn) error {
	// Only tests have an upstream on the server itself.
	if filepath.IsAbs(url) || strings.HasPrefix(url, "file://") {
		return nil
	}
	// The caller holds the settings lock, which every request on the server needs.
	ctx, cancel := r.withTimeout(caller, r.fetchTimeout)
	defer cancel()
	login, err := loginFor(ctx, url, logIn)
	if err != nil {
		return err
	}
	if login.Host == "" {
		return errors.New("git-relay has no login for the address in remote.github.url, so it could not push there")
	}
	return nil
}

func (r *Repo) keepBeforeMirroring(ctx context.Context, logIn LogIn) ([]Kept, error) {
	// Before the first fetch, which takes these names for its own records.
	taken, err := r.keep(ctx, func(string, string) bool { return false }, relayPrefix)
	if err != nil {
		return nil, err
	}
	upstream, err := r.Mirror(logIn).Fetch(ctx)
	if err != nil {
		return nil, err
	}
	// Before the first refresh, which deletes what the upstream lacks.
	unpublished, err := r.keepUnpublished(ctx, upstream.Holds)
	return append(taken, unpublished...), err
}

// keepAgain keeps what a switched repository holds that the upstream neither has
// now nor had when git-relay last fetched it, and that the Bash publisher did not
// push, then refreshes, so that the refs and that record agree the next time.
func (r *Repo) keepAgain(ctx context.Context, logIn LogIn) ([]Kept, error) {
	mirrored, err := r.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	upstream, err := r.Mirror(logIn).Fetch(ctx)
	if err != nil {
		return nil, err
	}
	kept, err := r.keepUnpublished(ctx, func(ref, object string) bool {
		return mirrored.Holds(ref, object) || upstream.Holds(ref, object) || r.published(ref, object)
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
// over no ref. In the same transaction it removes a ref named as one of namespaces
// is. It leaves the publisher's queue as it is, which the Bash server needs
// whole should the switch stop halfway.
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
			continue
		}
		target, there := legacyName(legacy, strings.TrimPrefix(ref, "refs/"), object)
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
func legacyName(legacy map[string]refValue, name, object string) (target string, held bool) {
	target = legacyPrefix + name
	// Each ref under refs/legacy takes few of these names, so one is left.
	for n := 1; ; n++ {
		if legacy[target].object == object {
			return target, true
		}
		if free(legacy, target) {
			return target, false
		}
		dir := object
		if n > 1 {
			dir = fmt.Sprintf("%s-%d", object, n)
		}
		target = legacyPrefix + dir + "/" + name
	}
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
// nothing when it cannot be read. It keeps refs/legacy. The publisher's next run
// pushes what it finds queued, which the upstream has already, and writes the
// receipts. It takes the repository's lock; its caller holds the settings lock.
func (r *Repo) SwitchOff(ctx context.Context, logIn LogIn) error {
	lock, err := r.Lock(ctx)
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
		if err := r.handBack(ctx, logIn); err != nil {
			return err
		}
	}
	// Last, so that a SwitchOff that stopped halfway is run again.
	return r.config(ctx, "--unset-all", relayedKey)
}

// handBack refreshes a last time, records for the Bash scripts what the upstream
// holds, and removes git-relay's own records and what the Bash server had still
// to publish of its Dolt and tag refs.
func (r *Repo) handBack(ctx context.Context, logIn LogIn) error {
	if _, err := relay.Refresh(ctx, r.Mirror(logIn)); err != nil {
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
	return r.drop(ctx, relayPrefix)
}

// restoreBashRecords makes refs/upstream and refs/mirrored what git-sync would
// have recorded of s, and queues exactly the worker branches s has, in place of
// what the Bash server had still to publish.
func (r *Repo) restoreBashRecords(ctx context.Context, s relay.Snapshot) error {
	want := map[string]string{}
	for name, object := range s.Heads {
		want[upstreamHeads+name] = object
	}
	for name, object := range s.Tags {
		want[upstreamTags+name] = object
	}
	for name, object := range s.Agents {
		want[queuedHeads+name] = object
	}
	for ref, object := range relay.ViewOf(s).Refs {
		// git-sync takes over a Dolt ref only where it holds what was mirrored.
		if name, dolt := strings.CutPrefix(ref, doltPatternPrefix); dolt {
			want[upstreamDolt+name], want[mirroredDolt+name] = object, object
		}
	}
	current, err := r.refs(ctx, upstreamHeads, upstreamTags, upstreamDolt, mirroredDolt, queuePrefix)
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

// Compare says of every branch, tag and Dolt ref that the repository or v has
// whether Install would leave it as it is. The caller holds the repository's lock.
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
