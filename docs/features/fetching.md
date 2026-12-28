---
description: Explains what a fetch shows, how fresh it is and what happens when the upstream cannot be reached.
audience: Whoever wonders what a fetch from git-relay returns, or changes how fetches are handled
---
# Fetching

A fetch from git-relay shows what the repository's [upstream](../glossary.md) has at that moment: the repository, on
GitHub as a rule, that it is read from. Someone may have pushed to GitHub directly, and an agent that builds on old
commits makes work that has to be redone.

1. The policy's `repos/` folder says whether this key may read this repository. Someone who may not sees none of its
   branches. The policy is told where the repository is read from, so an address in `remote.github.url` that does not
   say its host, owner and name refuses the request.
2. A repository that is not on the server yet [is added](#a-repository-that-is-not-on-the-server).
3. git-relay fetches from the upstream and brings its own refs up to date with it.
4. Git answers from the server's copy.

## Which refs are shown

All tags and Dolt refs are shown, and all branches but those named here. A branch below
[the prefix](pushing.md#names-on-github) appears without it: `agents/fix` shows as `fix`. When the upstream also has a
branch `fix`, that one is shown, and `agents/fix` is not. A branch below the prefix is also left out when its short name
cannot stand beside one of the upstream's, as `agents/foo/bar` beside `foo`, or `agents/a` beside `a/b`.

A branch whose name without the prefix would be empty or one Git refuses keeps its full name, as `bot-.topic` with the
prefix `bot-`.

The policy decides who reads a repository, not what in it: whoever may read it sees all of it.

## A repository that is not on the server

The first fetch or push that names `OWNER/REPO` adds `https://github.com/OWNER/REPO` to the server, so that nobody has
to add each repository by hand. The policy's `repos/` folder is asked first, with
[`input.on_server`](../interfaces/policy.md#the-facts) false, and a refusal adds nothing.

The GitHub App must be installed on the repository, even a public one: otherwise a key could fill the server's disk with
any repository GitHub shows to anyone. Where the App cannot reach it, or the server has no App, the request is refused.
This also holds for a repository that GitHub does not have. After the repository is added, the request goes on as any
other.

git-relay remembers for up to 30 minutes that the App reaches a repository, so for that long one can still be added
after the App was removed from it.

The repository gets its name in lower case, as GitHub ignores case. It appears only once its first download is whole. A
download that fails or is stopped leaves nothing on the server, and the next request starts again at once, without the
[pause after an outage](#when-the-upstream-cannot-be-reached). The login, the first download and the refresh after it
each have the time of [`relay.fetchTimeout`](../interfaces/configuration.md). Requests that name a new repository at
once all succeed, and one repository is added.

A server that is killed during a first download may leave a directory named `.adding-*` in its Git root. It is not a
repository and can be deleted.

A name that is not `OWNER/REPO`, or that ends in `.git` once the address has lost its own, adds nothing. `git archive`
adds nothing, and neither do [`repo status` and `repo sync`](../interfaces/command-line.md). A repository without an
upstream is [created by hand](../runbooks/add-a-repository.md).

## When the upstream cannot be reached

The fetch is refused, and nothing old is served
([why](../decisions/writes-go-through-to-github-with-no-offline-fallback.md)). When git-relay records an outage, it
refuses requests for that repository at once for the next 30 seconds, instead of having each wait for the upstream
again. Not every failure is recorded as one: a publisher daemon that does not run is not.

A repository without an upstream asks nobody.

## The first fetch replaces what is there

Giving a repository an upstream, in `remote.github.url`, makes the upstream its source: the next fetch or push deletes
every branch, tag and Dolt ref that is not among [the refs shown](#which-refs-are-shown) of the upstream, where
`agents/fix` counts as `fix`, and resets those that differ. Push what you want to keep there first.
