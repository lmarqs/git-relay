---
description: Why a push is accepted only once GitHub holds it, and why nothing is served when GitHub cannot be reached.
audience: Whoever wants git-relay to keep working while GitHub is down, or to publish in the background.
---
# Writes go through to GitHub, with no offline fallback

A push to a repository with an upstream is accepted only after the upstream holds it. Every fetch and push first
refreshes the repository from the upstream, and is refused when that fails.

## What forces it

- GitHub is the source of truth. The server is a layer in front of it, and is not meant to be the only place any work
  lives.
- Whoever pushes is often an unattended agent, which learns what became of its work from the answer to its push.
- The upstream changes without the server: people merge, commit on a published branch, and push Dolt data from
  elsewhere.

## Options

- **Accept the push, publish it later** (the Bash server's queue). Pushes are fast and work while GitHub is down. It
  leaves the pusher with a wrong answer: an accepted push may never reach GitHub, because someone committed on
  `agents/<branch>` or GitHub's Dolt ref moved meanwhile. Competing Dolt versions then need a person to reconcile them.
- **Publish on push, but serve the server's copy to fetches when GitHub is unreachable** (the Bash server's fetch).
  Reading keeps working through an outage. It ignores that the upstream changes without the server: the client gets old
  refs with no more than a warning, and cannot push work based on them until GitHub is back.
- **Publish on push and refuse without GitHub** (chosen). The answer to a push is the upstream's answer. A ref that
  moved is refused, and the pusher fetches, merges and pushes again, so no competing Dolt versions are left behind.

## Consequences

- Nothing waits to be published.
- A GitHub outage stops every fetch and push of a repository with an upstream. So does a stopped publisher daemon, for
  github.com upstreams.
- Every request costs a round trip to GitHub, and a push waits for its publication.
- Refreshes and publications of one repository run one at a time.
- A push reported as unconfirmed may have reached the upstream all the same, and one that fails while the server
  updates its own refs has reached it.
- A repository without an upstream contacts nothing and is unaffected.
