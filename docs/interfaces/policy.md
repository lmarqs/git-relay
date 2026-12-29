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

Each folder is asked only about its own kind of ref: a rule in `branches/` lets the same commits through on a tag or a
Dolt ref. A rule for every kind has to be in each of `branches/`, `tags/` and `dolt/`. Write what it needs once, in
`lib/`.

## The answer

`deny` is a set of reasons. Any member refuses, even an empty text, and one refused ref refuses the whole push. All
files of a folder add to the same `deny`.

```rego
package relay.tags

deny contains "only people push tags" if startswith(input.actor.name, "worker-")
```

A reason says what is wrong, without naming the branch: git-relay [puts that in front](git.md#messages).

These refuse too, so that a mistake never opens the server: a missing folder, a policy that does not load, and a rule
that fails while it runs.

## The facts

[`openapi.yaml`](../../internal/policy/openapi.yaml) defines every field of `input`: its meaning, type and values.
`repos/` gets its `RepoInput`; `branches/`, `tags/` and `dolt/` get its `RefInput`. The program holds that file, loads
the policy against it and checks each input with it. An input that does not fit refuses the request.

This is what some rules read:

| Rule on | Fact |
| --- | --- |
| Whose key it is | `input.actor.name`, the [key's name](git.md#keys) |
| The repository, as the client names it | `input.repo.owner.name` and `input.repo.name` |
| Whether the push goes on to another host | `input.remote.host`, empty when it does not |
| The name on the [upstream](../glossary.md), such as `agents/fix` | `input.target.name` |
| Whether it is the default branch | `input.target.name == input.default_branch.name` |
| What new commits hold | `some commit in input.commits`, then `commit.new` |
| The size of a file | `some file in input.files`, then `file.after.size` |
| What a [check](checks.md) found | `some found in input.checks.NAME.findings`, then `found.message` |

### Repositories

Upper and lower case in `input.repo` are as the server's directories have them. A repository that is not on the server
is named in lower case, however the client spells it.

Admitting a request for a repository that is not on the server
[adds it](../features/fetching.md#a-repository-that-is-not-on-the-server), so a rule on `input.on_server` says what may
be added.

`input.remote` comes from the address in `remote.github.url`. When that address does not say its host, owner and name,
every request for the repository is refused before the policy is asked, and the message does not show the address.

### The default branch

`input.default_branch.name` is empty when the upstream does not tell its default branch: one without any branch
does not, nor one whose HEAD names a branch that is gone. git-relay does not guess, and does not refuse the push.
A rule that compares `target` with the name does not fire then, and `files` does not hold what merging the branch would
change. If your rules rely on either, refuse that push too:

```rego
deny contains "the default branch is not known" if input.default_branch.name == ""
```

With this rule, the first push to an empty upstream is refused as well.

### New commits

`input.commits` lists what the push brings to the ref, which can be commits that the upstream has on another branch.
Only those with `new` true are on no branch there or, without an upstream, on no branch of the repository. `input.files`
and the checks look at the new ones alone.

A commit that an agent pushed to a branch is therefore not new when it is pushed again, to another branch or a tag. It
is in `commits`, but its files and findings are not shown a second time. For a branch, `files` still holds what merging
it into the default branch would change, unless the commit is on a branch outside
[the prefix](../features/pushing.md#names-on-github); for a tag nothing does. Whoever lets agents push the default
branch or tags has to know this.

No check is shown the text of a tag object. A rule can read it in `input.annotations`.

### Files

A file can be listed more than once: for each new commit that changes it, and for the merge into the default branch.
The merge counts because a branch can edit a file at an old path that the default branch has since moved into a
protected directory.

Git can join two edits of one file without anybody's help. No commit shows that result as a change, so it is listed for
its size, with an empty `path`. A policy that names the only paths a push may change has to let those through.

A path that is not UTF-8 has U+FFFD in place of each wrong byte.

## Tests and loading

Tests are in files named `*_test.rego`, in the package `relay.<folder>_test`. They run with
[`git-relay policy test`](command-line.md) and are not part of the policy.

Loading fails, naming the file and line, on what OPA finds wrong, a misspelled fact among it. OPA does not look
everywhere, not inside `every` for one, nor at `!=` between an object and a text, which is always true. It does not
compare the `input` that a test makes up with the definition either. Whether the rules say what their owner means is for
the owner's tests to show: a misspelled value, such as `"rewrit"`, loads. A policy depends on its facts alone, so Rego's
functions for the network, the clock and random numbers are left out.

An edit applies from the next request.

## What is stable

Folders, packages, `deny`, fact names and their values. A new fact may come in any release, so compare objects field by
field. Changing or removing a fact, or adding a value to a fixed set of them, is a breaking release.
