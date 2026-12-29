---
description: Finds why a server refuses fetches or pushes, from the message a client saw, and says what to do.
audience: Whoever owns a git-relay server whose clients are refused, and can become root on it
keywords: [fetch refused, push refused, ask the server's owner, syslog, cannot reach the upstream]
---
# Troubleshoot refusals

Find the message that the client saw among the headings below. One that ends in `ask the server's owner` tells the
client neither the cause nor a path, so first learn [where the cause is written](#where-to-look).

A refusal by a rule of your policy carries the reason that you wrote there, and is not on this page. What a client does
about a refusal that passes by itself is in [Git over SSH](../interfaces/git.md#messages).

Run the commands as root. They use the default paths: put your own [`relay.root`](../interfaces/configuration.md) in
place of `/srv/git`. After you change `/etc/git-relay/config` or the App's key, restart the publisher daemon with
`systemctl restart git-relay-publisher`, which cuts off the pushes under way; their clients do as
[Git over SSH](../interfaces/git.md#messages) says for the reason they get. Everything else reads its files anew for
each request.

## Where to look

**Syslog**, under the tag `git-relay`, gets a line for each refusal that says `ask the server's owner`, except that of a
repository that is not on the server, and for each refusal for want of a policy that works. The line holds the error
with its paths, which the client is not told:

```sh
journalctl -t git-relay
```

It begins `refusing OWNER/REPO: `, `refusing everything, for there is no policy: ` or
`refusing, for the policy cannot answer: `. A server without a syslog daemon refuses all the same, and the cause is
written nowhere.

**`repo sync`** does the refresh that begins every fetch and push, and prints the whole error. For a refusal that says
`cannot reach the upstream`, syslog gets nothing, so look here. Run it as `git`, because what root creates in a
repository `git` may not be able to change:

```sh
runuser -u git -- git-relay repo sync OWNER/REPO
```

When the refresh works, it prints nothing but [a warning for some branches](../interfaces/command-line.md). While it
says `it failed less than 30s ago`, it has not tried: run it again after 30 seconds.

**The publisher daemon's log** says why it did not start, and has a line for each push that it took on and did not get
to the upstream. A push that never reached it is not there.

```sh
systemctl status git-relay-publisher
journalctl -u git-relay-publisher
```

## Before you change a repository by hand

A repository may hold refs, objects and settings that exist nowhere else, and a change beside a running writer can lose
them. The changes below that link here begin with these steps:

1. Stop what starts writers: new SSH logins of `git`, the publisher daemon, and whatever is scheduled to work on the
   repository, such as `git-relay repo sync` or another user's Git maintenance.

   ```sh
   usermod --expiredate 1 git
   systemctl stop git-relay-publisher
   ```

2. Wait until nothing that can write to the repository is left. The first command shows the processes of `git`, open SSH
   connections included, and the Git commands of every user; the second whatever has a file of the repository open or
   runs in it:

   ```sh
   ps -eo user,pid,etime,args | grep '[g]it'
   find /srv/git/OWNER/REPO.git -exec fuser -v {} +
   ```

3. Make the change. A repository that has to be replaced is not deleted but renamed, to a name without `.git`, which
   git-relay never serves, and kept:

   ```sh
   kept=/srv/git/OWNER/REPO.kept-$(date +%Y%m%d-%H%M%S)
   mv -T /srv/git/OWNER/REPO.git "$kept" && echo "renamed to $kept"
   ```

4. Start again what you stopped:

   ```sh
   systemctl start git-relay-publisher
   usermod --expiredate '' git
   ```

## The policy

### `no policy on this server allows this`

Every fetch and push is refused. Syslog says what is missing:

| Syslog, after `refusing everything, for there is no policy: ` | Do |
| --- | --- |
| `/etc/git-relay/policy does not exist` | Correct `relay.policy`, or put the policy back. On a new server, [install one](install-a-policy.md) |
| `/etc/git-relay/policy: holds no .rego file` | The same. Files named `*_test.rego` do not count |
| `/etc/git-relay/policy/repos does not exist` | Put back or write the folder [`repos/`](../interfaces/policy.md), which decides who may fetch and push at all |

### `the policy on this server is broken or cannot be read`

Syslog names the file and line. Test the policy as `git`, which also finds a file that `git` cannot read:

```sh
runuser -u git -- git-relay policy test
```

| Syslog, after `refusing, for the policy cannot answer: ` | Do |
| --- | --- |
| `undefined ref: input.checks.NAME`, with the name of a check | [List the check](add-a-check.md) in the configuration again, or correct its name in the rule |
| `permission denied` | Let `git` read the file, and only root write it |
| `eval_builtin_error` | The policy loads, but the rule fails on some requests, so `policy test` can pass. Correct the rule so that it still refuses what it is for, and add a test with the facts of the refused request |
| Another error with a file and line | Correct the mistake there, and keep the rule |

### `no policy for branches`, `no policy for tags`, `no policy for dolt`

The policy lacks the folder of that name, so every push of such a ref is refused. Syslog gets nothing. Put
[the folder](../interfaces/policy.md) back or write it, or leave it out to refuse them all.

## The upstream and the GitHub App

### `cannot reach the upstream; try again later`

The upstream may be down. Faults on the server give the same message, and then it does not pass by itself. Run
[`repo sync`](#where-to-look) and look for what it prints:

| `repo sync` prints | Cause | Do |
| --- | --- | --- |
| `publisher daemon:` and `no such file or directory` or `connection refused` | The daemon is not running, or listens elsewhere than `publisher.socket` says | See its log, correct what is wrong and restart it |
| `publisher daemon:` and `permission denied` | `git` may not open the daemon's socket, or `publisher.socket` names another path | Compare the setting with where the socket is. Run the daemon with the [unit of the release](../../systemd/git-relay-publisher.service), which gives the socket to the group `git` |
| `the App key is not an RSA private key` | `/etc/git-relay/key.pem` holds something else | Put the App's private key there and restart the daemon |
| `401 Unauthorized` | GitHub does not accept the App's ID with this key, or the server's clock is wrong | Correct the clock, `publisher.credentials.github.appId` or the key, and restart the daemon |
| `the publisher is busy` | Too many requests asked the daemon for a login at once | Try again. If it stays so, see its log and the network |
| `it is older than this git-relay; restart it` | The program was replaced under a running daemon | Restart the daemon |
| `could not read Username for 'https://github.com'` | The App is not installed on the repository, which is private or does not exist | Install the App on it. If the address is wrong, [replace the repository](#the-address-in-remotegithuburl-names-no-host-owner-and-repository) |
| `publisher daemon:` and `context deadline exceeded` | GitHub's API, or the daemon, did not give a login in time | Look at the network and at GitHub's status |
| `context deadline exceeded` alone | The fetch took longer than `relay.fetchTimeout` | Raise it when the repository is large; otherwise look at the network |
| `Could not resolve host`, or another failure to connect | The network or GitHub | Restore the connection, or wait |
| `git fetch:` and `insufficient permission`, `.lock': File exists` or another error about a file | The fetch cannot write to the repository | As for [`cannot refresh from the upstream`](#cannot-refresh-from-the-upstream-ask-the-servers-owner) |

`repo sync` does not know a repository that is not on the server yet: it says `no such repository`. When the message
comes for such a one, the causes above are possible too. Check also how large the repository is, for its first download
has to end within `relay.fetchTimeout`, and that the App is still installed on it.

With `the App key is set and its ID is empty`, or the reverse, the daemon does not start: set both, or neither.

### `not on this server, and the GitHub App cannot reach it; ask the server's owner to add it`

Syslog gets nothing. The causes, the likeliest first:

- The name is misspelled, or GitHub has no such repository.
- The App is not installed on the repository. Install it. A public repository that is only fetched can do without:
  [add it by hand](add-a-repository.md).
- The server has no App: `publisher.credentials.github.appId` is not set. Give it one, or add public repositories by
  hand.
- The repository is on the server, in an `OWNER` directory that `git` cannot read. `ls -ld /srv/git/OWNER` shows it:
  `git` has to own the directory.

### `the upstream refused it: ...`

The rest of the line is the answer. The daemon's log has it too, unless git-relay refused before it asked the daemon:

| The line goes on | Do |
| --- | --- |
| `the GitHub App is not installed on OWNER/REPO` | Install the App on it. Without the App, a public repository can be fetched but not pushed |
| `no GitHub App on this server` | Give the server an App: its ID in the configuration and its key in `/etc/git-relay/key.pem` |
| `git-relay has no login for the address in remote.github.url` | git-relay publishes only to github.com. If the address is wrong, [replace the repository](#the-address-in-remotegithuburl-names-no-host-owner-and-repository) |
| `unsupported GitHub address: use https://github.com/<owner>/<repo>` or `the upstream URL must be an https URL without credentials` | [Replace the repository](#the-address-in-remotegithuburl-names-no-host-owner-and-repository) by one with the address `https://github.com/OWNER/REPO` |
| `401 Unauthorized` | As for [the same error of `repo sync`](#cannot-reach-the-upstream-try-again-later) |
| `422 Unprocessable Entity` | GitHub gave the App no login that writes. See that the App has **Contents: Read and write**, and that this is accepted where it is installed |
| `remote: ` and a text of GitHub's | GitHub's own rules refuse the push, such as branch protection. The pusher has to follow them |

### `the publisher daemon gave no answer; ask the server's owner`

The daemon was gone when the push asked it, went away before it answered, or gave an answer that cannot be read. Syslog
has the error. For one that names the socket, do as for
[the first two causes above](#cannot-reach-the-upstream-try-again-later); otherwise see the daemon's log.

### `publisher daemon: ...`

The daemon runs and did not begin the push:

- `the publisher is busy`: it publishes four pushes at a time, and this one waited for longer than
  `publisher.pushTimeout`, or more than 16 came at once. See in the daemon's log which pushes take so long.
- `the publisher could not start the push`: its log has the error, after `publish "/srv/git/OWNER/REPO.git": `. For
  `cannot make the repository to push from`, see that `/var/lib/git-relay` exists and its disk has room, and restart the
  daemon, which makes its directory in there anew. For an error about the pushed objects, see that the group `git` can
  read the repository, and that no symbolic link is in its `objects`.

After this message and the one before, the client is also told
`the upstream did not confirm the push; push again later`. When that comes alone, again and again, the daemon's log has
the error after `unreachable: `.

## The repository

### `the address in remote.github.url names no host, owner and repository`

Syslog gets nothing. Show the address:

```sh
runuser -u git -- git -C /srv/git/OWNER/REPO.git config --get-all remote.github.url
```

It lacks a part, as `https://github.com/REPO` does, or is a path or holds a query. Leave it as it is: a refresh from
another address [replaces what is there](../features/fetching.md#the-first-fetch-replaces-what-is-there). Establish
which repository it should name, and [stop the writers](#before-you-change-a-repository-by-hand). Then rename this
repository and create a new one, with the right address in the last command:

```sh
repo=/srv/git/OWNER/REPO.git kept=/srv/git/OWNER/REPO.kept-$(date +%Y%m%d-%H%M%S)
mv -T "$repo" "$kept" && echo "renamed to $kept" &&
  runuser -u git -- mkdir "$repo" && runuser -u git -- git init --bare "$repo" &&
  runuser -u git -- git -C "$repo" config remote.github.url https://github.com/OWNER/REPO && echo "created $repo"
```

Start the writers again only after `created`. If it stops before that, correct the cause, and run the command that
failed and those after it. After a `repo sync`, see which refs of the old repository the new one lacks or has otherwise,
with the name that was printed as KEPT:

```sh
old=$(runuser -u git -- git -C KEPT for-each-ref) &&
  new=$(runuser -u git -- git -C /srv/git/OWNER/REPO.git for-each-ref) &&
  diff <(echo "$old") <(echo "$new") | grep '^<'
```

This lists refs only. The old repository can also hold commits that no ref names any more, and settings, so keep it. To
take over a branch `fix`, put it into a file. In a clone, `git fetch REPO.bundle fix:fix` brings it back, to be pushed
like any other work:

```sh
runuser -u git -- git -C KEPT bundle create - refs/heads/fix > REPO.bundle
```

### `cannot open the repository; ask the server's owner`

Syslog ends in `is a symbolic link, which git-relay does not serve` when `OWNER` or `REPO.git` is a link.
[Stop the writers](#before-you-change-a-repository-by-hand), and put the directory itself in the place of the link,
owned by `git`. To keep the repositories on another disk, move them all there and make `/srv/git` the link, which
git-relay follows.

With another error, `git` could not open the repository when a push arrived there. For `not a git repository`, do as for
that error [below](#cannot-refresh-from-the-upstream-ask-the-servers-owner), and for one about permission or ownership,
as for `Permission denied` there.

### `cannot refresh from the upstream; ask the server's owner`

git-relay cannot change its own copy, even of a repository without an upstream. Syslog has the error:

- `Permission denied` or `permission denied`: a file or directory belongs to another user, as after a Git command that
  root ran there. When no such command runs any more, give all of it back: `chown -hR git:git /srv/git/OWNER/REPO.git`.
  For a repository that was just being added, `git` has to own `/srv/git` and the `OWNER` directory in it.
- `Unable to create '....lock': File exists`: a Git process holds that file, or was killed and left it.
  [Stop the writers](#before-you-change-a-repository-by-hand). If the file that syslog names is still there, remove that
  one.
- `not a git repository`: the directory is empty or damaged.
  [Stop the writers and rename it](#before-you-change-a-repository-by-hand). Only after the new name was printed,
  restore a backup, or [add the repository](add-a-repository.md) again, which brings back only what GitHub has.
- `No space left on device`: make room, without deleting a repository, a renamed one included, or anything in it.

### `cannot read remote.github.url; ask the server's owner`

Syslog has the reason. For `Permission denied`, give the repository back to `git`, as
[above](#cannot-refresh-from-the-upstream-ask-the-servers-owner). For a `bad config line`,
[stop the writers](#before-you-change-a-repository-by-hand), keep a copy of the file that the error names beside it, and
correct that line. If the file is a link, or not the repository's own `config`, other repositories may read it too.
Leave the address as it is: without one, the repository has no upstream, and pushes stay on the server.

### `the repository is locked by another operation; try again later`, `locked by another operation`

For 150 seconds, other requests held the repository's lock, one after the other or one for all that time. Syslog gets
nothing. See which processes have the lock file open, and what they and their children do, and for how long:

```sh
fuser -v /srv/git/OWNER/REPO.git/git-sync.lock
ps -u git -o pid,ppid,etime,args --forest
```

Some only wait for the lock. The wait does not prove that the one that holds it is stuck: it may be updating refs. Keep
`relay.fetchTimeout` and `publisher.pushTimeout` well below 150 seconds.

## The push

### `the server's pre-receive hook is not git-relay's; ask the server's owner`

Every push is refused, and fetches go on. The hook, `/usr/local/lib/git-relay/hooks/pre-receive`, is missing, leads to
another program than the one that `sshd` started, or cannot be run by `git`. Syslog then ends with the command that
repairs it, after `as root, run: `. Run that one: restarting the daemon does not repair every case.

Without such a command, git-relay could not find or read its own running program. See how far `git` gets on the way to
the one that syslog names:

```sh
runuser -u git -- namei -l /usr/local/bin/git-relay
```

### `check "NAME": ...`

A check failed, so nobody knows what the commits hold, and the push is refused. The rest of the line is all there is:
syslog gets nothing. After the cause come the last lines of what the check wrote on standard error.

| The line goes on | Do |
| --- | --- |
| `exit status 127` | The check, or a program it needs, is not on the `PATH` of the `git` user's SSH sessions. [Install it](add-a-check.md) |
| `exit status 126` | `git` may not run the script: `chmod 755` it |
| Another `exit status` | Read what the check wrote |
| `did not finish in 5m0s` | Raise [`check.NAME.timeout`](../interfaces/configuration.md), or make the check faster |
| `its output ...`, `a finding has ...` or `wrote over 1 MiB` | Correct [what the check prints](../interfaces/checks.md#what-it-prints) |
| `left a program running that holds its output open` | Have the check wait for the programs it starts |

### `cannot check the commits: ...`

Git failed while git-relay looked at what was pushed. The line goes on with Git's own error, and syslog gets nothing.
For an object that Git is `unable to read`, look for damage with
`runuser -u git -- git -C /srv/git/OWNER/REPO.git fsck`.

### `takes pushes only through git-serve`

The push came past `git-serve`, over a path on the server or through an `sshd` without `ForceCommand git-serve` for the
`git` user. Close that way: where the repository's `config` does not name the hook's directory, Git takes such a push
without asking the policy. Or `git-sync.lock` in the repository was deleted or replaced while the push ran: find what
does that.

## `git-relay: /etc/git-relay/config: ...`, `git-relay: open /etc/git-relay/config: ...`

This line does not begin with `fetch refused` or `push refused`, and every request gets it. The configuration file is
missing, `git` cannot read it, or it holds the setting that the line names.
[Configuration](../interfaces/configuration.md) lists the settings.

## Rare messages for the server's owner

These end in `ask the server's owner` as well, and syslog has the error of each:

| Message | What failed |
| --- | --- |
| `cannot start git-shell` | Handing the request over: `relay.gitShell` names no program that `git` can run, or `git` cannot enter `/srv/git` |
| `cannot read the repository` | Git, on the repository's refs or its `config` |
| `cannot lock the repository` | The lock file, `git-sync.lock` in the repository |
| `cannot read what is pushed` | The hook, on what Git told it of the push |
| `nothing was sent: cannot lend the push to the publisher daemon` | Making the pushed objects readable for the daemon |

If syslog names a file of a repository, see that `git` owns it and that its disk has room. A program stays owned by
root, and `git` has to be able to run it. Then have the client try again.
