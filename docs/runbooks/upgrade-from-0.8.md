---
description: Upgrades a server from 0.8, rewriting its policy for the new facts.
audience: Whoever runs git-relay 0.8 and wants a newer version
---
# Upgrade from 0.8

The new program tells the policy [other facts](../interfaces/policy.md#the-facts). It does not load a policy that reads
one of the old names, and then refuses every fetch and push. A few old expressions load and
[mean something else](#what-loads-and-means-something-else).

If `relay.root` holds symbolic links to repositories or owners, first do
[steps 1 to 5 for 0.9](upgrade-from-0.9.md): the new program serves nothing through them.

The new program refuses every push without a link that only root can make. Make it with
[step 6 for 0.9](upgrade-from-0.9.md) before you replace the program, and when all is done here, do steps 8 and 9 there.

As root in an unpacked release:

1. Copy the policy directory. With another [`relay.policy`](../interfaces/configuration.md), put it in place of
   `/etc/git-relay/policy` here and below. Neither `policy.new` nor `policy.old` may exist yet: `cp` and `mv` would put
   one directory inside the other. `-L` copies what a symbolic link leads to, so that no edit of the copy reaches the
   policy in use:

   ```sh
   cp -aL /etc/git-relay/policy /etc/git-relay/policy.new
   ```

2. Rewrite the rules and tests of the copy with [the table](#the-facts). If your policy is the example with few edits,
   it can be less work to copy `examples/policy` again and repeat them.
3. Look for [what loads and means something else](#what-loads-and-means-something-else).
4. Give every rule a test with a push that it must refuse. A test that makes up an `input` with the old names does not
   fail to load, and one that expects no refusal passes. Then test the copy with the new program, which names the file
   and line of each old fact it finds. It can stop at the errors of one folder, so repeat until it passes:

   ```sh
   ./git-relay policy test /etc/git-relay/policy.new
   ```

5. Have each [check](../interfaces/checks.md#what-it-prints) write full object IDs in `commit`, or leave it out. A shortened one
   now refuses the push. The example gitleaks check writes full ones.
6. Look at the address of each repository by hand unless it is plainly `https://github.com/OWNER/REPO`. The new program
   refuses every request for a repository whose address does not say its host, owner and name. This lists the directories
   to look at, and never an address, which can hold a password. It lists some that are fine, and none without an address.
   It needs bash. With another `relay.root`, put it in place of `/srv/git`:

   ```sh
   (shopt -s dotglob nullglob # for OWNER/.github and its like
   plain='^https://github\.com/[A-Za-z0-9-]+/[A-Za-z0-9_-][A-Za-z0-9._-]*$'
   for dir in /srv/git/[!.]*/*.git; do
     address=$(runuser -u git -- git -C "$dir" config --get remote.github.url) || [[ $? == 1 ]] || address=unreadable
     [[ -z $address || $address =~ $plain ]] || echo "$dir"
   done)
   ```

   `git -C DIRECTORY config remote.github.url`, as the `git` user, shows an address, with any password in it. It must
   have a host, an owner and a repository's name, as `https://HOST/OWNER/REPO` and `git@HOST:OWNER/REPO` do. A plain
   path, a part that is empty, `.` or `..`, and in an address with `://` a `?` or a `#` are refused. Correct such an
   address with the same command, giving it the new address as a last argument.

7. Put the copy in place of the policy, then replace the program and the unit, and restart the publisher. Between the
   first two, the old program cannot load the policy and refuses everything. The old policy stays in `policy.old`:

   ```sh
   mv /etc/git-relay/policy /etc/git-relay/policy.old &&
     mv /etc/git-relay/policy.new /etc/git-relay/policy &&
     install -m 755 git-relay /usr/local/bin/git-relay.new &&
     mv -T /usr/local/bin/git-relay.new /usr/local/bin/git-relay &&
     install -m 644 systemd/git-relay-publisher.service /etc/systemd/system/ &&
     systemctl daemon-reload &&
     systemctl restart git-relay-publisher
   ```

## The facts

`input.operation`, `input.on_server` and `input.action` are as they were. In every folder:

| Old | New |
| --- | --- |
| `input.repo`, as `OWNER/REPO` | `input.repo.owner.name` and `input.repo.name` |
| `input.actor` | `input.actor.name` |

In `branches/`, `tags/` and `dolt/`:

| Old | New |
| --- | --- |
| `input.name` | `input.ref.name` |
| `input.target` | `input.target.name` |
| `input.on_github` | `input.remote.host != ""`, or `input.remote.host == "github.com"` |
| `not input.on_github` | `input.remote.host == ""` |
| `input.default_branch` | `input.default_branch.name`. [Empty when GitHub does not tell it](../interfaces/policy.md#the-default-branch), where it was the name in the server's own HEAD |
| `some commit in input.commits` | The same, with `commit.new` as a further condition |
| `commit.author`, as `Name <email>` | `commit.author.name` and `commit.author.email` |
| `commit.parents`, a number | `count(commit.parents)` |
| `file.size` | `file.after.size`. In a conflict over a file that the branch deleted, it was `file.before.size` |
| `file.commit` | `file.commit.id` |
| `file.commit == ""` | `file.source == "merge_preview"` |
| `file.path`, for a file that Git joined | `file.after.id`, with `file.source == "clean_merge"` and an empty `path` |
| `input.checks.NAME` | `input.checks.NAME.findings` |
| `found.rule` | `found.rule.id` |
| `found.commit` | `found.commit.id` |

## What loads and means something else

OPA finds an old name that is gone, and `==` between an object and a text. It does not find these:

| Expression | With the new program |
| --- | --- |
| `input.repo != "acme/x"`, and `!=` with `actor`, `target` or `default_branch` | Always true: an object is no text |
| `sprintf("%s", [input.target])` | Writes the whole object |
| `commit.parents > 1` | Always true: a list is more than a number |
| `count(input.checks.NAME) > 0`, or `input.checks.NAME != []` | Always true: it counts the fields of the check |
| `count(input.checks.NAME) == 0` | Never true |
| `count(input.commits)`, and any rule on `input.commits` without `commit.new` | Also counts commits that GitHub has already, as when the push merges the default branch |
| `every file in input.files { file.size < 100 }` | Never true for a push with files: OPA does not look for old names inside `every` |
| `object.get(input, "on_github", false)` | Always the default |

A rule that such an expression makes always true refuses too much. One it makes never true, or puts behind `not`, lets
pushes through.
