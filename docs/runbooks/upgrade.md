---
description: Upgrades a server from 0.6 or newer without losing a ref, and says how to go back to the version it had.
audience: Whoever runs a git-relay server older than 0.10. Knows Git, SSH and systemd, and has root on the server.
---
# Upgrade

Find your version below, and do the sections it names from top to bottom. Sections 1 to 7 change nothing that is in use.
From [section 8](#8-keep-clients-out) to [section 13](#13-see-that-it-works-and-let-clients-in) nobody can fetch or
push. [Going back](#going-back) returns to the old version.

Do not replace the program alone. The new one refuses every push without the link that its unit makes, and with some
versions every fetch. Its first refresh deletes every branch, tag and Dolt ref that the upstream does not have.

| You run | Sections to do |
| --- | --- |
| 0.9 | 1, 2, 4, 6, 8, 9, 10, 11, 12, 13, 15 |
| 0.7 or 0.8 | 1, 2, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 15 |
| 0.6 | 1, 2, 3, 4, 7, 8, 9, 10, 11, 12, 13, 14, 15 |
| 0.5 or older | Only [From 0.5 or older](#from-05-or-older) |

Unpack the new release into a directory that every user may enter, such as one below `/opt`: below `/root`, the commands
that run as `git` fail. Run everything there, as root, in one bash shell. Every block can be run again after it failed
or was interrupted: correct the cause it names, and run the whole block once more.

## 1. Save what is in use

git-relay reads the configuration file that `GIT_RELAY_CONFIG` names, or `/etc/git-relay/config`. See whether systemd or
sshd sets that variable, and whether the unit has overrides:

```sh
systemctl show git-relay-publisher -p FragmentPath -p DropInPaths -p Environment -p EnvironmentFiles
sshd -T -C user=git,host=client,addr=192.0.2.1 | grep -i '^setenv'
grep -rs GIT_RELAY_CONFIG /etc/ssh /etc/environment "$(getent passwd git | cut -d: -f6)/.ssh"
```

The last two print nothing when nothing there sets it. If one of them names another file, put it in the first line
below. When they name different files, have them name one before you go on. The block reads your settings into the
shell. Run it again in every new shell:

```sh
export GIT_RELAY_CONFIG=/etc/git-relay/config
setting() { git config --file "$GIT_RELAY_CONFIG" --get "$1" || echo "$2"; }
root=$(setting relay.root /srv/git)
policy=$(setting relay.policy /etc/git-relay/policy)
program=/usr/local/bin/git-relay
unit=/etc/systemd/system/git-relay-publisher.service
version=$(grep -aom1 'lmarqs/git-relay.v[0-9.]*' "$program" | head -1 | grep -o '[0-9.]*$')
case $version in 0.6*) status=status ;; *) status='repo status' ;; esac
# The files that the command lines of your checks name, but for those of the system.
checks() {
  git config --file "$GIT_RELAY_CONFIG" --get-regexp '^check\..*\.command$' |
    tr ' ' '\n' | grep '^/' | grep -v '^/usr/bin/'
}
echo "git-relay ${version:-of an unknown version} serves $root, with the checks:" $(checks)
```

Make a new directory for the copies. It will hold all of `relay.root`, with what symbolic links and
`objects/info/alternates` there lead to. `du` shows how much room that takes at most, but for what `alternates` name. If
`/srv` has too little, use a directory on another disk that `git` can enter:

```sh
du -shLl "$root/"; df -h /srv
backup=$(mktemp -d /srv/git-relay-before.XXXXXX) && chgrp git "$backup" && chmod 750 "$backup" && echo "backup=$backup"
```

In a new shell, give `backup` the directory that this printed. Now save the program, its unit with the overrides, the
configuration file, the policy and the files of the checks. The App's key stays where it is and is not copied:

```sh
(
  set -eu
  umask 077
  [ ! -e "$backup/settings" ] || { echo 'saved already'; exit 0; }
  rm -rf "$backup/settings.part"
  mkdir "$backup/settings.part"
  for path in "$program" "$unit" "$unit.d" "$GIT_RELAY_CONFIG" "$policy" $(checks); do
    [ ! -e "$path" ] || cp -aL --parents "$path" "$backup/settings.part"
  done
  mv -T "$backup/settings.part" "$backup/settings"
  echo saved
)
```

## 2. Look at the repositories' own hooks

The new program runs no hook file that a repository holds. This lists those that old programs ran:

```sh
find "$root/" -mindepth 4 -maxdepth 4 \( -path '*.git/relay-hooks/*' ! -name 'pre-receive*' \
  -o -path '*.git/hooks/reference-transaction' -o -path '*.git/hooks/pre-auto-gc' \)
```

- From 0.7 to 0.9, a push ran an `update`, `post-receive`, `post-update` or `reference-transaction` in `relay-hooks`.
- Every version ran a `reference-transaction` or `pre-auto-gc` in `hooks`, or in the directory that `core.hooksPath` in
  the repository's `config` names, when it refreshed the repository.
- In 0.6, a push ran every hook in the directory that `relay.hooks` names. A push still runs those that are in
  `/usr/local/lib/git-relay/hooks`.

Give what such a hook did another place.

## 3. Prepare the configuration file

This is for 0.6. The new program refuses a configuration file that has a setting it does not know. Make a copy without
`gitleaks` and `hooks`: the new program finds its hook without the second. The copy always sets `relay.root`, because a
file must set something:

```sh
(
  set -eu
  new=$GIT_RELAY_CONFIG.new
  [ ! -e "$new" ] || { echo "$new is there already; delete it to start again"; exit 0; }
  cp -pL "$GIT_RELAY_CONFIG" "$new.part"
  for key in relay.gitleaks relay.hooks; do
    git config --file "$new.part" --unset-all "$key" || [ $? = 5 ]
  done
  git config --file "$new.part" relay.root "$root"
  mv -T "$new.part" "$new"
  cat "$new"
)
```

The new program does not scan for secrets by itself. To go on scanning, install [the example check](add-a-check.md) and
list it in the copy. The check needs gitleaks and `jq` on the `PATH` of the `git` user's SSH sessions:

```sh
install -D -m 755 examples/checks/gitleaks /etc/git-relay/checks/gitleaks &&
  git config --file "$GIT_RELAY_CONFIG.new" check.gitleaks.command /etc/git-relay/checks/gitleaks
```

A check also runs on pushes to a repository without an upstream, and one that fails or does not finish refuses them.

The new program writes to syslog what it does not tell clients, which 0.6 did not. Systemd's journal takes it.

## 4. Start a copy of the policy

Work on a copy, `policy.new`, until section 12 puts it in place as a whole. Up to 0.6, git-relay had its rules built in;
the new one has none and refuses everything without a policy, so from 0.6 the copy starts from the example:

```sh
(
  set -eu
  [ ! -e "$policy.new" ] || { echo "$policy.new is there already; delete it to start again"; exit 0; }
  case $version in 0.6*) from=examples/policy ;; *) from=$policy ;; esac
  rm -rf "$policy.new.part"
  cp -aL "$from" "$policy.new.part"
  if [ "$from" != "$policy" ]; then chown -R root:root "$policy.new.part"; chmod -R go=rX "$policy.new.part"; fi
  mv -T "$policy.new.part" "$policy.new"
  echo "copied $from"
)
```

**From 0.7 on**, go on with the next section of your version. **From 0.6**, make the copy say what the old program did:

1. Write down what the old program says of each repository. Its `allow` lines name the Dolt refs you opted in, and its
   `protect` lines the paths a push may not change. The new program prints neither, has no `git-relay policy` command
   and reads nothing that it set. The loop stops at the first repository that fails:

   ```sh
   (
     set -eu
     shopt -s dotglob nullglob # for OWNER/.github and its like; no owner's name begins with a dot
     for dir in "$root"/[!.]*/*.git; do
       repo=${dir#"$root"/} repo=${repo%.git}
       echo "== $repo"
       runuser -u git -- git-relay status "$repo"
     done > "$backup/rules.part"
     mv -T "$backup/rules.part" "$backup/rules"
     cat "$backup/rules"
   )
   ```

2. Write these rules into `policy.new`, in Rego. The protected paths of all repositories go into `lib/content.rego`.
   What holds for one repository needs a rule of its own on [`input.repo`](../interfaces/policy.md#the-facts). The
   example accepts every Dolt ref, not only the ones opted in.
3. Say which repositories may be added. The new program
   [adds one on its first use](../features/fetching.md#a-repository-that-is-not-on-the-server), which the old one never
   did. The example allows that below `acme/`. Put your own owner's name in its place, in lower case:

   ```sh
   for file in names.rego names_test.rego; do
     sed 's/acme/OWNER/g' "examples/policy/repos/$file" > "$policy.new/repos/$file"
   done
   ```

   To go on adding every repository by hand, write [the rule that refuses all](add-a-repository.md) to
   `repos/names.rego` instead, and delete `repos/names_test.rego`.
4. If you listed the check, uncomment the rules that refuse what it finds:

   ```sh
   sed -i '/^#$/,$ s/^# \{0,1\}//' "$policy.new/branches/secrets.rego" "$policy.new/dolt/secrets.rego"
   ```

5. Test the copy with the new program and the new configuration file:

   ```sh
   GIT_RELAY_CONFIG=$GIT_RELAY_CONFIG.new ./git-relay policy test "$policy.new"
   ```

The old program showed a fetch only the Dolt refs you had opted in. The new one shows every ref below `refs/dolt/` to
whoever may read the repository, and no policy hides one. Look at what each repository has there on GitHub, with your
own access to it:

```sh
git ls-remote https://github.com/OWNER/REPO 'refs/dolt/*'
```

## 5. Rewrite the copy of the policy

The new program tells the policy [other facts](../interfaces/policy.md#the-facts) than 0.7 and 0.8 did. It does not load
a policy that reads one of the old names, and then refuses every fetch and push. A few old expressions load and
[mean something else](#what-loads-and-means-something-else).

1. Rewrite the rules and tests of `policy.new` with [the table](#the-facts). If your policy is the example with few
   edits, it can be less work to start from `examples/policy` and repeat them. Then section 6 has nothing left to do:

   ```sh
   rm -rf "${policy:?}.new" && cp -r examples/policy "$policy.new" && chmod -R go=rX "$policy.new"
   ```

2. Look for [what loads and means something else](#what-loads-and-means-something-else).
3. From 0.7, say which repositories may be added. The new program
   [adds one on its first use](../features/fetching.md#a-repository-that-is-not-on-the-server), and without a rule on
   `input.on_server` a key can add whatever your policy admits. The example's rule allows that below `acme/`. Put your
   own owner's name in its place, in lower case, or write [the rule that refuses all](add-a-repository.md) to the file
   instead. If `repos/` has a `names.rego` of yours already, this leaves it: take another name.

   ```sh
   [ -e "$policy.new/repos/names.rego" ] ||
     sed 's/acme/OWNER/g' examples/policy/repos/names.rego > "$policy.new/repos/names.rego"
   ```

   Also add `"on_server": true` to the facts in the tests of `repos/`, or the new rule refuses them.
4. Give every rule a test with a push that it must refuse. A test that makes up an `input` with the old names does not
   fail to load, and one that expects no refusal passes. Then test the copy with the new program, which names the file
   and line of each old fact it finds. It can stop at the errors of one folder, so repeat until it passes:

   ```sh
   ./git-relay policy test "$policy.new"
   ```

5. Have each [check](../interfaces/checks.md#what-it-prints) write full object IDs in `commit`, or leave it out. A
   shortened one now refuses the push. The example gitleaks check writes full ones. Put a script that you change beside
   the one in use, with `.new` after its name: section 12 puts it in place.
6. From 0.7, if you use the example gitleaks check, put the new one beside it too: the old one can leave files behind
   when it runs out of time. Merge edits of your own into it. With another path in `check.gitleaks.command`, use that
   one here:

   ```sh
   install -m 755 examples/checks/gitleaks /etc/git-relay/checks/gitleaks.new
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
| `file.size` | `file.after.size`, and [a second rule](#a-limit-on-the-size-of-files) for a file that the branch deleted |
| `file.commit` | `file.commit.id` |
| `file.commit == ""` | `file.source == "merge_preview"` |
| `file.path`, for a file that Git joined | `file.after.id`, with `file.source == "clean_merge"` and an empty `path` |
| `input.checks.NAME` | `input.checks.NAME.findings` |
| `found.rule` | `found.rule.id` |
| `found.commit` | `found.commit.id` |

### A limit on the size of files

When the branch deleted a file that the default branch changed, `file.size` was the size of the file that is still in
the default branch. `file.after.size` is 0 there, so a rule on it alone no longer refuses such a file. Write two rules,
in every folder that had one on `file.size`. The condition of your own rules on who is held to them, here
`lib.unrestricted`, goes into both:

```rego
deny contains sprintf("%s is over %s", [lib.file_name(file.path, file.after.id), max_file]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	some file in input.files
	file.after.size > units.parse_bytes(max_file)
}

deny contains sprintf("%s is over %s", [file.path, max_file]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	some file in input.files
	file.conflict
	file.after.type == ""
	file.before.size > units.parse_bytes(max_file)
}
```

`lib.file_name` is in `examples/policy/lib/files.rego`: a file that Git joined has no path. A Dolt ref is never merged
into the default branch, so `dolt/` needs only the first rule.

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

## 6. Give Dolt refs the example's newer rules

This is for a policy that began as the example of 0.7, 0.8 or 0.9. Under it, whoever may push a Dolt ref can publish
there what your rules for branches refuse, such as a change to `.github`. The example now refuses there a change to a
protected path, a merge of too many parents, and any file that Dolt does not write.

1. Take over the files into `policy.new`:

   ```sh
   for file in lib/content dolt/file_type dolt/merges dolt/paths dolt/protected_files dolt/dolt_test \
     branches/protected_files branches/merges; do
     install -m 644 "examples/policy/$file.rego" "$policy.new/$file.rego" || break
   done
   ```

2. `lib/content.rego` now holds the protected paths and the largest number of parents, for branches and Dolt refs alike.
   The example's are `.github` and two. Write your own there: they are still in `branches/protected_files.rego` and
   `branches/merges.rego` of the policy in use. Repeat other edits of yours that this shows as lost:

   ```sh
   diff -ru "$policy" "$policy.new"
   ```

3. Add a test for each protected path and limit of your own, then test the copy:

   ```sh
   ./git-relay policy test "$policy.new"
   ```

## 7. Read what is refused whatever the policy says

Some pushes that the old program took are now
[refused whatever the policy says](../features/pushing.md#refused-whatever-the-policy-says):

- **Up to 0.8**, a tag that leads to its commit over more than 100 other tags.
- **In 0.6**, all that the page lists, in a repository without an upstream too, where a `user-*` key could push anything
  Git allows. Push in parts, and keep other refs elsewhere. A tag or Dolt ref there cannot be moved to something that
  leads to no commit.

## 8. Keep clients out

Stop your own jobs that run git-relay or change something in `relay.root`. Then take away the link by which `sshd`
starts git-relay, and see what `git` still runs:

```sh
rm -f "$root/git-shell-commands/git-serve"; ps -u git -o pid,etime,args
```

A client is now told `fatal: unrecognized command 'git-serve'`. Repeat the block until the list holds nothing but lines
of `sshd` and `systemd`: a push that had begun goes on until it ends. The publisher daemon keeps running.

If you let clients in again before the upgrade is done, start over at section 1 with a new directory for the copies. The
copy of section 9 is only good for as long as nobody pushes.

## 9. Copy the Git root

The copy has every repository with its refs, objects, hooks and `config`. Section 10 takes repositories from it, and a
ref that the first refresh deletes is only there afterwards. The block compares the copy with the original byte by byte,
so it reads everything twice.

Then it makes each repository in the copy whole. The new program follows no symbolic link below `relay.root`, and
publishes nothing from a repository whose objects are links or are borrowed through `objects/info/alternates`. In the
copy, what such links lead to stands in their place:

```sh
(
  set -eu
  root=$(readlink -e "$root") copy=$backup/git.part
  as_git() { runuser -u git -- git -C "$copy/$name" "$@"; }
  [ ! -e "$backup/git" ] || { echo 'copied already'; exit 0; }
  [ ! -e "$root/git-shell-commands/git-serve" ] || { echo 'do section 8 first'; exit 1; }
  rm -rf "$copy"
  cp -a "$root" "$copy"
  diff -r --no-dereference "$root" "$copy"
  (cd "$root" && find -L . -mindepth 2 -maxdepth 2 -type d -printf '%P\n') |
    LC_ALL=C grep -xiE '[a-z0-9][a-z0-9._-]*/[a-z0-9._-]+\.git' | grep -vi '\.\..*\.git$' | sort > "$backup/served"
  declare -A first
  while read -r name; do
    from=$(readlink -e "$root/$name") keep=${first[$from]:=$name}
    # A second name of a repository that is in the root itself.
    if grep -qxF "${from#"$root"/}" "$backup/served"; then keep=${from#"$root"/}; fi
    echo "$name $keep"
    [ "$name" = "$keep" ] || continue
    if [ "$from" != "$root/$name" ]; then
      if [ -L "$copy/${name%/*}" ]; then rm "$copy/${name%/*}"; fi
      mkdir -p "$copy/${name%/*}"
      rm -rf "${copy:?}/$name"
      cp -a "$from" "$copy/$name"
      diff -r --no-dereference "$from" "$copy/$name" >&2
    fi
    if [ -n "$(find "$copy/$name/objects" -type l -print -quit)" ]; then
      rm -rf "$copy/$name/objects"
      cp -aL "$from/objects" "$copy/$name/objects"
      diff -r "$from/objects" "$copy/$name/objects" >&2
    fi
    chown -hR git:git "$copy/$name"
    chmod -R u+rwX,g+rX "$copy/$name"
    if [ -s "$copy/$name/objects/info/alternates" ]; then
      echo "$from/objects" > "$copy/$name/objects/info/alternates"
      as_git repack -adkq
      rm "$copy/$name/objects/info/alternates"
    fi
    said=$(as_git fsck --connectivity-only --no-dangling 2>&1) || { echo "$name: $said" >&2; exit 1; }
  done < "$backup/served" > "$backup/names"
  mv -T "$copy" "$backup/git"
  echo copied
)
```

If it names a repository with missing objects, that repository is damaged already. Repair it, or move it out of
`relay.root`, and run the block again.

## 10. Put whole repositories in place of links

This puts the copy of a repository in the place of each that is behind a symbolic link, has links among its objects or
borrows objects. It prints nothing but `done` when there are none. It needs room in `relay.root` for these repositories:

```sh
(
  set -eu
  cd -P "$root"
  [ -e "$backup/git" ] || { echo 'do section 9 first'; exit 1; }
  [ ! -e git-shell-commands/git-serve ] || { echo 'do section 8 first'; exit 1; }
  rm -rf .replacing.*
  while read -r name keep; do
    owner=${name%/*}
    if [ "$name" != "$keep" ]; then
      if [ -L "$owner" ]; then rm "$owner"; fi
      if [ -L "$name" ]; then rm "$name"; fi
      echo "$name is now $keep"
    elif [ -L "$owner" ] || [ -L "$name" ] || [ ! -d "$name" ] || [ -s "$name/objects/info/alternates" ] ||
      [ -n "$(find "$name/objects" -type l -print -quit)" ]; then
      new=$(mktemp -d .replacing.XXXXXX)
      cp -a "$backup/git/$name" "$new/new"
      if [ -L "$owner" ]; then rm "$owner"; fi
      [ -d "$owner" ] || install -d -o git -g git -m 755 "$owner"
      if [ -d "$name" ]; then mv -T "$name" "$new/old"; fi
      mv -fT "$new/new" "$name"
      rm -rf "$new"
      echo "$name is whole"
    fi
  done < "$backup/names"
  echo done
)
```

Of several names for one repository, only one goes on: the one that is a directory in the root or, when all are links,
the first in the alphabet. To keep another, put it at the end of each line of that repository in `$backup/names` before
you run the block. Give clients the new name of each that `is now` another, and look for the old one in your policy.

What the links led to stays where it was, and nothing uses it any more. `relay.root` itself may still be a link: to keep
the repositories on another disk, move the whole root there.

## 11. See what the first refresh deletes

The first refresh by the new program makes each repository equal its upstream. It deletes every branch, tag and Dolt ref
that the upstream does not have, and resets those that differ. So the address has to name the right upstream first.

**The addresses.** This lists each repository whose address is not plainly `https://github.com/OWNER/REPO`. It never
prints an address, which can hold a password, and does not list a repository without one:

```sh
(
  cd -P "$root" && shopt -s dotglob nullglob
  plain='^https://github\.com/[A-Za-z0-9-]+/[A-Za-z0-9_-][A-Za-z0-9._-]*$'
  for dir in [!.]*/*.git; do
    address=$(runuser -u git -- git -C "$dir" config --get remote.github.url) || [ $? = 1 ] || address=unreadable
    [[ -z $address || $address =~ $plain ]] || echo "$dir"
  done
)
```

This shows one, with any password in it:

```sh
runuser -u git -- git -C "$root/OWNER/REPO.git" config --get-all remote.github.url
```

- **To publish**, it must be `https://github.com/OWNER/REPO`, without a user, password or port. The GitHub App gives a
  login for no other form, so with `git@github.com:OWNER/REPO` every push is refused.
- **To be served at all**, it must say a host, an owner and a repository's name, as `https://HOST/OWNER/REPO` and
  `git@HOST:OWNER/REPO` do. A repository on another host than github.com can be fetched but not pushed. A plain path, a
  part that is empty, `.` or `..`, and in an address with `://` a `?` or a `#` are refused.

Before you change an address, look with your own access at the repository that the new one names. It must be the one
that the old one meant, and not another of the same name: the refresh deletes whatever that one lacks. Then set it:

```sh
runuser -u git -- git -C "$root/OWNER/REPO.git" config remote.github.url https://github.com/OWNER/REPO
```

**The refs.** This asks each upstream, and lists the refs of the server that differ from it:

```sh
(
  cd -P "$root" && shopt -s dotglob nullglob
  for dir in [!.]*/*.git; do
    repo=${dir%.git}
    said=$(runuser -u git -- git-relay $status "$repo") || { echo "NOT COMPARED: $repo"; continue; }
    grep '^differs ' <<< "$said" | while read -r _ ref; do
      runuser -u git -- git -C "$dir" rev-parse -q --verify "$ref" > /dev/null || continue
      count=$(runuser -u git -- git -C "$dir" rev-list --count "$ref" --not --glob='refs/relay/*')
      echo "$repo $ref: $count commits only here"
    done
  done
  echo done
)
```

A ref with `0 commits only here` loses no commit, only its name or its old place. Do not go on while a repository is
`NOT COMPARED`, or while the command warns that it compares with the last fetch: the upstream did not answer. When all
refs of a repository are listed, its address may name the wrong repository.

After the upgrade, the other commits are only in the copy. To keep a branch, write it to a file:

```sh
runuser -u git -- git -C "$backup/git/OWNER/REPO.git" bundle create - refs/heads/NAME > /root/NAME.bundle
```

Take the file to your own machine and, in a clone from GitHub, run
`git fetch NAME.bundle refs/heads/NAME:refs/heads/NAME`. Then push the branch to GitHub.

## 12. Replace the program

This puts the program, the unit and what you prepared in place, and restarts the publisher daemon. It overwrites edits
to the unit's file: move them to `systemctl edit git-relay-publisher` first. The program is renamed into place because
the hook is a link to its path, and Git accepts a push without the policy when nothing is there:

```sh
(
  set -eu
  [ -e "$backup/settings" ] && [ -e "$backup/git" ] || { echo 'do sections 1 and 9 first'; exit 1; }
  [ ! -e "$root/git-shell-commands/git-serve" ] || { echo 'do section 8 first'; exit 1; }
  install -m 755 git-relay "$program.new"
  mv -fT "$program.new" "$program"
  install -m 644 systemd/git-relay-publisher.service "$unit"
  for path in "$GIT_RELAY_CONFIG" "$policy" $(checks); do
    rm -rf "$path.out"
    [ -e "$path.new" ] || continue
    if [ -d "$path" ]; then mv -T "$path" "$path.out"; fi
    mv -fT "$path.new" "$path"
    rm -rf "$path.out"
    echo "replaced $path"
  done
  systemctl daemon-reload
  systemctl restart git-relay-publisher
)
```

The unit makes the link `/usr/local/lib/git-relay/hooks/pre-receive` as the daemon starts, whenever it is missing or
wrong. Without it every push is refused, with
`the server's pre-receive hook is not git-relay's; ask the server's owner`.

## 13. See that it works, and let clients in

Now the first refresh comes, of every repository. It names each that fails:

```sh
hook=/usr/local/lib/git-relay/hooks/pre-receive
systemctl is-active git-relay-publisher && runuser -u git -- test "$hook" -ef "$program" &&
  runuser -u git -- test -x "$hook" && runuser -u git -- git-relay policy test &&
  runuser -u git -- git-relay repo sync && echo ready
```

To have repositories added on their first use, `git` must be able to write to `relay.root`:

```sh
runuser -u git -- test -w "$root" && echo writable
```

Without `ready`, correct what it names and run the block again. Only a repository whose upstream is gone for good may go
on failing: its clients are refused, and the others are served. Then give `sshd` its link back, and start again the jobs
that you stopped:

```sh
ln -sfT "$program" "$root/git-shell-commands/git-serve"
```

Then fetch from a client, and push a new branch. [Troubleshoot refusals](troubleshoot-refusals.md) says what to do about
one that is refused.

## 14. Rename the commands in your scripts

In cron jobs, units and scripts, write `git-relay repo status` and `git-relay repo sync` for `git-relay status` and
`git-relay sync`. Change scripts that read the `allow` and `protect` lines of `git-relay status`:
`git-relay repo status` has none.

## 15. Delete what the old version left

Do this once you are sure not to go back, and need no ref from the copy any more. The new program reads none of it:

- the directory of the copies, which `echo "$backup"` shows;
- what the links of section 10 led to;
- from 0.6, `.relay-settings.lock` in `relay.root`, and `publish-policy` in each repository;
- from 0.7 to 0.9, the directory `relay-hooks` in each repository, with all that section 2 listed there. A
  `pre-receive.NUMBER` in it is what a push that was cut short left behind:

  ```sh
  find "${root:?}/" -mindepth 3 -maxdepth 3 -path '*.git/relay-hooks' -exec rm -r {} +
  ```

## Going back

You can return to the version you came from for as long as you have the directory of the copies. The repositories stay
as they are, with all that was pushed since.

1. In a new shell, run the block of section 1 that reads your settings, and set `backup`.
2. Do [section 8](#8-keep-clients-out).
3. Put back the program, the unit with its overrides, the configuration file, the policy and the checks. What was there
   goes to a new directory `newer.*` beside the copies, and what the old version did not have is taken away:

   ```sh
   (
     set -eu
     [ -e "$backup/settings" ] || { echo "$backup holds no settings"; exit 1; }
     [ ! -e "$root/git-shell-commands/git-serve" ] || { echo 'do section 8 first'; exit 1; }
     newer=$(mktemp -d "$backup/newer.XXXXXX")
     put_back() {
       if [ -e "$1" ]; then cp -a --parents "$1" "$newer"; fi
       rm -rf "$1.back" "$1.out"
       if [ ! -e "$backup/settings$1" ]; then rm -rf "$1"; return; fi
       cp -a "$backup/settings$1" "$1.back"
       if [ -d "$1" ]; then mv -T "$1" "$1.out"; fi
       mv -fT "$1.back" "$1"
       rm -rf "$1.out"
     }
     for path in "$program" "$unit" "$unit.d" "$GIT_RELAY_CONFIG" "$policy"; do put_back "$path"; done
     for path in $(checks); do
       [ ! -e "$backup/settings$path" ] || put_back "$path"
     done
     systemctl daemon-reload
     systemctl restart git-relay-publisher
   )
   ```

4. See that it works. In 0.6 the command is `git-relay sync`:

   ```sh
   systemctl is-active git-relay-publisher && runuser -u git -- git-relay repo sync && echo ready
   ```

5. Let clients in with the last block of [section 13](#13-see-that-it-works-and-let-clients-in).

What still works with the old program:

- Repositories that section 10 made whole, and addresses that you corrected.
- The link to the hook. From 0.7 to 0.9 the program makes its own link in each repository again.
- Repositories that the new program added. In 0.6, opt in the Dolt refs of each with
  `git-relay policy OWNER/REPO --add REF`: the old program takes and shows no other.
- In 0.6, the rules that `git-relay policy` had set, unless you deleted `publish-policy`.

What going back does not undo:

- A push that the new program accepted is in the upstream, or on the server for a repository without one.
- A ref that the first refresh deleted is only in the copy. Take it from there as section 11 says: the old program
  deletes it again when the upstream does not have it.
- A name that section 10 took away is not served. Make its link again if clients still use it.
- In 0.6, the next refresh removes from the server the Dolt refs that are not opted in. GitHub keeps them.
- A hook that you deleted from `relay-hooks` or `hooks` is only in the copy.

The old program again follows symbolic links below `relay.root`, publishes objects through them, and runs hooks that a
repository holds.

## From 0.5 or older

[Set up a new server](set-up-a-server.md) and bring each repository over: it is added from GitHub on its first use, or
[by hand](add-a-repository.md). Keep the old server, and let nobody fetch or push there any more: each request deletes
what the upstream does not have. To keep refs that are only there, write them all to a file, as root on the old server.
Take what you need from it with `git fetch`:

```sh
runuser -u git -- git -C /srv/git/OWNER/REPO.git bundle create - --all > /root/REPO.bundle
```
