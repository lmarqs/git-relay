---
description: What git-relay is, what it trusts, how a fetch and a push go through it, and what a server needs to run it.
audience: Whoever decides whether to run git-relay or changes it. Knows Git, SSH and GitHub Apps.
---
# Architecture

git-relay is a Git server over SSH that stands in front of GitHub, so that its clients need no GitHub credential. It
vets what they push and, for a repository on GitHub, accepts a push only once GitHub holds it: a branch `fix` pushed to
git-relay is `agents/fix` on GitHub. The server holds the key of a GitHub App. Before you give it one, read
[what the key is and is not protected from](decisions/only-the-publisher-daemon-holds-the-app-key.md).

git-relay is young, private for now and used by one server. It can run beside the older Bash server of lmarqs/worker,
taking repositories over from it one at a time:

- A repository is git-relay's once `git-relay switch OWNER/REPO on` has run.
- `serve` hands every request that opens no switched repository, a login without a command included, to the Bash
  server's `git-serve`.
- `sync` without a repository always runs the Bash `git-sync`, which skips switched repositories, and exits 1 if it
  cannot, although the switched ones are still refreshed. `sync OWNER/REPO` of a switched repository, spelled as its
  directory is, runs no Bash script.

So a server without the Bash server serves only switched repositories, and `sync` there needs a switched repository's
name to exit 0.

Below, a repository's *upstream* is the repository its `remote.github.url` names. A repository may have none; it then
publishes nothing. Unless it says otherwise, the rest of this page is about switched repositories.

Dolt, a versioned database, can sync through a Git repository, keeping its data under `refs/dolt/`; `bd`, the Beads
issue tracker, syncs this way. In a repository with an upstream, git-relay carries such a ref only once
`git-relay policy` has opted it in.

## Decisions stay apart from connections

| Package | What it holds |
|---|---|
| `internal/relay` | The decisions: who may push what, how refs map to the upstream's, what is vetted. No I/O |
| `internal/gitrepo` | One bare repository, through system Git: refs, locks, refresh, switching, policy |
| `internal/publisher` | The daemon that pushes upstream, and the client that asks it |
| `internal/githubapp` | The App's key turned into tokens for one repository |
| `internal/gitleaks` | The secret scan |
| `internal/sshcmd` | The SSH command, parsed and handed to `git-shell` |
| `internal/relaytest` | Test fixtures and the end-to-end tests |
| `cmd/git-relay` | The commands and settings; wires the connections to the decisions |

Two tests enforce the separation: `internal/relay` imports only a short list of standard packages (`TestImports`), and
apart from `cmd` and `internal/relaytest` no package imports another of this module except `internal/relay`
(`TestOnlyCmdImportsConnections`).

## Two users run it

| Process | User | Started by |
|---|---|---|
| `git-serve`, then `git-shell`, `upload-pack` or `receive-pack`, the `pre-receive` hook, gitleaks | `git` | `sshd`, for each request |
| `git-relay publisher`, the daemon | `git-relay`, group `git` | systemd |

The hook and `git-serve` reach the daemon over a Unix socket that group `git` may open. The daemon gets the App's key
on standard input, from a file systemd opens for it, and `git` never reads it.

## A push reaches GitHub before the server accepts it

```
git push, over SSH
 sshd -> git-serve                                         user git
   1. share the settings lock
   2. lock the repository, refresh it from the upstream, unlock
        upstream unreachable -> "cannot reach the upstream; try again later"
   3. git-shell -> git receive-pack: objects go to quarantine
   4. pre-receive hook: judge every ref, then vet its new commits
        a rule broken -> refused, saying why
   5. lock the repository; do its refs still fit the push?
        no -> "the upstream changed (non-fast-forward); fetch, merge and push again"
   6. ask the daemon ------------------------------->     daemon, user git-relay
                                                           check the request, get a token,
                                                           git push --atomic, a lease on each ref
        <- accepted
        <- moved        "the upstream changed (non-fast-forward); ..."
        <- refused      "the upstream refused it: ..."
        <- unreachable  "the upstream did not confirm the push; push again later"
   7. accepted: receive-pack updates the refs and exits; the repository lock is free
```

The hook takes or refuses a push as a whole: one refused ref refuses every ref, and publishing to the upstream is
atomic. The server's own refs are updated after that, by `receive-pack`, which updates them all or none only for a
client that pushes with `--atomic`. Otherwise one update can fail while the others stay:

- Without an upstream, one push of the new branches `foo` and `foo/bar` passes the hook, and Git creates only one of
  them.
- With an upstream, the hook has checked that every ref still fits, so a failure takes something it cannot see, such as
  a stale `.lock` file. The upstream then holds every pushed ref, `--atomic` or not, although the client is told that an
  update failed. A later refresh copies them to the server, and is refused for as long as the cause remains.

An unconfirmed push may have reached the upstream all the same; the next refresh then shows it. Without an upstream
nothing is published: a push that passes step 4 goes straight to the server's ref updates.

A fetch is steps 1 and 2 followed by `git upload-pack`. The refresh asks the daemon for a read token, so a github.com
upstream needs the daemon running for fetches too. A refresh that fails refuses the request; the server never serves
an older copy ([why](decisions/writes-go-through-to-github-with-no-offline-fallback.md)).

After a recorded outage, requests for that repository are refused for 30 seconds without trying the upstream again. An
outage is recorded when `git ls-remote` or `git fetch` of the upstream fails, when GitHub cannot be reached for a token,
when a refresh runs out of time and when the upstream does not confirm a push. A refresh that gets no token for any
other reason, such as a daemon that is not running, answers `cannot reach the upstream` too but records no outage, so
the next request tries at once.

A refresh makes the branches, tags and opted-in Dolt refs equal the upstream's, with `agents/<branch>` shown as
`<branch>` unless the upstream has a branch that `<branch>` would collide with. A repository with an upstream shows
clients no other ref. No switched repository answers `git archive`.

`git-serve` gives Git its hook for each request through the environment (`core.hooksPath`), and refuses a push unless
that hook is this same program. The one setting git-relay adds to a repository's `config` is `relay.enabled`.

## Every key reads everything and pushes by its actor's rules

Access is all or nothing: every SSH key that may log in as `git` can fetch every repository on the server. git-relay
has no per-repository permissions.

Pushing depends on `GIT_ACTOR`, set by the key's `authorized_keys` line. It must start with `user-` or `worker-`;
anything else cannot push.

| Repository | `worker-` | `user-` |
|---|---|---|
| With an upstream | Creates or fast-forwards branches that are not the upstream's own; creates or replaces opted-in Dolt refs. No tags, no deletions | The same |
| Without an upstream | Creates or fast-forwards branches other than the default one. No tags, no deletions | Anything Git allows, not vetted |

No pushed branch belongs to one key: any pusher may fast-forward a branch another pushed.

Every other push is vetted. The pushed object itself must be a commit, and on a Dolt ref one with a `manifest` file at
its root. The commits vetted are those the upstream's branches lack (without an upstream, those no ref holds); an update
of a Dolt ref also leaves out what that ref already holds upstream. In those commits:

- no commit has more than two parents;
- no protected path changes, a merge counting only where it differs from a clean merge of its parents. `git-relay
  policy` sets these for each repository; until it does, `.github` is the only one;
- no blob that Git's object walk lists as new is over 5 MiB, or 100 MiB on a Dolt ref, so a new path that reuses a
  large file of the commit it builds on passes;
- gitleaks finds no secret, ignoring `gitleaks:allow` marks. A scanner that is missing, fails or takes over 5 minutes
  refuses the push.

One push publishes at most 100 refs.

Vetting does not review code. The secret scan reads the diffs `git log` prints, which have no text for a binary file. A
branch published as `agents/<branch>` starts whatever workflows the repository already runs on pushes to it.

## Commands

The binary is linked under the names `git-serve` and `pre-receive`, which stand for `serve` and `pre-receive`.

| Command | What it does |
|---|---|
| `git-relay serve` | The forced command of every SSH key |
| `git-relay pre-receive` | The hook: judges, vets and publishes a push |
| `git-relay publisher` | The daemon |
| `git-relay sync [OWNER/REPO]` | Refreshes one switched repository, or all. Runs the Bash `git-sync` when given no repository, or one not switched |
| `git-relay switch OWNER/REPO on\|off` | Takes a repository over from the Bash server, or hands it back |
| `git-relay status OWNER/REPO` | Prints a switched repository's policy, last refresh and, with an upstream, whether each ref matches it. An upstream it cannot reach makes it warn on stderr, compare with the last fetch and exit 0 |
| `git-relay policy OWNER/REPO [--add REF]... [--remove REF]...` | Opts Dolt refs in or out; `policy` needs at least one flag. `--add` takes a ref under `refs/dolt/`; one ending in `/` covers all below it |
| `git-relay policy OWNER/REPO [--protect PATH]... [--unprotect PATH]...` | Sets the files and directories a push may not change. A path is matched in its exact case, and where Git stores it: what a symbolic link there points to is not. Unprotecting `.github` lifts that rule. GitHub itself still refuses changes to `.github/workflows`, because git-relay never asks for the App's Workflows permission, but takes others, such as actions that workflows run with the repository's secrets |

Run `sync`, `switch`, `status` and `policy` as `git`, which owns the repositories.

## Settings come from one file

`sshd`, Git and systemd each start git-relay with an environment of their own, so every command reads
`/etc/git-relay/config`, or the file whose absolute path `GIT_RELAY_CONFIG` holds. A missing file, one that sets
nothing, an unknown setting and a value that does not parse each stop every command. The file has the format of Git's
own config:

```ini
[relay]
    root = /srv/git
[publisher "credentials.github"]
    appId = 123456
```

| Setting | Default | Meaning |
|---|---|---|
| `relay.root` | `/srv/git` | Where the repositories are |
| `relay.hooks` | `/usr/local/share/git-relay-hooks` | Directory of the `pre-receive` link |
| `relay.gitleaks` | `/usr/local/bin/gitleaks` | The secret scanner: a path, or a name on `PATH` |
| `relay.gitShell` | `git-shell` | What `serve` hands a request to: a path, or a name on `PATH` |
| `relay.fetchTimeout` | `30s` | Limit of a refresh's fetch |
| `publisher.socket` | `/run/git-relay/publisher.sock` | The daemon's socket |
| `publisher.state` | `/var/lib/git-relay` | The daemon's own directory. The unit creates the default one and lets the daemon write only there: for another under `/var/lib`, change `StateDirectory=` too; elsewhere, create it, owned by `git-relay`, and add `ReadWritePaths=` |
| `publisher.credentials.github.appId` | empty | The App's ID. Empty, with an empty key, means no App |
| `publisher.pushTimeout` | `120s` | Limit of a publish, waiting included |
| `publisher.protocols` | empty | `https:file` lets the daemon push to `file://`, for tests |
| `bash.serve` | `/usr/local/bin/git-serve-bash` | The Bash server's `git-serve` |
| `bash.sync` | `/usr/local/bin/git-sync` | The Bash server's `git-sync`: a path, or a name on `PATH` |
| `bash.publisherState` | `/var/lib/git-publish` | Where the Bash publisher keeps its receipts |

Every process must read the same file, so set `GIT_RELAY_CONFIG`, if at all, both for `sshd` (`SetEnv`) and in the
daemon's unit (`Environment=`).

Paths are absolute, except for a program's name where the table allows it. `git` and `git-relay` must be able to read
the file, and only root to write it: it names the programs a request runs. The daemon reads it when it starts, the other
commands each time they run.

The file holds no secret, and no setting names the App's key: `git` can point the daemon's Git at any file the daemon
may read, so systemd opens the key and the daemon reads it from standard input.

Who is pushing is not a setting: `sshd` puts it in `GIT_ACTOR` for each key. `sshd` must accept neither `GIT_ACTOR` nor
`GIT_RELAY_CONFIG` from clients (`AcceptEnv`). The Bash server's scripts get `GIT_ROOT`, `GITLEAKS`, `GIT_SHELL`,
`GIT_SYNC` and `PUBLISH_STATE` from git-relay when it runs them.

## What git-relay keeps on disk

In each switched repository:

| Ref or file | What it is |
|---|---|
| `relay.enabled` in `config` | The repository is git-relay's |
| `refs/relay/*` | The upstream's refs as last fetched |
| `refs/legacy/*` | What `switch on` found on the server and not in the upstream. `switch off` leaves it |
| `publish-policy` | The Dolt patterns, shared with the Bash server, and the protected paths, which that server ignores: it refuses `.github/` to `worker-*` keys and protects nothing else |
| `relay-refreshed`, `relay-outage` | Times of the last refresh and of the last failure to reach the upstream |
| `git-sync.lock` | The repository lock |

Outside them: `<root>/.relay-settings.lock`, and the daemon's state directory, where each push is staged.

`switch off` on a repository with an upstream needs the upstream reachable, as `switch on` does. It writes what the
Bash server reads: `refs/upstream/*` and `refs/mirrored/dolt/*` (what the upstream has), and `refs/vetted/heads/*` (the
upstream's `agents/*` branches, replacing what was queued to publish). It removes `publish-intents/`, `refs/relay/*` and
the two time files.

## Two locks keep requests and changes apart

Both are `flock` locks, shared with the Bash scripts. Take the settings lock first, never while holding a repository's.

| Lock | Held shared | Held alone |
|---|---|---|
| Settings, `<root>/.relay-settings.lock`, one for the server | To serve, sync or print status. `serve` passes it to `git-shell`, so it lasts until the request and what it started have ended | By `switch` and `policy`, which wait up to 5 minutes for every request on the server to end, then give up, changing nothing |
| Repository, `<repo>/git-sync.lock` | By Bash scripts that only read | To refresh, publish, switch, edit the policy or compare in `status`. Waits up to 150 s |

For a push, `serve` passes the open lock file on to `receive-pack` and the hook. The hook locks it just before
publishing, and it stays locked until `receive-pack` has updated the refs and ended, so no refresh runs between the
upstream's change and the server's.

## What a server needs

- Git with `git-shell` and `git log --diff-merges=remerge`, and OpenSSH.
- gitleaks with its `git` subcommand, at `/usr/local/bin/gitleaks` or where `relay.gitleaks` says.
- A user `git` whose shell is `git-shell` and whose home is `relay.root`, and a user `git-relay` in group `git`, which
  must be able to read the repositories.
- `sshd` with `ForceCommand git-serve` for `git`, and `PermitUserEnvironment GIT_ACTOR`. Each key's line reads
  `restrict,environment="GIT_ACTOR=user-NAME" ssh-ed25519 ...`. The forced command is what applies git-relay's rules.
- Links to the binary at `/usr/local/bin/git-relay`: `git-shell-commands/git-serve` in `relay.root`, and `pre-receive`
  in `relay.hooks`.
- The unit in [`systemd/`](../systemd/git-relay-publisher.service), with `/etc/git-relay/key.pem`, readable by root
  only, and the App's ID as `publisher.credentials.github.appId` in `/etc/git-relay/config`. Without an App, `key.pem`
  must exist and be empty, and the ID is left out.
- A GitHub App with **Contents: Read and write**, installed on the repositories served. git-relay's tokens ask for
  nothing else but Metadata: Read, so give the App no other permission.
- Each repository, created as `git`: bare, at `<root>/OWNER/REPO.git`, with `remote.github.url` set to an `https`
  URL without credentials if it has an upstream, then `git-relay switch OWNER/REPO on`. For one with an upstream, that
  needs the upstream reachable and, on github.com, the daemon running. A repository not switched is served by the Bash
  server's `git-serve`.

Some refusals say `rerun mise run git-server:up`. That and the other `mise run git-server:` tasks belong to
lmarqs/worker, which installs its server with them.

## Build and test

```sh
mise install
mise run check                    # cook check, gofmt, go vet, go test
mise run test:beads               # bd sync against a relay; needs bd 1.4.0 installed with mise
mise run build                    # writes dist/git-relay
```

`mise install` provides Go, gitleaks, jq, uutils coreutils and the release tools. The tests also take from the system `bash`, `git` with
`git-shell` and `openssl`; on Linux `flock`, `timeout`, `sha256sum` and `sha1sum`; on macOS
[`tests/bin`](../tests/bin) stands in for those four and needs `perl`. The tests open Unix sockets, which some command
sandboxes refuse.

No check here runs git-relay as its two users. lmarqs/worker's `test:relay-users` does, for the git-relay built in
that repository. The Bash scripts the tests run are
[copies of that project's](../internal/relaytest/testdata/bash-server/README.md).

## Why it is built this way

- [Writes go through to GitHub, with no offline fallback](decisions/writes-go-through-to-github-with-no-offline-fallback.md)
- [git-relay runs system Git](decisions/git-relay-runs-system-git.md)
- [Only the publisher daemon holds the App key](decisions/only-the-publisher-daemon-holds-the-app-key.md)
