---
description: Why the GitHub App's key is in a daemon of its own, and what that does not protect against.
audience: Whoever is about to give a server a GitHub App key, or changes what the daemon accepts.
---
# Only the publisher daemon holds the App key

`git-relay publisher` runs as its own user, `git-relay`, and is the only part of git-relay that reads the App's key.
The processes that serve clients run as `git` and ask it over a Unix socket for two things: to push, and for a
read-only token of one repository.

## What forces it

- The key does not expire, and reaches every repository the App is installed on.
- The processes running as `git` handle what clients send, so a flaw in Git or git-relay there must not yield the key.
- A push is answered only once the upstream holds it, so whoever pushes upstream has to answer while the client waits.

## Options

- **The hook makes its own tokens.** No daemon and no socket. `git` would read the key, and a flaw there would yield
  it.
- **The daemon hands out write tokens and the hook pushes.** The daemon stays small and never runs Git on pushed
  objects. It protects the key, but a flaw in what runs as `git` would yield tokens that write anything in a repository,
  `main` included.
- **A publisher on a timer**, as the Bash server has. `git` never talks to the key's user. No push can be answered with
  what became of it upstream.
- **A daemon that pushes** (chosen). The key and every write token stay with `git-relay`.

## What it does not protect against

The daemon does not vet content: those rules run in the hook, as `git`. Nor does it check that a request names the
repository's own upstream. So whoever runs code as `git`, or as anyone else in group `git`, can ask
it for the following, **in every repository the App is installed on, whether or not this server serves it**:

- push any commits, unvetted, to new `agents/*` branches or as fast-forwards of existing ones. The commits may come
  from any repository on the server, a private one into a public one, and workflows that run on pushes run them;
- create any `refs/dolt/*` ref, or replace it with something unrelated;
- get a token that reads the repository, which GitHub keeps valid for an hour.

They can also have it push commits to those refs at any `https` URL outside github.com, without a token, and keep it
busy so that others' pushes and fetches are refused.

The daemon still refuses them any other ref, a deletion, and a rewrite of an `agents/*` branch. Its tokens ask only for
Contents and Metadata, so GitHub refuses a push that changes a workflow file.

Root reads the key, and so does anything that takes over the daemon. The Git that the daemon runs has the daemon's
user. It cannot open the key's file, and the one that pushes holds that push's write token. Whether these Git processes
can read the daemon's memory, where the key is, depends on the kernel's ptrace setting; the unit adds no restriction.

On a server that also runs the Bash server, that server's publisher reads the key too.

## Consequences

- Install the App on no more than the repositories the server serves: its installations are the limit of all the above.
- A key that got out works until it is deleted on the App's page.
- The daemon runs Git over objects `git` wrote, so it defends itself: it shows Git only their packs and loose objects,
  checks fast-forwards on commits it has hashed itself, and builds the repository it pushes from in a directory closed
  to `git`.
- systemd opens the key file and the daemon reads it from standard input, so the daemon's user needs no access to it.
- A server has a second user and a unit to run, and reads of github.com upstreams depend on the daemon too.
