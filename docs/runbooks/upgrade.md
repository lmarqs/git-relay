---
description: Upgrades a server from any version up to 0.9, and says how to go back to the version it had.
audience: Whoever runs a git-relay server older than 0.10. Knows Git, SSH and systemd, and has root on the server.
---
# Upgrade

Find your version below, and do the sections it names from top to bottom. The old program serves until
[section 15](#15-replace-the-program) replaces it, and [Going back](#going-back) returns to it. Replacing the program
alone makes the server refuse every push, and with some versions every fetch, or lets a key add repositories you did not
mean to serve.

| You run | Sections to do |
| --- | --- |
| 0.9 | 1, 2, 3, 7, 8, 15, 16, 17, 19 |
| 0.8 | 1, 2, 3, 6, 7, 8, 11, 13, 14, 15, 16, 17, 19 |
| 0.7 | 1, 2, 3, 6, 7, 8, 11 to 17, 19 |
| 0.5 or 0.6 | 1, 2, 3, 5 to 10, 12, 14, 15, 16, 18, 19 |
| 0.4 or older | 1 to 10, 12, 14, 15, 16, 18, 19 |

The program of a release names its version, as in `lmarqs/git-relay v0.9.2`:

```sh
grep -aom1 'lmarqs/git-relay.v[0-9.]*' /usr/local/bin/git-relay
```

The new program needs Git 2.38 or later, which versions up to 0.5 did not, and a syslog daemon, which versions up to 0.6
did not. Systemd's journal is one. Only there does the program say what is wrong when it tells a client to ask the
server's owner.

Unpack the new release into a directory that every user may enter, such as one below `/opt`: below `/root`, the commands
that run as `git` fail. Run everything there, as root, in one bash shell. With another
[`relay.root`](../interfaces/configuration.md), put it in place of `/srv/git`, and with another `relay.policy` in place
of `/etc/git-relay/policy`.

## 1. Keep a copy of what you run

[Going back](#going-back) needs the old program, its unit and what they read. This copies those that your version has,
without the App's key:

```sh
(
  umask 077 && mkdir /root/git-relay-before || exit 1
  for path in /usr/local/bin/git-relay /etc/systemd/system/git-relay-publisher.service \
    /etc/git-relay/env /etc/git-relay/config /etc/git-relay/policy /etc/git-relay/checks; do
    [ ! -e "$path" ] || cp -aL "$path" /root/git-relay-before/ || exit 1
  done
) && ls /root/git-relay-before
```

It lists `git-relay` and `git-relay-publisher.service`, `env` up to 0.2, `config` from 0.3 on, and `policy` from 0.7 on.

## 2. Move repositories out from behind symbolic links

The new program follows no symbolic link below `relay.root`. It serves a repository only when `OWNER` and
`OWNER/REPO.git` there are both real directories. It refuses every fetch and push of any other with
`cannot open the repository; ask the server's owner`, and `git-relay repo sync` without a name leaves it out.
`relay.root` itself may still be a link. The old program serves a moved repository as well, so move them now, while
nobody fetches or pushes.

1. List the links. The `/` after the root matters when the root is a link itself:

   ```sh
   find /srv/git/ -mindepth 1 -maxdepth 2 -type l
   ```

   The server needs `git-shell-commands` and `git-serve` in it. If no other link is an `OWNER` or an `OWNER/REPO.git`,
   go on with section 3.

2. Save every name that the old program serves, those behind links included:

   ```sh
   (cd -P /srv/git && find -L . -mindepth 2 -maxdepth 2 -type d -printf '%P\n') |
     LC_ALL=C grep -xiE '[a-z0-9][a-z0-9._-]*/[a-z0-9._-]+\.git' | grep -vi '\.\..*\.git$' |
     sort > /root/served.txt
   ```

   One repository can have several names. The one that is a real directory stays or, when all are links, the first in
   the file. To keep another, move its line to the top.

3. Move what is behind the links into the root. `git` has to own it, and its group, which the publisher daemon is in,
   has to be able to read it. The old place gets a link to the new one, so that other links there still lead to it:

   ```sh
   (
     set -eu
     cd -P /srv/git
     names=$(cut -d/ -f1 /root/served.txt | awk '!seen[$0]++' && cat /root/served.txt)
     # A relative link would lead elsewhere once its owner is moved.
     for name in $names; do
       [ ! -L "$name" ] || ln -sfn "$(readlink -e "$name")" "$name"
     done
     for name in $names; do
       [ -L "$name" ] || continue
       from=$(readlink -e "$name")
       # A second name of what is in its place already.
       if echo "$names" | grep -qxF "${from#"$PWD"/}"; then continue; fi
       if [ ! -d "$from" ] || [ -e .moving ]; then
         echo "stopped at $name: $from is no directory, or $PWD/.moving exists"
         exit 1
       fi
       echo "moving $from to $name"
       mv -T "$from" .moving
       chown -hR git:git .moving
       chmod -R u+rwX,g+rX .moving
       rm "$name"
       mv -T .moving "$name"
       ln -s "$PWD/$name" "$from"
     done
   )
   ```

   If a command fails, correct the cause and do the rest of the loop by hand for the last name it printed, from that
   command on. An `mv` to another disk that fails can leave half a copy: delete `.moving` when the old place still has
   everything. Then run the whole block again. To keep the repositories on another disk, move the whole root there
   instead, and make `relay.root` the link.

4. Account for every name. Only a name that is alone on its line or `is now` another is right; do not go on while one is
   `NOT SERVED`:

   ```sh
   (cd -P /srv/git && while read -r name; do
     real=$(readlink -e "$name") real=${real#"$PWD"/}
     if [ "$real" = "$name" ]; then echo "$name"
     elif grep -qxF "$real" /root/served.txt; then echo "$name is now $real"
     else echo "NOT SERVED: $name"; fi
   done < /root/served.txt)
   ```

   Give clients the new name of each that `is now` another, and look for the old one in your
   [policy](../interfaces/policy.md), if you have one.

5. Repeat step 1 and delete with `rm` the links it lists, except the two of step 1 and any that are not git-relay's.
   Then check each repository that you moved. This names what differs from GitHub, and fails when `git` cannot read the
   repository. In 0.5 and 0.6 the command is `git-relay status`; up to 0.4, section 4 checks them instead:

   ```sh
   runuser -u git -- git-relay repo status OWNER/REPO
   ```

## 3. Replace symbolic links among the objects

The new daemon refuses every push to GitHub from a repository that has a symbolic link among its packs and loose
objects, or in place of a directory of these. Put what each link leads to in its place, while nobody fetches or pushes:

```sh
find /srv/git/ -mindepth 4 -maxdepth 5 -type l -regextype posix-extended \
  -regex '.*\.git/objects/(pack|[0-9a-f]{2})(/[^/]*)?' |
  while IFS= read -r link; do
    echo "replacing $link"
    cp -aL "$link" "$link.copy" && chown -R git:git "$link.copy" && chmod -R g+rX "$link.copy" &&
      rm "$link" && mv -T "$link.copy" "$link" || break
  done
```

It prints nothing when there are no such links. Run it until it does.

## 4. Hand every repository over to git-relay

Up to 0.4, a repository was served by git-relay only once `git-relay switch` had handed it over, and otherwise by the
older server, written in Bash. The new program serves all of them, and its first refresh deletes every branch, tag and
Dolt ref that GitHub does not have. `switch` keeps those first:

```sh
(shopt -s dotglob # for OWNER/.github and its like; no owner's name begins with a dot
for dir in /srv/git/[!.]*/*.git; do
  repo=${dir#/srv/git/} repo=${repo%.git}
  runuser -u git -- git-relay switch "$repo" on || exit 1
done)
```

For each repository it says `is switched to git-relay`, and which refs it kept, and where, below `refs/legacy/`. Clients
are not shown those. Push to GitHub what you still need of them.

The loop stops at a repository whose address git-relay has no login for: it can push to github.com only. Correct the
address, or unset `remote.github.url` so that the repository stays on the server. Nothing in the new program starts the
older server: after section 15, remove what it had running on a timer.

## 5. Save the rules of the old program

Up to 0.6, git-relay had its rules built in. It now has none and refuses everything without a policy. This writes down
what the old program says of each repository, your record of the rules to write in section 10. Its `allow` lines name
the Dolt refs you opted in, and its `protect` lines the paths a push may not change. The new program prints neither and
has no `git-relay policy` command. The loop stops at the first repository that fails, and then writes no
`git-relay-status.txt`:

```sh
(shopt -s dotglob
for dir in /srv/git/[!.]*/*.git; do
  repo=${dir#/srv/git/} repo=${repo%.git}
  echo "== $repo"
  runuser -u git -- git-relay status "$repo" || exit 1
done) > git-relay-status.tmp && mv git-relay-status.tmp git-relay-status.txt
```

The old program showed a fetch only the Dolt refs you had opted in. The new one shows every ref below `refs/dolt/` to
whoever may read the repository, and no policy hides one. Before you upgrade, look at what each repository has there on
GitHub, with your own access to it:

```sh
git ls-remote https://github.com/OWNER/REPO 'refs/dolt/*'
```

## 6. Look at the address of each repository

The new program refuses every request for a repository whose address does not say its host, owner and name. This lists
the directories to look at, those whose address is not plainly `https://github.com/OWNER/REPO`. It never prints an
address, which can hold a password. It lists some that are fine, and none without an address:

```sh
(shopt -s dotglob nullglob
plain='^https://github\.com/[A-Za-z0-9-]+/[A-Za-z0-9_-][A-Za-z0-9._-]*$'
for dir in /srv/git/[!.]*/*.git; do
  address=$(runuser -u git -- git -C "$dir" config --get remote.github.url) || [[ $? == 1 ]] || address=unreadable
  [[ -z $address || $address =~ $plain ]] || echo "$dir"
done)
```

`git -C DIRECTORY config remote.github.url`, as the `git` user, shows an address, with any password in it. It must have
a host, an owner and a repository's name, as `https://HOST/OWNER/REPO` and `git@HOST:OWNER/REPO` do. A plain path, a
part that is empty, `.` or `..`, and in an address with `://` a `?` or a `#` are refused. Correct such an address with
the same command, giving it the new address as a last argument.

## 7. Move what the repositories' own hooks do

The new program runs no hook file that a repository holds. This lists those that old programs ran:

```sh
find /srv/git/ -mindepth 4 -maxdepth 4 \( -path '*.git/relay-hooks/*' ! -name 'pre-receive*' \
  -o -path '*.git/hooks/reference-transaction' -o -path '*.git/hooks/pre-auto-gc' \)
```

- From 0.7 to 0.9, a push ran an `update`, `post-receive`, `post-update` or `reference-transaction` in `relay-hooks`.
- Every version ran a `reference-transaction` or `pre-auto-gc` in `hooks`, or in the directory that `core.hooksPath` in
  the repository's `config` names, when it refreshed the repository.
- Up to 0.6, a push ran every hook in the directory that `relay.hooks` names. A push still runs those that are in
  `/usr/local/lib/git-relay/hooks`.

Give what such a hook did another place.

## 8. Make the link to the hook

The new program refuses every push, with `the server's pre-receive hook is not git-relay's; ask the server's owner`,
until `/usr/local/lib/git-relay/hooks/pre-receive` is a link to it. Only root can make it. Make it now, which changes
nothing for the old program, and check that `git` can reach it. The last command prints nothing when it cannot:

```sh
install -d -m 755 /usr/local/lib/git-relay /usr/local/lib/git-relay/hooks &&
  ln -sfT /usr/local/bin/git-relay /usr/local/lib/git-relay/hooks/pre-receive &&
  runuser -u git -- test /usr/local/lib/git-relay/hooks/pre-receive -ef /usr/local/bin/git-relay && echo linked
```

## 9. Prepare the configuration file

The new program refuses a configuration file that has a setting it does not know. Work on a copy, `config.new`:

- **From 0.3 to 0.6**, copy the file. Delete `gitleaks` and `hooks` from the copy, and the whole `[bash]` section.
  Without `hooks`, git-relay looks where section 8 put the link. A file must set something: keep `root` if nothing else
  is left.

  ```sh
  cp -p /etc/git-relay/config /etc/git-relay/config.new
  ```

- **Up to 0.2**, settings came from the environment and from `/etc/git-relay/env`. Write `config.new` as
  [the setup runbook](set-up-a-server.md#6-write-the-configuration-file) shows, owned by root and readable by both
  users, with each setting that you had changed and absolute paths:

  | Variable | Setting |
  | --- | --- |
  | `GIT_RELAY_APP_ID` | `publisher.credentials.github.appId` |
  | `GIT_ROOT` | `relay.root` |
  | `GIT_SHELL` | `relay.gitShell` |
  | `GIT_RELAY_FETCH_TIMEOUT` | `relay.fetchTimeout` |
  | `GIT_RELAY_SOCKET` | `publisher.socket` |
  | `STATE_DIRECTORY`, set by `StateDirectory=` in the unit | `publisher.state` |
  | `GIT_RELAY_PUSH_TIMEOUT` | `publisher.pushTimeout` |
  | `GIT_RELAY_PROTOCOLS` | `publisher.protocols` |

Then have the new program read the copy, in every command you run from this shell:

```sh
export GIT_RELAY_CONFIG=/etc/git-relay/config.new
```

## 10. Write a policy in place of the old rules

[Install a policy](install-a-policy.md). The old program does not read it. Nothing that `git-relay policy` set for a
repository is read any more, so write the rules of `git-relay-status.txt` into your policy, in Rego. The example accepts
every Dolt ref, not only the ones opted in.

The new program does not scan for secrets by itself. To go on scanning, [add the check](add-a-check.md), listing it in
`config.new`: the old program refuses a configuration file that lists one. A check also runs on pushes to a repository
without a GitHub address, and one that fails or does not finish refuses them. Then test the policy with the new program:

```sh
./git-relay policy test
```

## 11. Copy the policy

The policy that you have goes on serving while you change a copy. Neither `policy.new` nor `policy.old` may exist yet:
`cp` and `mv` would put one directory inside the other. `-L` copies what a symbolic link leads to, so that no edit of
the copy reaches the policy in use:

```sh
cp -aL /etc/git-relay/policy /etc/git-relay/policy.new
```

## 12. Say which repositories may be added

The new program [adds a repository on its first use](../features/fetching.md#a-repository-that-is-not-on-the-server),
and [`input.on_server`](../interfaces/policy.md#the-facts) is how a policy says which. Without a rule on it, a key can
add whatever your policy admits. The rule cannot go into the policy that 0.7 is using: 0.7 does not load one that reads
the fact, and refuses everything.

- **Up to 0.6**, the example that you installed in section 10 has the rule, in `repos/names.rego`, and
  [Install a policy](install-a-policy.md) says how to fit it. A policy of your own needs one too.
- **From 0.7**, add the rule to `repos/` in the copy of section 11, in a new file, `names.rego` below. If the folder has
  a file of that name already, take another. To add the repositories of one owner, copy the example's, then put the
  owner's name, in lower case, in place of `acme` in it:

  ```sh
  cp examples/policy/repos/names.rego /etc/git-relay/policy.new/repos/names.rego
  ```

To go on [adding every repository by hand](add-a-repository.md), have that file hold this rule instead, and delete the
example's `names_test.rego` beside it, if it is there:

```rego
package relay.repos

deny contains "only repositories on the server may be used" if not input.on_server
```

Otherwise `git` must be able to write to `relay.root`:

```sh
runuser -u git -- test -w /srv/git && echo writable
```

## 13. Rewrite the copy of the policy

The new program tells the policy [other facts](../interfaces/policy.md#the-facts). It does not load a policy that reads
one of the old names, and then refuses every fetch and push. A few old expressions load and
[mean something else](#what-loads-and-means-something-else).

1. Rewrite the rules and tests of the copy with [the table](#the-facts). If your policy is the example with few edits,
   it can be less work to copy `examples/policy` again and repeat them.
2. Look for [what loads and means something else](#what-loads-and-means-something-else).
3. From 0.7, add `"on_server": true` to the facts in the tests of `repos/`, or the rule of section 12 refuses them.
4. Give every rule a test with a push that it must refuse. A test that makes up an `input` with the old names does not
   fail to load, and one that expects no refusal passes. Then test the copy with the new program, which names the file
   and line of each old fact it finds. It can stop at the errors of one folder, so repeat until it passes:

   ```sh
   ./git-relay policy test /etc/git-relay/policy.new
   ```

5. Have each [check](../interfaces/checks.md#what-it-prints) write full object IDs in `commit`, or leave it out. A
   shortened one now refuses the push. The example gitleaks check writes full ones.
6. From 0.7, if you use the example gitleaks check, install it again: the old one can leave files behind when it runs
   out of time. Merge edits of your own into the new script first. The old program runs the new script too:

   ```sh
   install -D -m 755 examples/checks/gitleaks /etc/git-relay/checks/gitleaks
   ```


### The facts

`input.operation`, `input.on_server` and `input.action` are as they were; 0.7 had no `input.on_server`. In every folder:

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

### What loads and means something else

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

## 14. Read what is refused whatever the policy says

Some pushes that the old program took are now
[refused whatever the policy says](../features/pushing.md#refused-whatever-the-policy-says):

- **Up to 0.8**, a tag that leads to its commit over more than 100 other tags.
- **Up to 0.6**, all that the page lists, in a repository without a GitHub address too, where a `user-*` key could push
  anything Git allows. Push in parts, and keep other refs elsewhere. A tag or Dolt ref there cannot be moved to
  something that leads to no commit.

## 15. Replace the program

If you prepared `config.new` or `policy.new`, put it in place first, and go on at once: the old program may refuse
everything with it.

- **Up to 0.6**:

  ```sh
  unset GIT_RELAY_CONFIG && mv /etc/git-relay/config.new /etc/git-relay/config
  ```

- **From 0.7 or 0.8**. The old program cannot load the new policy, so nothing is added that the rule of section 12 would
  refuse:

  ```sh
  mv /etc/git-relay/policy /etc/git-relay/policy.old && mv /etc/git-relay/policy.new /etc/git-relay/policy
  ```

Then replace the program and the unit, and restart the publisher. The new program is renamed into place because the hook
is a link to its path, and Git accepts a push without the policy when nothing is there. The new unit makes the link
again whenever it is missing or wrong as the daemon starts. This overwrites edits to the unit's file: move them to
`systemctl edit git-relay-publisher` first.

```sh
install -m 755 git-relay /usr/local/bin/git-relay.new &&
  mv -T /usr/local/bin/git-relay.new /usr/local/bin/git-relay &&
  install -m 644 systemd/git-relay-publisher.service /etc/systemd/system/ &&
  systemctl daemon-reload &&
  systemctl restart git-relay-publisher
```

## 16. See that the server works

This refreshes every repository, and names each that fails:

```sh
systemctl is-active git-relay-publisher && runuser -u git -- git-relay repo sync && echo refreshed
```

Then fetch from a client, and push a new branch. [Troubleshoot refusals](troubleshoot-refusals.md) says what to do about
one that is refused.

## 17. Give Dolt refs the example's newer rules

This is for a policy that began as the example of an older version. There, whoever may push a Dolt ref can publish on it
what your rules for branches refuse, such as a change to `.github`. The example now refuses there a change to a
protected path, a merge of too many parents, and any file that Dolt does not write. See how yours differs:

```sh
diff -ru /etc/git-relay/policy examples/policy
```

Take over the files that only the example has: `dolt/file_type.rego`, `dolt/merges.rego`, `dolt/paths.rego`,
`dolt/protected_files.rego`, and `lib/content.rego`, which they read. Take `dolt/dolt_test.rego` too, which tests them.
`lib/content.rego` now holds the protected paths and the number of parents for branches as well, so take over
`branches/protected_files.rego` and `branches/merges.rego`, and write your own values into `lib/content.rego`. Then test
with `git-relay policy test`. An edit applies from the next request.

## 18. Rename the commands in your scripts

In cron jobs, units and scripts, write `git-relay repo status` and `git-relay repo sync` for `git-relay status` and
`git-relay sync`. Change scripts that read the `allow` and `protect` lines of `git-relay status`:
`git-relay repo status` has none.

## 19. Delete what the old version left

Do this once you are sure not to go back. None of it is read by the new program:

- the copies: `/root/git-relay-before`, `/etc/git-relay/policy.old`, `/root/served.txt` and `git-relay-status.txt`;
- up to 0.2, `/etc/git-relay/env`;
- up to 0.5, `/usr/local/share/git-relay-hooks`;
- up to 0.6, `/srv/git/.relay-settings.lock`, and `publish-policy` in each repository;
- from 0.7 to 0.9, the directory `relay-hooks` in each repository, with all that section 7 listed there. A
  `pre-receive.NUMBER` in it is what a push that was cut short left behind. Wait until the pushes that began before
  section 15 have ended:

  ```sh
  find /srv/git/ -mindepth 3 -maxdepth 3 -path '*.git/relay-hooks' -exec rm -r {} +
  ```

## Going back

You can return to the version you came from for as long as you have the copy of section 1. This puts back the program
and its unit, then the configuration file and the policy. What replaced those two stays beside them as `config.newer`
and `policy.newer`:

```sh
(
  set -e
  cd /root/git-relay-before
  install -m 755 git-relay /usr/local/bin/git-relay.new
  mv -T /usr/local/bin/git-relay.new /usr/local/bin/git-relay
  install -m 644 git-relay-publisher.service /etc/systemd/system/
  for name in config policy; do
    [ -e "$name" ] || continue
    mv -T "/etc/git-relay/$name" "/etc/git-relay/$name.newer"
    cp -a "$name" /etc/git-relay/
  done
  systemctl daemon-reload
  systemctl restart git-relay-publisher
)
```

The program goes first: the new one never meets the old policy without its rule on what may be added. Until the policy
is back, the old one may refuse everything. Then check the server as in section 16; up to 0.6 the command is
`git-relay sync`.

What still works with the old program:

- Repositories that you moved in section 2 or whose objects you replaced in section 3. All old versions serve real
  directories.
- Addresses that you corrected, and the link to the hook. From 0.7 to 0.9 the program makes its own link in each
  repository again.
- Repositories that the new program added. Up to 0.4, first hand each over with `git-relay switch OWNER/REPO on`. Up to
  0.6, opt in the Dolt refs of each with `git-relay policy OWNER/REPO --add REF`: the old program takes and shows no
  other.
- The rules that `git-relay policy` had set, unless you deleted `publish-policy`.

What going back does not undo:

- A push that the new program accepted is on GitHub, or on the server for a repository without an address.
- A name that you removed in section 2 is not served. Make its link again if clients still use it.
- Up to 0.6, the next refresh removes from the server the Dolt refs that are not opted in. GitHub keeps them.
- A hook that you deleted from `relay-hooks` or `hooks` is gone.

The old program again does what sections 2, 3 and 7 are there to end. It follows symbolic links below `relay.root`,
publishes objects through them, and runs hooks that a repository holds.
