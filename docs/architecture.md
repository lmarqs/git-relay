---
description: What git-relay is, what it trusts, how a fetch and a push go through it, and what a server needs to run it.
audience: Whoever decides whether to run git-relay or changes it. Knows Git, SSH and GitHub Apps.
---
# Architecture

git-relay is a Git server over SSH that stands in front of GitHub, so that its clients need no GitHub credential. It
vets what they push and, for a repository on GitHub, accepts a push only once GitHub holds it: a branch `fix` pushed to
git-relay is `agents/fix` on GitHub. The server holds the key of a GitHub App. Before you give it one, read
[what the key is and is not protected from](decisions/only-the-publisher-daemon-holds-the-app-key.md).

git-relay is young and used by one server. It serves every repository under its root, and
[adds one from GitHub](features/fetching.md#a-repository-that-is-not-on-the-server) when a client first names it and
the policy allows it.

Below, a repository's *upstream* is the repository its `remote.github.url` names. A repository may have none; it then
publishes nothing.

Dolt, a versioned database, can sync through a Git repository, keeping its data under `refs/dolt/`; `bd`, the Beads
issue tracker, syncs this way. git-relay carries these refs beside branches and tags.

Who may fetch and push, and what a push may hold, is [the owner's policy](decisions/the-owners-policy-decides.md):
git-relay has no rule of its own on it, and refuses everything on a server without a policy.

## Decisions stay apart from connections

| Package | What it holds |
|---|---|
| `internal/relay` | What git-relay itself decides: what cannot be pushed, how refs map to the upstream's, which commits are new, what the policy is told. No I/O |
| `internal/gitrepo` | One bare repository, through system Git: refs, locks, refresh, the commits and files of a push |
| `internal/policy` | The owner's Rego files: loaded, tested and asked. `openapi.yaml`, the definition of the facts. The only package that imports OPA |
| `internal/checks` | The owner's check programs, run and read |
| `internal/publisher` | The daemon that pushes upstream, and the client that asks it |
| `internal/githubapp` | The App's key turned into logins for one repository. The only package that knows GitHub's host and API |
| `internal/sshcmd` | The SSH command, parsed and handed to `git-shell` |
| `internal/relaytest` | Test fixtures and the end-to-end tests |
| `cmd/git-relay` | The commands and settings; wires the connections to the decisions |

Tests enforce the separation: `internal/relay` imports only a short list of standard packages (`TestImports`), and
apart from `cmd` and `internal/relaytest` no package imports another of this module except `internal/relay`
(`TestOnlyCmdImportsConnections`).

## Two users run it

| Process | User | Started by |
|---|---|---|
| `git-serve`, then `git-shell`, `upload-pack` or `receive-pack`, the `pre-receive` hook, the checks | `git` | `sshd`, for each request |
| `git-relay publisher`, the daemon | `git-relay`, group `git` | systemd |

The hook and `git-serve` reach the daemon over a Unix socket that group `git` may open. The daemon gets the App's key
on standard input, from a file systemd opens for it, and `git` never reads it.

## A push reaches GitHub before the server accepts it

```
git push, over SSH
 sshd -> git-serve                                         user git
   1. ask the policy's repos/ whether the key may push here
        not on the server -> add it, if the App reaches it
   2. lock the repository, refresh it from the upstream, unlock
        upstream unreachable -> "cannot reach the upstream; try again later"
   3. git-shell -> git receive-pack: objects go to quarantine
   4. pre-receive hook:
        refuse what cannot work
        for each ref: gather the facts, run the checks,
        ask branches/, tags/ or dolt/
        a reason to refuse any ref -> the whole push is refused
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
client that pushes with `--atomic`. Otherwise one update can fail while the others stay, for something the hook cannot
see, such as a stale `.lock` file or, without an upstream, another push to the same ref meanwhile. With an upstream, the
upstream then holds every pushed ref, `--atomic` or not, although the client is told that an update failed. A later
refresh copies them to the server, and is refused for as long as the cause remains.

An unconfirmed push may have reached the upstream all the same; the next refresh then shows it. Without an upstream
nothing is published: a push that passes step 4 goes straight to the server's ref updates. `serve` names the
repository to the hook, which can then name it in a refusal even when it cannot open it.

A repository that is not on the server is made in a directory `.adding-*` in the root, refreshed there, and renamed into
place.

A fetch is steps 1 and 2 followed by `git upload-pack`. The refresh asks the daemon for a read login, so an `https`
upstream needs the daemon running for fetches too. Git offers a login to the host it names and to no other. A refresh
that fails refuses the request; the server never serves an older copy
([why](decisions/writes-go-through-to-github-with-no-offline-fallback.md)).

When git-relay finds the upstream unreachable, it refuses requests for that repository for 30 seconds without trying
again. Some failures on the server itself, such as a daemon that is not running, show the client the same message but
start no pause: the next request tries at once.

A refresh makes the branches, tags and Dolt refs equal the upstream's, with an upstream branch below
`relay.branchPrefix` shown without it, unless the upstream has a branch that the shorter name would collide with. A
repository with an upstream shows clients no other ref.

Git finds the `pre-receive` hook in `/usr/local/lib/git-relay/hooks`, one directory for all repositories, which
[root owns](interfaces/configuration.md). `pre-receive` there is a link to git-relay. For each request, `git-serve`
gives Git that directory through the environment (`core.hooksPath`), which goes before the repository's `config`. Git
takes every push where it finds no hook, so `git-serve` first checks that the link leads to its own program and that it
can run it. Otherwise it refuses the push, and syslog gets the command that repairs the link.

A hook file in a repository, or in a directory that its `config` names, does not run: neither for a push nor for the
Git commands that git-relay runs itself, such as the fetch of a refresh.

From version 2.54, Git also runs hooks that a repository's `config` defines as commands (`hook.NAME.command` and
`hook.NAME.event`). git-relay does not stop them, because no one setting of Git's does. They run as `git`, on pushes and
refreshes, beside the `pre-receive` hook: they cannot replace it or lift its refusal. Clients cannot write to a `config`,
but a repository that you copy onto the server brings its own. `git -C REPO.git config --get-regexp '^hook\.'` lists
what it defines.

## The policy is asked about each request and each ref

The policy directory holds one folder for each question: `repos/` for every fetch and push, `branches/`, `tags/` and
`dolt/` for each pushed ref of that kind, and `lib/` for what they share. An answer is a set of reasons to refuse.
[The policy page](interfaces/policy.md) defines the folders and answers, and
[`openapi.yaml`](../internal/policy/openapi.yaml) the facts. The program holds that file: it loads the policy against it
and checks each input with it, and refuses the request when one does not fit.

In outline, `repos/` is told the repository and where its upstream is, the key's name, whether it fetches or pushes, and
whether the server has the repository already. The other folders are told the same of the repository and the key, what
the push does to which ref, the commits it brings and which are new, the files the new ones change, and what each
[check](interfaces/checks.md) found.

New commits are those no branch of the upstream holds; without an upstream, those no branch of the repository holds. An
update of a Dolt ref also leaves out what that ref already held. Tags and other Dolt refs do not count, so what only
they hold is new to a branch. For a branch, the files also include what merging it into the default branch would change:
the upstream's, as of the last fetch, or without an upstream the repository's own.

[Some things are refused whatever the policy says](features/pushing.md#refused-whatever-the-policy-says). git-relay
does not review code, and a branch published to GitHub starts whatever workflows the repository already runs on pushes
to it. GitHub refuses changes to `.github/workflows`, because git-relay never asks for the App's Workflows permission,
but takes others, such as actions that workflows run with the repository's secrets.

The daemon judges none of this: it
[checks the shape of a request](decisions/only-the-publisher-daemon-holds-the-app-key.md#what-it-does-not-protect-against),
not who pushes what.

## What runs as `git` is not held back

The policy, the checks and the hook stand between clients and the repositories. They do not hold back code that already
runs as `git`, whatever let it in: `git` owns the repositories, so such code can change any ref on the server without a
push, and no hook runs. Clients then fetch what nobody vetted. With an upstream, the next refresh resets the branches,
tags and Dolt refs to the upstream's. Without one, the change stays.

Such code can also ask the daemon to push to GitHub:
[what the daemon does not protect against](decisions/only-the-publisher-daemon-holds-the-app-key.md#what-it-does-not-protect-against)
says how far that goes.

## Programs, settings and keys

The binary is linked under the names `git-serve` and `pre-receive`, which stand for `serve` and `pre-receive`.
[The command line](interfaces/command-line.md) lists the commands, and [Configuration](interfaces/configuration.md) the
settings.

`sshd`, Git and systemd each start git-relay with an environment of their own, so every process reads one file,
`/etc/git-relay/config` or the one `GIT_RELAY_CONFIG` names. The daemon reads it when it starts, the other commands each
time they run. No setting names the App's key: `git` can point the daemon's Git at any file the daemon may read, so
systemd opens the key and the daemon reads it from standard input.

Who is pushing is not a setting: `sshd` puts it in `GIT_ACTOR` for each key, and [the policy](interfaces/policy.md) gets
it as it is.

## What git-relay keeps on disk

In each repository:

| Ref or file | What it is |
|---|---|
| `refs/relay/*` | The upstream's refs as last fetched |
| `relay-refreshed`, `relay-outage` | Times of the last refresh and of the last failure to reach the upstream |
| `git-sync.lock` | The repository lock |

Outside them: the configuration file, the policy directory, the check programs, the directory with the link to the
hook, and the daemon's state directory, where each push is staged.

## One lock keeps the changes of a repository apart

`<repo>/git-sync.lock` is a `flock` lock. It is held alone to refresh, to publish, and while `repo status` fetches and
compares, and is waited for up to 150 s.

For a push, `serve` passes the open lock file on to `receive-pack` and the hook. The hook locks it just before
publishing, and it stays locked until `receive-pack` has updated the refs and ended, so no refresh runs between the
upstream's change and the server's.

## What a server needs

- Git 2.38 or later with `git-shell`, and OpenSSH.
- What the configured checks need. [The gitleaks example](../examples/checks/gitleaks) needs `bash`, gitleaks, `jq`,
  and `tee` and `wc` from coreutils.
- A user `git` whose shell is `git-shell` and whose home is `relay.root`, and a user `git-relay` in group `git`, which
  must be able to read the repositories.
- `sshd` with `ForceCommand git-serve` for `git`, and `PermitUserEnvironment GIT_ACTOR`. Each key's line reads
  `restrict,environment="GIT_ACTOR=user-NAME" ssh-ed25519 ...`. The forced command is what has the policy asked.
  `sshd` must accept neither `GIT_ACTOR` nor `GIT_RELAY_CONFIG` from clients (`AcceptEnv`).
- The binary at `/usr/local/bin/git-relay`, and two links to it: `git-shell-commands/git-serve` in `relay.root`, and
  `/usr/local/lib/git-relay/hooks/pre-receive`, without which every push is refused. The unit below makes the second
  one, as root, before the daemon starts, and the daemon does not start when it cannot.
- A [policy](interfaces/policy.md), which `git` can read. Who writes it decides what is pushed, so let only root.
- A syslog daemon, to learn that the policy is missing, or why a refusal says to ask the server's owner: clients are not
  told where the policy should be, nor that error of Git's or the file system's.
- The unit in [`systemd/`](../systemd/git-relay-publisher.service), with `/etc/git-relay/key.pem`, readable by root
  only, and the App's ID as `publisher.credentials.github.appId`. Without an App, `key.pem` must exist and be empty, and
  the ID is left out. The unit creates `/var/lib/git-relay`, the default `publisher.state`, and lets the daemon write
  only there.
- A GitHub App with **Contents: Read and write**, installed on the repositories served. git-relay's tokens ask for
  nothing else but Metadata: Read, so give the App no other permission.
- A `relay.root` that `git` can write to, for the repositories that git-relay adds.
- Each repository, bare and owned by `git`, at `<root>/OWNER/REPO.git`, with `remote.github.url` set to
  `https://github.com/OWNER/REPO` if it has an upstream. git-relay has a login for no other host, and refuses pushes to
  one. The first refresh deletes every branch, tag and Dolt ref that the upstream lacks, and resets those that differ
  from it. Before you set the address, push what you want to keep to GitHub.
- `OWNER` and `REPO.git` as real directories. `relay.root` may be a symbolic link, but git-relay serves nothing through
  a link below it: whoever plants one could show clients a repository outside the root, or give one repository a second
  name that other rules of the policy fit.

## Build and test

```sh
mise install
mise run check                    # cook check, gofmt, go vet, go test, the example policy's tests
mise run test:beads               # bd sync against a relay; needs bd 1.4.0 installed with mise
mise run build                    # writes dist/git-relay
mise run build --os linux --arch amd64   # the same, for a Linux server, from another machine
```

`mise install` provides Go, gitleaks, jq and the release tools. The tests also take from the system `bash` and `git`
with `git-shell`. They open Unix sockets, which some command sandboxes refuse.

No check here runs git-relay as its two users.

## Why it is built this way

- [Writes go through to GitHub, with no offline fallback](decisions/writes-go-through-to-github-with-no-offline-fallback.md)
- [git-relay runs system Git](decisions/git-relay-runs-system-git.md)
- [The owner's policy decides](decisions/the-owners-policy-decides.md)
- [Only the publisher daemon holds the App key](decisions/only-the-publisher-daemon-holds-the-app-key.md)
