---
description: Why a push is accepted only once GitHub holds it, and why nothing is served when GitHub cannot be reached.
audience: Whoever wants git-relay to keep working while GitHub is down, or to publish in the background.
---
# Writes go through to GitHub, with no offline fallback

A push to a repository with an upstream is accepted only after the upstream holds it. Every fetch and push first
refreshes the repository from the upstream, and is refused when that fails.

## What forces it

- For a repository with an upstream, the upstream is the source of truth: a refresh makes the server's branches, tags
  and Dolt refs equal it, deleting what it lacks.
- A pusher learns what became of its work from the answer to its push. `bd sync` retries on the refusal of a ref that
  moved, and on no other.
- The upstream can change without the server.

## Options

- **Accept the push, publish it later** (the Bash server's queue). Pushes are fast and work while GitHub is down. It
  leaves the pusher with a wrong answer: an accepted push may never reach GitHub, because someone committed on
  `agents/<branch>` or GitHub's Dolt ref moved meanwhile. Competing Dolt versions then need a person to reconcile them.
- **Publish on push, but serve the server's copy to fetches when GitHub is unreachable** (the Bash server's fetch).
  Reading keeps working through an outage. It ignores that the upstream changes without the server: the client gets old
  refs with no more than a warning, and cannot push work based on them until GitHub is back.
- **Publish on push and refuse without GitHub** (chosen). A push is accepted only when the upstream took it. A ref that
  moved is refused, and the pusher fetches, merges and pushes again, so no competing Dolt versions are left behind.

## Consequences

- Nothing waits to be published.
- An upstream that cannot be reached stops every fetch and push of its repository. So does a stopped publisher daemon,
  for github.com upstreams.
- Every request costs a round trip to GitHub, and a push waits for its publication.
- Refreshes and publications of one repository run one at a time.
- A push reported as unconfirmed may have reached the upstream all the same, and one that fails while the server
  updates its own refs has reached it.
- A repository without an upstream contacts nothing and is unaffected.
