---
description: Defines the policy folders, the facts each one gets and how its answer is read.
audience: Whoever writes a git-relay policy, or changes what a policy is told
keywords: [rego, opa, deny, input]
---
# Policy

The owner's Rego files decide every fetch and push. git-relay has no rule of its own on who may do what, and ships no
policy: without a policy, everything over SSH is refused. [`git-relay repo status` and `repo sync`](command-line.md),
which the owner runs on the server, still work. The [example policy](../../examples/policy) shows one way.

| Folder | Package | Asked for |
| --- | --- | --- |
| `repos/` | `relay.repos` | Every fetch and push, before anything is shown or downloaded |
| `branches/` | `relay.branches` | Each pushed branch |
| `tags/` | `relay.tags` | Each pushed tag |
| `dolt/` | `relay.dolt` | Each pushed Dolt ref, below `refs/dolt/` |
| `lib/` | `relay.lib` | Nothing: helpers the others share |

## The answer

`deny` is a set of reasons. Any member refuses, even an empty text, and one refused ref refuses the whole push. All
files of a folder add to the same `deny`.

```rego
package relay.tags

deny contains "only people push tags" if startswith(input.actor, "worker-")
```

A reason says what is wrong, without naming the branch: git-relay [puts that in front](git.md#messages).

These refuse too, so that a mistake never opens the server: a missing folder, a policy that does not load, and a rule
that fails while it runs.

## The facts

`repos/` gets four:

| Fact | Value |
| --- | --- |
| `input.repo` | `OWNER/REPO` |
| `input.actor` | The [key's name](git.md#keys) |
| `input.operation` | `fetch` or `push` |
| `input.on_server` | Whether the server has the repository already |

A symbolic link to a repository is another repository to the policy: `input.repo` is the name the client used, not that
of the link's target. Upper and lower case are as the server's directories have them. A repository that is not on the
server is named in lower case, however the client spells it.

Admitting a request for a repository that is not on the server
[adds it](../features/fetching.md#a-repository-that-is-not-on-the-server), so a rule on `input.on_server` says what may
be added.

`branches/`, `tags/` and `dolt/` get:

| Fact | Value |
| --- | --- |
| `input.repo` | `OWNER/REPO` |
| `input.actor` | The key's name |
| `input.name` | The name pushed, such as `fix`, without `refs/heads/`, `refs/tags/` or `refs/dolt/` |
| `input.target` | The name on GitHub, such as `agents/fix`. Without a GitHub address, the same as `name` |
| `input.action` | `create`, `update`, `rewrite` or `delete`. A rewrite is an update that drops commits already pushed |
| `input.on_github` | Whether the repository has a GitHub address |
| `input.default_branch` | The name of the main branch |
| `input.commits` | The commits that are new: `id`, `author` as `Name <email>`, `message` and `parents`, the number of its parents |
| `input.files` | The files those commits change: `path`, `size` in bytes and `commit` |
| `input.checks` | What each configured [check](checks.md) found, by its name. With no check configured, a policy that reads it does not load |

A file that is deleted has size 0. `input.files` also holds what merging the branch into the main branch would change,
with an empty `commit`: a branch can edit a file at an old path that main has since moved into a protected directory.
Where that merge conflicts, `size` is that of the branch's version, or of main's for a file the branch deleted.
For a deletion, `commits`, `files` and every check are empty.

A tag's own message and author are not among the facts, and no check is shown them: `commits` holds what the tag leads
to, as `git log` of a check's revisions does. Whoever lets agents push tags has to know that this text reaches GitHub
unseen.

A commit is new when it is on no branch of GitHub, or of the server for a repository without a GitHub address. An update
of a Dolt ref also leaves out what that same ref already held. A commit that an agent pushed to a branch is therefore
not new when it is pushed again, to another branch or a tag. For a branch, `files` still holds what merging it into the
main branch would change, unless the commit is on a branch outside [the prefix](../features/pushing.md#names-on-github);
for a tag nothing does. Whoever lets agents push `main` or tags has to know this.

Git can join two edits of one file without anybody's help. No commit shows that result as a change, so it is listed for
its size, with the ID of its content as `path`. A policy that names the only paths a push may change has to let those
through. A path that is not UTF-8 has U+FFFD in place of each wrong byte.

## Tests and loading

Tests are in files named `*_test.rego`, in the package `relay.<folder>_test`. They run with
[`git-relay policy test`](command-line.md) and are not part of the policy.

Loading fails, naming the file and line, on what OPA finds wrong, a misspelled fact among it. OPA does not look
everywhere, not inside `every` for one. Whether the rules say what their owner means is for the owner's tests to show: a
misspelled value, such as `"rewrit"`, loads. A policy depends on its facts alone, so Rego's functions for the network,
the clock and random numbers are left out.

An edit applies from the next request.

## What is stable

Folders, packages, `deny`, fact names and their values. A new fact may come in any release; changing or removing one is
a breaking release.
