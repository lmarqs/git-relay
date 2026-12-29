---
description: Explains the steps of a push, and what is refused whatever the policy says.
audience: Whoever wonders why a push was refused or accepted, or changes how pushes are handled
---
# Pushing

Coding agents need to push without holding a GitHub credential, and what they push has to be looked at first. For a
repository with an [upstream](../glossary.md), the one on GitHub, git-relay takes a push, asks the owner's policy, sends
the push there, and only then accepts it. A push that succeeds is on the upstream.

1. The policy's `repos/` folder says whether this key may push to this repository. One that is not on the server yet
   [is added](fetching.md#a-repository-that-is-not-on-the-server).
2. git-relay fetches from the upstream, so that the push is compared with what the upstream has now.
3. It works out the facts of each pushed ref, and runs the configured checks on the new commits. A check that
   fails refuses the push, because nobody then knows what the commits hold.
   [The checks page](../interfaces/checks.md#what-it-prints) says what counts as failing.
4. It asks the policy's folder for each ref. Any reason to refuse refuses the whole push, and the pusher sees
   [up to 20 of them](../interfaces/git.md#messages).
5. It sends all refs to the upstream together: all of them change there, or none. GitHub's own rules, such as branch
   protection, still apply.

[The policy page](../interfaces/policy.md) defines the facts, and [the checks page](../interfaces/checks.md) what a
check may do.

## Names on GitHub

A branch that the upstream does not have goes there with a prefix: `fix` becomes `agents/fix`. Agents name branches as
they like, and the prefix keeps them apart from the ones people made. A branch that the upstream has under its own name
keeps it, so pushing `main` means the upstream's `main`; the example policy refuses that. The prefix is
[a setting](../interfaces/configuration.md).

## Refused whatever the policy says

These are not rules but things that cannot work:

- a ref that is not a branch, a tag or below `refs/dolt/`;
- a branch or tag that leads to no commit, and a Dolt ref that holds no Dolt data;
- a tag that leads to its commit over more than 100 other tags;
- a name Git cannot store beside another, such as `a` and `a/b`;
- more than 100 refs in one push;
- a ref that changed on the upstream meanwhile: fetch, merge and push again.

## Not handled

- **An unconfirmed push may have arrived.** When the connection to the upstream breaks at the end, git-relay cannot tell
  and refuses. Fetch, and see whether it is there.
- **The upstream may have a push that Git reports as failed**, when the server's own refs cannot be updated after the
  upstream accepted it, as with a stale lock file. A fetch shows it once the cause is gone
  ([how](../architecture.md#a-push-reaches-github-before-the-server-accepts-it)).
- **Nothing looks at a branch again after its push.** When main later moves a file into a protected directory, a branch
  that edits the file at its old path is caught at its next push only. Use branch protection on GitHub as well.
- **Without an upstream**, a push stays on the server. Such a repository has no other copy.
