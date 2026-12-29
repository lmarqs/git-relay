---
description: Upgrades a server from 0.6 or newer without losing a ref, and says how to go back to the version it had.
audience: Whoever runs a git-relay server older than 0.10. Knows Git, SSH and systemd, and has root on the server.
---
# Upgrade

This page upgrades a server that is set up as the pages of its version said. [Section 1](#1-see-whether-this-page-fits)
finds out. For every other server, and for 0.5 and older, set up a new one and
[bring each repository over](#a-server-that-this-page-does-not-fit).

Do not replace the program alone. The new one refuses every push without the link that its unit makes, and with some
versions every fetch. Its first refresh deletes every branch, tag and Dolt ref that the upstream does not have.

| You run | Sections to do, in this order |
| --- | --- |
| 0.9 | 1, 3, 5 to 9 |
| 0.7 or 0.8 | 1, 3 to 9 |
| 0.6 | 1, 2, 3, 6 to 9 |

Sections 1 to 5 change nothing that is in use. From section 6 to section 9 nobody can fetch or push.
[Going back](#going-back) returns to the old version. Unpack the new release into a directory that every user may enter,
such as one below `/opt`: below `/root`, the commands that run as `git` fail. Run everything there, as root, in one bash
shell. Every block can be run again after it failed or was interrupted: correct the cause it names, and run the whole
block once more.

## 1. See whether this page fits

This reads your settings into the shell. Run it again in every new shell:

```sh
config=/etc/git-relay/config check=/etc/git-relay/checks/gitleaks hooks=/usr/local/lib/git-relay/hooks
program=/usr/local/bin/git-relay unit=/etc/systemd/system/git-relay-publisher.service
setting() { git config --file "$config" --get "$1" || echo "$2"; }
root=$(readlink -e "$(setting relay.root /srv/git)")
policy=$(setting relay.policy /etc/git-relay/policy) policy=${policy%/}
version=$(grep -aom1 'lmarqs/git-relay.v[0-9.]*' "$program" | head -1 | grep -o '[0-9]*\.[0-9]*' | head -1)
case $version in 0.6) status=status ;; *) status='repo status' ;; esac
# The repositories below a directory. dotglob is for OWNER/.github and its like; no owner's name begins with a dot.
repos() (cd "$1" && shopt -s dotglob nullglob && echo [!.]*/*.git)
above="/usr/local /usr/local/bin /usr/local/lib /usr/local/lib/git-relay $hooks" # the directories above the hook
stopped() { [ -e "${backup:?}/complete" ] && [ ! -e "$root/git-shell-commands/git-serve" ]; }
```

The page fits when all of this is true:

- The settings are in `/etc/git-relay/config`, and nothing sets `GIT_RELAY_CONFIG`. The unit is the release's, without
  edits or overrides. No link leads to the settings, the policy, the program, the unit or the hook.
- The only check is the release's gitleaks example, in its usual place, or there is none.
- There is no hook of your own: none beside git-relay's link, none in a repository, and none in its `config`.
- Each repository is a directory in `relay.root`, or a link to one outside it that no other name there leads to.
- Each repository has its objects itself. It borrows none through `objects/info/alternates`, and has no symbolic link in
  it but those to git-relay.
- Each repository's address is plainly `https://HOST/OWNER/REPO`, without a user, password or port, or it has none.

This tests it, once, before you do anything else. It changes nothing, and never prints an address:

```sh
said=$(
  exec 2>&1 # so that a command that fails here counts as a NO
  home=$(getent passwd git | cut -d: -f6) plain='^https://[a-z0-9.-]+(/[A-Za-z0-9_-][A-Za-z0-9._-]*){2}$'
  no() { echo "NO: $*"; }
  none() { if [ -n "$2" ]; then no "$1:" $2; fi; } # none WHAT FOUND
  cd "${root:-/nonexistent}" || exit 1
  if ! [ -f "$config" ]; then no "there is no $config"; fi
  case $version in 0.6 | 0.7 | 0.8 | 0.9) ;; *) no "the program's version is ${version:-unknown}" ;; esac
  if ! [ "$home/git-shell-commands/git-serve" -ef "$program" ]; then no "git-serve is not $program"; fi
  for path in "$config" "$program" "$unit" "$policy" "$check" "$hooks"; do
    if [ "$(readlink -m "$path")" != "$path" ]; then no "$path is behind a link"; fi
    if [ -e "$path.new" ]; then no "$path.new is there already"; fi
  done
  none 'GIT_RELAY_CONFIG is set' "${GIT_RELAY_CONFIG-}$(
    grep -rlsE '^[^#]*GIT_RELAY_CONFIG' /etc/ssh /etc/environment /etc/security /etc/systemd "$home/.ssh")"
  case $(sha256sum < "$unit") in 50564003279d0d65461f*) ;; *) no "$unit is not the release's" ;; esac
  none 'the unit has overrides' "$(systemctl show git-relay-publisher -p DropInPaths --value |
    tr ' ' '\n' | grep -v '^/usr/lib/systemd/system/service.d/')"
  found=$(git config --file "$config" --get-regexp '^check\..*\.command$')
  if [ "$found" = "check.gitleaks.command $check" ]; then
    case $(sha256sum < "$check") in 35c24f79074ff3493ff1* | e179292583c9aeb0032d*) ;; *) no "$check has edits" ;; esac
  else none 'a check of your own' "$found"; fi
  if [ "$(setting relay.hooks "$hooks")" != "$hooks" ]; then no 'relay.hooks is set'; fi
  if [ -e "$hooks" ]; then none 'hooks of your own' "$(find "$hooks" -mindepth 1 ! -lname "$program")"; fi
  declare -A name_of
  for dir in $(repos .); do
    as_git() { runuser -u git -- git --git-dir="$root/$dir" "$@"; }
    if ! as_git rev-parse --git-dir > /dev/null; then no "$dir is no repository that git can read"; continue; fi
    real=$(readlink -e "$dir")
    none "$dir is also" "${name_of[$real]-}"
    name_of[$real]=$dir
    if [ -L "${dir%/*}" ]; then no "${dir%/*} is a link"; fi
    if [ -L "$dir" ]; then case $real in "$root"/*) no "$dir is a link into $root" ;; esac; fi
    none "$dir has links in it" "$(find "$dir/" -type l ! -name '*.sample' ! -lname "$program")"
    if [ -s "$dir/objects/info/alternates" ]; then no "$dir borrows objects"; fi
    none "$dir has hooks of its own" "$(as_git config --get-regexp '^(core\.hookspath|hook\.)'
      find "$dir/" -mindepth 2 -maxdepth 2 -path '*hooks/*' ! -name '*.sample' ! -type l)"
    found=$(as_git config --get-all remote.github.url)
    if [ -n "$found" ] && ! [[ $found =~ $plain ]]; then no "$dir has another address"; fi
  done
)
echo "${said:-git-relay $version in $root: this page fits}"
```

It ends with `this page fits`, or says what does not. In that case,
[set up a new server](#a-server-that-this-page-does-not-fit).

## 2. Prepare the configuration file

This is for 0.6. The new program refuses a configuration file that has a setting it does not know. Make a copy without
`gitleaks` and `hooks`. It always sets `relay.root`, because a file must set something:

```sh
(
  set -e
  cp -p "$config" "$config.new"
  git config --file "$config.new" relay.root "$root"
  for key in relay.gitleaks relay.hooks; do
    git config --file "$config.new" --unset-all "$key" || [ $? = 5 ] # 5: it was not set
  done
  cat "$config.new"
)
```

The new program does not scan for secrets by itself. To go on scanning, lay [the example check](add-a-check.md) ready
and list it in the copy. It needs gitleaks and `jq` on the `PATH` of the `git` user's SSH sessions:

```sh
install -D -m 755 examples/checks/gitleaks "$check.new" &&
  git config --file "$config.new" check.gitleaks.command "$check"
```

A check also runs on pushes to a repository without an upstream, and one that fails or does not finish refuses them.

## 3. Start a copy of the policy

Work on a copy, `policy.new`, until section 8 puts it in place as a whole. 0.6 had its rules built in; the new program
has none and refuses everything without a policy, so from 0.6 the copy starts from the example:

```sh
case $version in 0.6) from=examples/policy ;; *) from=$policy ;; esac
if [ -e "$policy.new" ]; then echo "$policy.new is there already; delete it to start again"; else
  rm -rf "$policy.part" && cp -rL "$from" "$policy.part" && chmod -R go=rX "$policy.part" &&
    mv -T "$policy.part" "$policy.new"
fi
```

**From 0.7 on**, go on with the next section of your version. **From 0.6**, make the copy say what the old program did:

1. Print what the old program says of each repository, and keep it. Its `allow` lines name the Dolt refs you opted in,
   and its `protect` lines the paths a push may not change. The new program does not read them:

   ```sh
   for dir in $(repos "$root"); do echo "== $dir"; runuser -u git -- git-relay status "${dir%.git}" || break; done
   ```

2. Write these rules into `policy.new`, in Rego. The protected paths of all repositories go into `lib/content.rego`.
   What holds for one repository needs a rule of its own on [`input.repo`](../interfaces/policy.md#the-facts). The
   example accepts every Dolt ref, not only the ones opted in.
3. Say which repositories may be added. The new program
   [adds one on its first use](../features/fetching.md#a-repository-that-is-not-on-the-server), which the old one never
   did. The example allows that below `acme/`: put your own owner's name, in lower case, in its place in
   `repos/names.rego` and `repos/names_test.rego`. To go on adding every repository by hand, write
   [the rule that refuses all](add-a-repository.md) to the first instead, and delete the second.
4. If you listed the check, uncomment the rules that refuse what it finds:

   ```sh
   sed -i '/^#$/,$ s/^# \{0,1\}//' "$policy.new/branches/secrets.rego" "$policy.new/dolt/secrets.rego"
   ```

5. Test the copy: `GIT_RELAY_CONFIG=$config.new ./git-relay policy test "$policy.new"` ends with `PASS`.

The old program showed a fetch only the Dolt refs you had opted in. The new one shows all that GitHub has to whoever may
read the repository, and no policy hides one: look with `git ls-remote https://github.com/OWNER/REPO 'refs/dolt/*'`.
Some pushes are now [refused whatever the policy says](../features/pushing.md#refused-whatever-the-policy-says), in a
repository without an upstream too, where a `user-*` key could push anything Git allows.

## 4. Rewrite the copy of the policy

The new program tells the policy [other facts](../interfaces/policy.md#the-facts) than 0.7 and 0.8 did. It does not load
a policy that reads one of the old names, and then refuses every fetch and push.

1. Rewrite the rules and tests of `policy.new` with [the table](#the-facts). Take over `files.rego`, `people.rego` and
   their tests from `examples/policy/lib`, which section 5 needs. With few edits of your own, it can be less work to
   copy `examples/policy` in the place of `policy.new` and repeat them there.
2. Look for [what loads and means something else](#what-loads-and-means-something-else).
3. From 0.7, say which repositories may be added, as step 3 of [section 3](#3-start-a-copy-of-the-policy) does: take
   over the example's `repos/names.rego` and `repos/names_test.rego`, under other names if you have such files. Add
   `"on_server": true` to the facts in your own tests of `repos/`, or the new rule refuses them.
4. Give every rule a test with a push that it must refuse. A test that makes up an `input` with the old names does not
   fail to load, and one that expects no refusal passes. Then run `./git-relay policy test "$policy.new"`. It can stop
   at the errors of one folder, so repeat until it passes.
5. From 0.7, if you use the check, lay the new one ready with `install -m 755 examples/checks/gitleaks "$check.new"`.
   The old one can leave files behind.

A tag that leads to its commit over more than 100 other tags is now
[refused whatever the policy says](../features/pushing.md#refused-whatever-the-policy-says).

### The facts

`input.repo` and `input.actor` are in every folder, the others in `branches/`, `tags/` and `dolt/`. `input.operation`,
`input.on_server` and `input.action` are as they were; 0.7 had no `input.on_server`.

| Old | New |
| --- | --- |
| `input.repo`, as `OWNER/REPO` | `input.repo.owner.name` and `input.repo.name` |
| `input.actor` | `input.actor.name` |
| `input.name` | `input.ref.name` |
| `input.target` | `input.target.name` |
| `input.on_github` | `input.remote.host != ""`, or `input.remote.host == "github.com"` |
| `not input.on_github` | `input.remote.host == ""` |
| `input.default_branch` | `input.default_branch.name`. [Empty when GitHub does not tell it](../interfaces/policy.md#the-default-branch), where it was the name in the server's own HEAD |
| `some commit in input.commits` | The same, with `commit.new` as a further condition |
| `commit.author`, as `Name <email>` | `commit.author.name` and `commit.author.email` |
| `commit.parents`, a number | `count(commit.parents)` |
| `file.size` | `file.after.size`, and [a second rule](#a-limit-on-the-size-of-files) for a file that the branch deleted |
| `file.commit == ""` | `file.source == "merge_preview"` |
| `file.path`, for a file that Git joined | `file.after.id`, with `file.source == "clean_merge"` and an empty `path` |
| `input.checks.NAME` | `input.checks.NAME.findings` |
| `file.commit`, `found.rule`, `found.commit` | `file.commit.id`, `found.rule.id`, `found.commit.id` |

### A limit on the size of files

When the branch deleted a file that the default branch changed, `file.size` was the size of the file that is still in
the default branch. `file.after.size` is 0 there, so a rule on it alone no longer refuses such a file. Write two rules
in every folder that had one: one on `file.after.size`, and this one, both with your condition on who is held to them,
here `lib.unrestricted`. The example's `branches/file_size.rego` has both. `dolt/` needs only the first: a Dolt ref is
never merged into the default branch.

```rego
deny contains sprintf("%s is over %s", [file.path, max_file]) if {
	not lib.unrestricted(input.actor.name, input.remote.host)
	some file in input.files
	file.conflict
	file.after.type == ""
	file.before.size > units.parse_bytes(max_file)
}
```

### What loads and means something else

OPA finds an old name that is gone, and `==` between an object and a text. It does not find these. A rule that is always
true refuses too much. One that is never true, or stands behind `not`, lets pushes through.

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

## 5. Give Dolt refs the example's newer rules

This is for a policy that began as the example of 0.7, 0.8 or 0.9. Under it, whoever may push a Dolt ref can publish
there what your rules for branches refuse, such as a change to `.github`. The example now refuses there a change to a
protected path, a merge of too many parents, and any file that Dolt does not write.

1. Take over the files:

   ```sh
   (cd examples/policy && cp --parents lib/content.rego branches/{protected_files,merges}.rego \
     dolt/{file_type,merges,paths,protected_files,dolt_test}.rego "$policy.new") &&
     chmod -R go=rX "$policy.new" && echo done
   ```

2. `lib/content.rego` now holds the protected paths and the largest number of parents, for branches and Dolt refs alike.
   The example's are `.github` and two. Write your own there, and repeat other edits of yours that
   `diff -ru "$policy" "$policy.new"` shows as lost.
3. Add a test for each protected path and limit of your own. Then test the copy, and once more without the new rules:

   ```sh
   ./git-relay policy test "$policy.new" && without=$(mktemp -d) && cp -r "$policy.new/." "$without" &&
     rm "$without"/dolt/{file_type,merges,paths,protected_files}.rego && ! ./git-relay policy test "$without"
   ```

   The first run has to end with `PASS` alone. The second must fail, and name the tests of the new rules, such as
   `test_protected_files_are_refused`, `test_a_merge_of_three_is_refused` and `test_other_files_are_refused`.

## 6. Keep clients out, and copy everything

Make a new directory for the copies, on a disk with room for all of `relay.root` and what its links lead to:

```sh
du -shL "$root"; df -h /srv
backup=$(mktemp -d /srv/git-relay-before.XXXXXX) && chgrp git "$backup" && chmod 750 "$backup" && echo "backup=$backup"
```

In a new shell, give `backup` the directory that this printed. Next, stop your own jobs that run git-relay or change
something in `relay.root`, such as cron lines and timers. From 0.6 you will have to edit them, so save each file first,
as with `mkdir -p "$backup/jobs" && cp -a --parents /etc/cron.d/FILE "$backup/jobs"`.

Take away the link by which `sshd` starts git-relay, and see what `git` still runs:

```sh
rm -f "$root/git-shell-commands/git-serve"; ps -u git -o pid,etime,args
```

A client is now told `fatal: unrecognized command 'git-serve'`: try it. Repeat the block until the list holds nothing
but lines of `sshd` and `systemd`, for a push that had begun goes on until it ends. The publisher daemon keeps running.

This copies the program, its unit, the settings, the policy, the check and the whole Git root, and compares the copy of
the root byte by byte. A linked repository is copied as a directory. The App's key stays where it is and is not copied.
The copy is only good for as long as nobody pushes: if you let clients in before the upgrade is done, start this section
over with a new directory.

```sh
(
  set -eu
  if [ -e "${backup:?}/complete" ]; then echo 'copied already'; exit 0; fi
  if [ -e "$root/git-shell-commands/git-serve" ]; then echo 'clients are not kept out'; exit 1; fi
  rm -rf "$backup/files" "$backup/git"
  (umask 077; mkdir "$backup/files")
  for path in "$program" "$unit" "$config" "$policy" "$check"; do
    if [ -e "$path" ]; then cp -a --parents "$path" "$backup/files"; fi
  done
  cp -a "$root" "$backup/git"
  diff -r --no-dereference "$root" "$backup/git"
  for dir in $(repos "$root"); do
    if [ -L "$root/$dir" ]; then
      rm "$backup/git/$dir"
      cp -a "$root/$dir/" "$backup/git/$dir"
      diff -r --no-dereference "$root/$dir/" "$backup/git/$dir"
    fi
  done
  touch "$backup/complete"
  echo copied
)
```

## 7. See what the first refresh deletes

The first refresh by the new program makes each repository equal its upstream. It deletes every branch, tag and Dolt ref
that the upstream does not have, and resets those that differ. This asks each upstream, and lists the refs of the server
that differ from it:

```sh
(
  set -eu
  cd "$root"
  for dir in $(repos .); do
    if ! said=$(runuser -u git -- git-relay $status "${dir%.git}"); then echo "NOT COMPARED: $dir"; continue; fi
    here=$(runuser -u git -- git -C "$dir" for-each-ref --format=' %(refname) ')
    while read -r verdict ref; do
      if [ "$verdict" != differs ] || [[ $here != *" $ref "* ]]; then continue; fi
      count=$(runuser -u git -- git -C "$dir" rev-list --count "$ref" --not --glob='refs/relay/*')
      echo "$dir $ref: $count commits only here"
    done <<< "$said"
  done
  echo done
)
```

A ref with `0 commits only here` loses no commit, only its name or its old place. In 0.6, a Dolt ref that you had not
opted in is listed even when the upstream has it too, and then it stays. Do not go on without `done`, or while a
repository is `NOT COMPARED` or compared with the last fetch: its upstream did not answer. When all refs of a repository
are listed, its address may name the wrong one.

After the upgrade, the other commits are only in the copy. To keep a branch, write it to a file, and take that to your
own machine. In a clone from GitHub, run `git fetch NAME.bundle refs/heads/NAME:refs/heads/NAME`, and push the branch:

```sh
runuser -u git -- git -C "$backup/git/OWNER/REPO.git" bundle create - refs/heads/NAME > /root/NAME.bundle
```

## 8. Replace the program

This puts the program, the unit and what you prepared in place, and restarts the publisher daemon, whose unit makes the
link to the hook. Whoever can write to that link's directory, or to one above it, can get around the policy, so the
block gives them to root alone.

It also moves linked repositories into `relay.root`, which needs room for them. The new program follows no symbolic link
below it: whoever could plant one there would have git-relay publish from anywhere on the disk. What a link led to stays
as it is, and `relay.root` itself may be a link.

```sh
(
  set -eu
  umask 022
  if ! stopped; then echo 'do section 6 first'; exit 1; fi
  for dir in $(repos "$backup/git"); do
    if [ -d "$root/$dir" ] && ! [ -L "$root/$dir" ]; then continue; fi
    part=$root/$dir.${backup##*.}
    rm -rf "$part"
    cp -a "$backup/git/$dir" "$part"
    diff -r --no-dereference "$backup/git/$dir" "$part"
    rm -f "$root/$dir"
    mv -T "$part" "$root/$dir"
    echo "moved $dir"
  done
  mkdir -p $above
  chown root $above
  chmod u=rwx,go=rx $above
  install -m 755 git-relay "$program.new"
  mv -fT "$program.new" "$program"
  install -m 644 systemd/git-relay-publisher.service "$unit"
  for path in "$config" "$policy" "$check"; do
    if [ -e "$path.new" ]; then
      rm -rf "$path" # section 6 copied it
      mv -T "$path.new" "$path"
      echo "replaced $path"
    fi
  done
  systemctl daemon-reload
  systemctl restart git-relay-publisher
)
```

## 9. See that it works, and let clients in

Now the first refresh comes, of every repository. It names each that fails:

```sh
(
  set -eu
  others=$(find / /usr $above "$program" -maxdepth 0 \( ! -user root -o -perm /022 \))
  if [ -n "$others" ]; then echo 'not for root alone:' $others; exit 1; fi
  if [ "$(ls -A "$hooks")" != pre-receive ]; then echo "more than the link is in $hooks, or less"; exit 1; fi
  systemctl is-active git-relay-publisher
  runuser -u git -- test "$hooks/pre-receive" -ef "$program"
  runuser -u git -- test -x "$hooks/pre-receive"
  runuser -u git -- git-relay policy test
  runuser -u git -- git-relay repo sync
  echo ready
)
```

Without `ready`, correct what it names and run the block again. Only a repository whose upstream is gone for good may go
on failing: its clients are refused, and the others are served. To have repositories added on their first use, `git`
must also be able to write to `relay.root`. Then give `sshd` its link back:

```sh
ln -sfT "$program" "$root/git-shell-commands/git-serve"
```

Fetch from a client, and push a new branch. [Troubleshoot refusals](troubleshoot-refusals.md) says what to do about one
that is refused. Start your own jobs last. From 0.6, change them before: write `git-relay repo status` and
`git-relay repo sync` for `git-relay status` and `git-relay sync`, and change what reads the `allow` and `protect`
lines, which are gone.

Once all works, you are sure not to go back and need no ref from it any more, you may delete the directory of the
copies, which `echo "$backup"` shows. Leave the rest: what the old version left in the repositories does nothing.

## Going back

You can go back for as long as you have the copies. The repositories stay as they are, with all that was pushed since.

1. In a new shell, run the first block of section 1, and set `backup`.
2. Stop your own jobs, and keep clients out as in [section 6](#6-keep-clients-out-and-copy-everything), up to `ps`.
3. Put back the old files. What was there goes to a new directory `newer.*` beside the copies:

   ```sh
   (
     set -eu
     if ! stopped; then echo 'clients are not kept out, or there is no whole copy'; exit 1; fi
     newer=$(mktemp -d "$backup/newer.XXXXXX")
     for path in "$program" "$unit" "$config" "$policy" "$check"; do
       if [ -e "$path" ]; then cp -a --parents "$path" "$newer"; fi
       rm -rf "$path"
       if [ -e "$backup/files$path" ]; then cp -a "$backup/files$path" "$path"; fi
     done
     systemctl daemon-reload
     systemctl restart git-relay-publisher
   )
   ```

4. `runuser -u git -- git-relay repo sync && echo ready` prints `ready`. In 0.6 the command is `git-relay sync`.
5. Let clients in with the `ln` command of [section 9](#9-see-that-it-works-and-let-clients-in).
6. Put back the old file of each job that you changed, as with `cp -p "$backup/jobs/etc/cron.d/FILE" /etc/cron.d/FILE`.
   Only then start the jobs.

The old program serves the moved repositories as well. Going back does not undo these:

- A push that the new program accepted is in the upstream, or on the server for a repository without one.
- A ref that the first refresh deleted is only in the copy. Take it from there as section 7 says: the old program
  deletes it again when the upstream does not have it.
- In 0.6, the next refresh removes from the server the Dolt refs that are not opted in. GitHub keeps them. For a
  repository that the new program added, opt them in with `git-relay policy OWNER/REPO --add REF`.

## A server that this page does not fit

[Set up a new server](set-up-a-server.md) and bring each repository over: it is added from GitHub on its first use, or
[by hand](add-a-repository.md). Keep the old server, and let nobody fetch or push there any more: each request deletes
what the upstream does not have. Where a repository has refs that are only there, or no upstream, write all its refs to
a file, as root on the old server:

```sh
runuser -u git -- git -C /srv/git/OWNER/REPO.git bundle create - --all > /root/REPO.bundle
```

`git fetch` takes from the file what you need. A repository without an upstream needs all: make it by hand on the new
server and, as `git` there, run `git -C OWNER/REPO.git fetch FILE '+refs/*:refs/*'` with a copy that `git` can read.
