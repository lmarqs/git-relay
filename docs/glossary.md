---
description: Defines each term with a meaning of its own in git-relay, and the synonyms it replaces.
audience: Whoever names a thing in git-relay's code, pages or messages, or meets a term there
---
# Glossary

Each concept has one name, for code, pages and messages to use. Terms that Git, SSH and GitHub define keep their usual
meaning and are left out.

**Actor**:
Who fetches or pushes: the name that `GIT_ACTOR` holds in the [line of their key](interfaces/git.md#keys). The policy
gives the name its meaning.
_Avoid_: user, account, client, which is the program that connects

**Branch prefix**:
What git-relay puts before the name of a branch that the upstream does not have: the setting
[`relay.branchPrefix`](interfaces/configuration.md).
_Avoid_: namespace, agent prefix

**Check**:
A program of the server's owner that looks at the new commits of a push and prints
[what it found](interfaces/checks.md). The policy decides what a finding means; a check that fails refuses the push.
_Avoid_: hook, scanner, plug-in

**Dolt ref**:
A ref below `refs/dolt/`, in which Dolt, a versioned database, keeps its data. `bd`, the Beads issue tracker, syncs
through one.
_Avoid_: data branch

**Fact**:
One thing the policy is told about a request, a field of its [`input`](interfaces/policy.md#the-facts).
_Avoid_: attribute, parameter

**New commit**:
A pushed commit that no branch of the upstream holds or, without an upstream, no branch of the repository. A commit that
only a tag or another Dolt ref holds is still new; what a Dolt ref itself held already is not new to it.
_Avoid_: unseen commit, added commit

**OWNER**:
The first part of the name `OWNER/REPO` that a repository has on the server. For one that git-relay added from GitHub,
it is the owner there. One added by hand can have any, and an upstream of another owner: the policy sees the first as
`input.repo.owner` and the second in `input.remote`. It says nothing about who runs the server.
_Avoid_: owner alone, where the server's owner could be meant

**Policy**:
The Rego files in which the server's owner says who may fetch and push what. git-relay
[ships none](decisions/the-owners-policy-decides.md), only an example.
_Avoid_: rules, for the whole; a rule is one part of a policy

**Publisher daemon**:
The process, started as `git-relay publisher`, that alone holds the key of the GitHub App. It pushes to the upstream and
gives out logins to read from it. "The daemon" or "the publisher", for short.
_Avoid_: publishing service, App daemon

**Refresh**:
To fetch from the upstream and make the repository show the upstream's branches, tags and Dolt refs, with
[the exceptions the fetching page gives](features/fetching.md#which-refs-are-shown). Every fetch and push of a
repository with an upstream begins with one.
_Avoid_: sync, except in the command `repo sync`; update

**Server's owner**:
Whoever runs the server: they write its configuration and its policy, and can become root on it. Messages that say
"ask the server's owner" mean this person.
_Avoid_: owner alone, where `OWNER` could be meant; administrator, operator

**Upstream**:
The repository that `remote.github.url` names in a repository on the server, which is read from it and published to it.
git-relay publishes only to GitHub, but reads from other hosts too. A repository can have no upstream; it then exists on
the server alone. "GitHub" is the site, its App or its API, and not this role.
_Avoid_: remote, origin, GitHub address
