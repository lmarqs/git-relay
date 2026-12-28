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
`input.actor.name`, and gives it whatever meaning it likes: the example policy treats `worker-*` as agents and `user-*` as
people.

## Messages

Everything a client is told stands on lines of its own, on standard error:

```
push refused: OWNER/REPO: reason
push refused: fix: reason
fetch refused: OWNER/REPO: reason
```

The part before the reason is the repository when the whole request is refused, and otherwise the ref: a branch by its
name, any other ref in full, as `refs/tags/v1`. Each reason has a line. After 20, one line says how many were left out.

A push can be refused although nothing is wrong with it. Two reasons say so, and what to do:

| Reason holds | Do |
| --- | --- |
| `the upstream changed (non-fast-forward); fetch, merge and push again` | Fetch, merge and push again |
| `the upstream did not confirm the push; push again later` | Fetch first: GitHub may have it already |

Only the first may hold a phrase such as "non-fast-forward" or "fetch first": `bd sync` retries whenever it sees one,
and would repeat a push that can never pass. git-relay hyphenates such phrases elsewhere, in the reasons of a policy or
a check too.

## What is stable

The address, `GIT_ACTOR`, the beginnings `push refused: ` and `fetch refused: `, and the first reason in the table. The
wording of other reasons may change in any release.
