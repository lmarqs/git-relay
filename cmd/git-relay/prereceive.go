package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/lmarqs/git-relay/internal/checks"
	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/publisher"
	"github.com/lmarqs/git-relay/internal/relay"
)

// preReceive is the pre-receive hook. Git runs it in the repository, with the
// ref updates of a push on standard input, and takes all of them or none.
func preReceive(ctx context.Context, s settings) int {
	lock := gitrepo.InheritedLock(".")
	name := servedName()
	repo, err := gitrepo.Open(".")
	if err != nil {
		return refuse("push", name, fault(ctx, name, "cannot open the repository", err))
	}
	if name == "" {
		name = fullName(repo)
	}
	updates, err := readUpdates(os.Stdin)
	if err != nil {
		return refuse("push", name, fault(ctx, name, "cannot read what is pushed", err))
	}
	snapshot, err := repo.Snapshot(ctx)
	if err != nil {
		return refuse("push", name, fault(ctx, name, "cannot read the repository", err))
	}
	if snapshot.Upstream != "" && lock == nil {
		return refuse("push", name, "takes pushes only through git-serve")
	}
	remote, err := gitrepo.RemoteOf(snapshot.Upstream)
	if err != nil {
		return refuse("push", name, err.Error())
	}
	actor := os.Getenv("GIT_ACTOR")
	refusal := relay.AcceptPush(ctx, name, remote, actor, snapshot, s.branchPrefix, updates, relay.PushDeps{
		Commits:    repo.Commits(),
		Ask:        askPolicy(s),
		RunChecks:  runChecks(s, repo.Path()),
		CheckNames: checkNames(s),
		// git-receive-pack holds lock's open file too, so the lock outlasts this
		// hook, as relay.PushDeps.Lock requires: neither unlock nor close it.
		Lock: func(ctx context.Context) (map[string]string, error) {
			err := lock.Lock(ctx)
			if errors.Is(err, gitrepo.ErrLocked) {
				return nil, err
			}
			if err != nil {
				return nil, errors.New(fault(ctx, name, "cannot lock the repository", err))
			}
			installed, err := repo.Installed(ctx)
			if err != nil {
				return nil, errors.New(fault(ctx, name, "cannot read the repository", err))
			}
			return installed, nil
		},
		Publish:    publish(s, repo, name, snapshot.Upstream),
		MarkOutage: func() { markOutage(repo, name) },
	})
	if refusal != "" {
		// AcceptPush has filtered it, and alone may say that a ref moved.
		fmt.Fprintln(os.Stderr, refusal)
		return 1
	}
	return 0
}

// servedName is the name serve found the repository by, "" without serve.
func servedName() string {
	name := os.Getenv(servedRepo)
	// A check may push into another repository, whose hook would take the name.
	os.Unsetenv(servedRepo)
	return name
}

// runChecks runs every configured check in the repository at repoPath, in the
// order of the settings. One that fails ends them.
func runChecks(s settings, repoPath string) relay.RunChecks {
	return func(ctx context.Context, r relay.Request) (map[string][]relay.Finding, error) {
		found := map[string][]relay.Finding{}
		for _, check := range s.checks {
			findings, err := checks.Run(ctx, check, repoPath, checkEnvironment(r))
			if err != nil {
				return nil, err
			}
			found[check.Name] = findings
		}
		return found, nil
	}
}

// checkEnvironment is what a check is told of the ref it looks at.
func checkEnvironment(r relay.Request) []string {
	return []string{
		"GIT_RELAY_REPO=" + r.Repo,
		"GIT_RELAY_ACTOR=" + r.Actor,
		"GIT_RELAY_KIND=" + r.Kind,
		"GIT_RELAY_NAME=" + r.Name,
		"GIT_RELAY_TARGET=" + r.Target,
		"GIT_RELAY_ACTION=" + r.Action,
		"GIT_RELAY_REVISIONS=" + r.Revisions,
	}
}

// readUpdates reads "old new ref" lines. An all-zero ID stands for no object.
func readUpdates(input io.Reader) ([]relay.Update, error) {
	text, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	var updates []relay.Update
	for line := range strings.Lines(string(text)) {
		// Not strings.Fields: a ref name may hold what Unicode counts as a space.
		fields := strings.Split(strings.TrimSuffix(line, "\n"), " ")
		if len(fields) != 3 {
			return nil, fmt.Errorf("unexpected ref update %q", line)
		}
		updates = append(updates, relay.Update{Ref: fields[2], Old: objectOrNone(fields[0]), New: objectOrNone(fields[1])})
	}
	return updates, nil
}

func objectOrNone(id string) string {
	if strings.Trim(id, "0") == "" {
		return ""
	}
	return id
}

// publish lets the daemon read the objects of the push, then asks it to send
// them to the upstream.
func publish(s settings, repo *gitrepo.Repo, name, upstream string) relay.Publish {
	return func(ctx context.Context, publications []relay.Publication) (relay.Outcome, error) {
		quarantine, err := lentObjects(repo.Path(), os.Getenv("GIT_QUARANTINE_PATH"), publications)
		if err != nil {
			why := fault(ctx, name, "cannot lend the push to the publisher daemon", err)
			return relay.Outcome{}, fmt.Errorf("%w: %s", relay.ErrNotSent, why)
		}
		session := publisher.Session{Repo: repo.Path(), URL: upstream, Quarantine: quarantine}
		outcome, err := publisher.Client{Socket: s.socket}.Publish(session)(ctx, publications)
		if err != nil {
			why := err.Error()
			if !errors.As(err, new(publisher.AnswerError)) {
				why = fault(ctx, name, "the publisher daemon gave no answer", err)
			}
			refuse("push", name, why)
		}
		return outcome, err
	}
}

// markOutage remembers that the upstream could not be reached. The client, whose
// push is refused anyway, is not told when it cannot.
func markOutage(repo *gitrepo.Repo, name string) {
	if err := repo.MarkOutage(time.Now()); err != nil {
		logBriefly("cannot record the outage of " + name + ": " + err.Error())
	}
}

// lentObjects returns the directory whose objects the daemon is lent beside the
// repository's own: the quarantine of the push, shared with its group. Git makes
// none for a push that only deletes, which brings no object.
func lentObjects(repoPath, quarantine string, publications []relay.Publication) (string, error) {
	brings := func(p relay.Publication) bool { return p.New != "" }
	if quarantine == "" && !slices.ContainsFunc(publications, brings) {
		return filepath.Join(repoPath, "objects"), nil
	}
	return shareWithGroup(quarantine)
}

// shareWithGroup lets the daemon, which is in the git group, read the objects in
// quarantine, as chmod -R g+rX would: Git makes the directory closed to all but
// its owner. It returns the directory's absolute path.
func shareWithGroup(quarantine string) (string, error) {
	if quarantine == "" {
		return "", errors.New("GIT_QUARANTINE_PATH is not set")
	}
	dir, err := filepath.Abs(quarantine)
	if err != nil {
		return "", err
	}
	return dir, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		// A link's mode is its target's, which may be anything.
		if err != nil || entry.Type()&fs.ModeSymlink != 0 {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := info.Mode() | 0o040
		if info.IsDir() || info.Mode()&0o111 != 0 {
			mode |= 0o010
		}
		return os.Chmod(path, mode)
	})
}
