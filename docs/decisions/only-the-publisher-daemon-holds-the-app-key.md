---
description: Why the GitHub App's key is in a daemon of its own, and what that does not protect against.
audience: Whoever is about to give a server a GitHub App key, or changes what the daemon accepts.
---
# Only the publisher daemon holds the App key

`git-relay publisher` runs as its own user, `git-relay`, and is the only part of git-relay that reads the App's key.
The processes that serve clients run as `git` and ask it over a Unix socket for two things: to push, and for a
read-only token of one repository.

## What forces it

- The key reaches every repository the App is installed on.
- The processes running as `git` handle what clients send, so a flaw in Git or git-relay there must not yield the key.
- A push is accepted only once the upstream holds it, so whoever pushes upstream has to answer while the client waits.

## Options

- **The hook makes its own tokens.** No daemon and no socket. `git` would read the key, and a flaw there would yield
  it.
- **The daemon hands out write tokens and the hook pushes.** The daemon stays small and never runs Git on pushed
  objects. It protects the key, but a flaw in what runs as `git` would yield write tokens, which work from any machine
  for as long as GitHub keeps them valid.
- **A publisher on a timer.** `git` never talks to the key's user. No push can be answered with
  what became of it upstream.
- **A daemon that pushes** (chosen). The key and every write token stay with `git-relay`.

## What it does not protect against

The daemon does not judge a push: [the policy and the checks](the-owners-policy-decides.md) are asked in the hook, as
`git`. It checks only the shape of a request:

- 1 to 100 refs, each a well-formed branch, tag or `refs/dolt/` ref, listed once, with well-formed object IDs, and none
  that Git could take for another;
- a repository and pushed objects that lie inside the Git root, with no symbolic link among their packs and loose
  objects or the directories of these, and objects it can read;
- an `https` address without credentials, or `file` where `publisher.protocols` allows it, and for github.com a token of
  the App for that repository.

It pushes all refs atomically, each on condition that it is still where the request says it was. It does not ask that
the address be the repository's own upstream. So whoever runs code as `git`, or as anyone else in group `git`, can ask
it for the following, **in every repository the App is installed on, whether or not this server serves it**, as far as
GitHub's own rules, such as branch protection, allow:

- push any commits, unvetted, to any branch or tag, and rewrite or delete one. The commits may come from any repository
  on the server, a private one into a public one;
- do the same with any `refs/dolt/*` ref;
- get a token that reads the repository, which GitHub keeps valid for an hour.

They can also keep it busy so that others' pushes and fetches are refused.

The daemon looks for symbolic links once, before its first Git command, and Git follows a link made after that. The time
until the push ends, the wait for a token from GitHub included, is open to such a link. What the `git-relay` user can
read may therefore be published by whoever runs code as `git`.

Its tokens ask only for Contents and Metadata, so GitHub refuses it changes to `.github/workflows`.

Root reads the key, and so does anything that takes over the daemon. The Git that the daemon runs has the daemon's
user. It cannot open the key's file, and the one that pushes holds that push's write token. Whether these Git processes
can read the daemon's memory, where the key is, depends on the kernel's ptrace setting; the unit adds no restriction.

## Consequences

- [Where the App is installed](../runbooks/set-up-a-server.md#5-give-the-server-a-github-app) is the limit of all the
  above.
- The daemon runs Git over objects `git` wrote, so it defends itself: it shows Git only their packs and loose objects,
  and builds the repository it pushes from in a directory closed to `git`.
- systemd opens the key file and the daemon reads it from standard input, so the daemon's user needs no access to it.
- A server has a second user and a unit to run, and reads of github.com upstreams depend on the daemon too.
