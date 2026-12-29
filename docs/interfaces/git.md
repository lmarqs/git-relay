---
description: Defines how Git clients reach git-relay, how keys are named and what messages mean.
audience: Whoever connects a person, an agent or a script to git-relay, or changes what a client sees
keywords: [GIT_ACTOR, push refused, fetch refused, non-fast-forward]
---
# Git over SSH

Clients use plain Git, with an address such as `git@relay.example:OWNER/REPO.git`. There is no shell, and
`git archive` is refused.

## Keys

Each key's line in `authorized_keys` names who uses it, in `GIT_ACTOR`. The [policy](policy.md) gets that name as
`input.actor.name`, and gives it whatever meaning it likes: the example policy treats `worker-*` as agents and `user-*`
as people.

## Messages

Everything a client is told stands on lines of its own, on standard error:

```
push refused: OWNER/REPO: reason
push refused: fix: reason
fetch refused: OWNER/REPO: reason
```

The part before the reason is the repository when the whole request is refused, and otherwise the ref: a branch by its
name, any other ref in full, as `refs/tags/v1`. Each reason has a line. After 20, one line says how many were left out.

A request can be refused although nothing is wrong with it. These reasons say so. In them, the
[upstream](../glossary.md) is the repository that the server fetches from and publishes to, on GitHub as a rule:

| Reason holds | Refuses | Do |
| --- | --- | --- |
| `the upstream changed (non-fast-forward); fetch, merge and push again` | A push | Fetch, merge and push again |
| `the upstream did not confirm the push; push again later` | A push | Fetch first: the upstream may have it already. For 30 seconds, that fetch can get the next reason |
| `cannot reach the upstream; try again later` | A fetch or a push | Try again after 30 seconds. Until then, the server may refuse without trying |
| `the repository is locked by another operation; try again later`, or for a push also `locked by another operation` | A fetch or a push | Try again. Others kept the repository busy for 150 seconds |
| `the request was cancelled; try again` | A fetch or a push | Try again. If a push gets the second reason too, do what that one asks |
| `publisher daemon: the publisher is busy` | A push | Push again: this push did not start, although it gets the second reason too |

A push that is cancelled while git-relay looks at its commits can get another reason instead, such as
`check "gitleaks": terminated signal received`. Push again.

Only the first may hold a phrase such as "non-fast-forward" or "fetch first": `bd sync` retries whenever it sees one,
and would repeat a push that can never pass. git-relay hyphenates such phrases elsewhere, in the reasons of a policy or
a check too.

A reason that asks for the server's owner is one that the client cannot do anything about, such as this one for
[a repository that is not on the server](../features/fetching.md#a-repository-that-is-not-on-the-server):

```
fetch refused: OWNER/REPO: not on this server, and the GitHub App cannot reach it; ask the server's owner to add it
```

The owner finds the cause of it, and of a reason above that keeps coming back, in
[Troubleshoot refusals](../runbooks/troubleshoot-refusals.md).

## What is stable

The address, `GIT_ACTOR`, the beginnings `push refused: ` and `fetch refused: `, and the first reason in the table. The
wording of other reasons may change in any release.
