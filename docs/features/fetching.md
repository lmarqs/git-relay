---
description: Explains what a fetch shows, how fresh it is and what happens when GitHub is down.
audience: Whoever wonders what a fetch from git-relay returns, or changes how fetches are handled
---
# Fetching

A fetch from git-relay shows what GitHub has at that moment. Someone may have pushed to GitHub directly, and an agent
that builds on old commits makes work that has to be redone.

1. The policy's `repos/` folder says whether this key may read this repository. Someone who may not sees none of its
   branches.
2. git-relay fetches from GitHub and makes its own refs equal to GitHub's.
3. Git answers from the server's copy.

All branches, tags and Dolt refs are shown. A branch below [the prefix](pushing.md#names-on-github) appears without it:
`agents/fix` shows as `fix`. When GitHub also has a branch `fix`, that one is shown, and `agents/fix` is not. A branch
below the prefix is also left out when its short name cannot stand beside one of GitHub's, as `agents/foo/bar` beside
`foo`, or `agents/a` beside `a/b`.

A branch whose name without the prefix would be empty or one Git refuses keeps its full name, as `bot-.topic` with the
prefix `bot-`.

The policy decides who reads a repository, not what in it: whoever may read it sees all of it.

## When GitHub cannot be reached

The fetch is refused, and nothing old is served ([why](../decisions/writes-go-through-to-github-with-no-offline-fallback.md)).
For the next 30 seconds, requests for that repository are refused at once instead of each waiting for GitHub again.

A repository without a GitHub address asks nobody and always answers.

## The first fetch replaces what is there

Giving a repository a GitHub address makes GitHub its source: the next fetch or push deletes every branch, tag and Dolt
ref that GitHub does not have, and resets those that differ. Push what you want to keep to GitHub first.
