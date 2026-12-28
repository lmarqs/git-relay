---
description: Takes a Linux server with Git and OpenSSH to a first push through git-relay, with or without a GitHub App.
audience: Whoever sets up a git-relay server. Knows Git, SSH and systemd, and has root on the server.
---
# Set up a server

Follow the steps in order: after the last one, a push to the server is on GitHub, or on the server alone if you go
without a GitHub App. Check first that the server has [what git-relay needs](../architecture.md#what-a-server-needs).

Run the commands as root on the server, in one shell, unless a step says otherwise. `relay.example` stands for the
server's name, `OWNER/REPO` for a repository. Repositories go to `/srv/git`; for another place, put it in every command
and in the [configuration file](#6-write-the-configuration-file).

## 1. Unpack the program

Make a directory that every user may enter, such as `/opt/git-relay`: below `/root`, the commands that later steps run
as `git` fail. Download the archive for your processor, `amd64` or `arm64`, and `checksums.txt` into it from a
[release](https://github.com/lmarqs/git-relay/releases). There, run:

```sh
sha256sum --check --ignore-missing checksums.txt &&
  mkdir git-relay && tar -xzf git-relay_*_linux_*.tar.gz -C git-relay && cd git-relay
```

It prints the archive's name and `OK`. Stay in this directory for the other steps. You can also
[pack an archive of your own](../architecture.md#build-and-test), which then takes the place of the release's.

## 2. Create the users

`git` serves clients and owns the repositories. `git-relay` runs the daemon that holds the App's key.

```sh
useradd --system --user-group --home-dir /srv/git --no-create-home \
  --shell "$(command -v git-shell)" --password '*' git &&
  useradd --system --gid git --home-dir /nonexistent --no-create-home \
    --shell "$(command -v nologin)" git-relay &&
  install -d -o git -g git -m 750 /srv/git
```

`id git-relay` now shows `git` as its group. Put nobody else in that group: whoever is in it can have the daemon
[push anything the App reaches](../decisions/only-the-publisher-daemon-holds-the-app-key.md#what-it-does-not-protect-against),
without asking your policy.

`git` has to own `/srv/git`, because git-relay adds repositories there. Its shell runs nothing but Git, so run commands
as `git` with `runuser -u git -- COMMAND`.

## 3. Install the program

`sshd` starts it by the name `git-serve`, which `git-shell` looks for in the home of `git`:

```sh
install -m 755 git-relay /usr/local/bin/git-relay.new &&
  mv -fT /usr/local/bin/git-relay.new /usr/local/bin/git-relay &&
  install -d -m 755 /srv/git/git-shell-commands &&
  ln -sfT /usr/local/bin/git-relay /srv/git/git-shell-commands/git-serve &&
  runuser -u git -- test -x /srv/git/git-shell-commands/git-serve && echo linked
```

Git starts it by a second name, `pre-receive`. The unit [makes that link](#8-start-the-publisher-daemon).

## 4. Have sshd run git-relay for every key

Write `/etc/ssh/sshd_config.d/git-relay.conf`. If your `/etc/ssh/sshd_config` has no `Include` of that directory, put
the first line above any `Match` in it, and the other two at its end:

```
PermitUserEnvironment GIT_ACTOR
Match User git
    ForceCommand git-serve
```

The forced command is what has your policy asked. `GIT_ACTOR` is how each key's line says who uses it.

For `git`, `sshd` must accept no variable from clients but those of the locale, `LANG` and `LC_*`. git-relay hands the
environment of a request on to Git. With another variable a client could choose its name, git-relay's settings or what
Git runs. This lists every line that lets variables in, with the `Match` blocks they are in:

```sh
grep -rniE '^[[:space:]]*(acceptenv|match|include)' /etc/ssh/sshd_config /etc/ssh/sshd_config.d
```

Look in the files of any other `Include` as well. The line that a distribution ships can let in more, such as
`COLORTERM`. Change each `AcceptEnv` that stands outside a `Match` block, or in one that can hold for `git`, to
`AcceptEnv LANG LC_*`. If other users need more, say so at the end of `/etc/ssh/sshd_config`:

```
Match User *,!git
    AcceptEnv LANG LC_* COLORTERM NO_COLOR
```

See what `sshd` makes of it all for `git`:

```sh
sshd -t && sshd -T -C user=git,host=client,addr=192.0.2.1 |
  grep -iE '^(permituserenvironment|forcecommand|acceptenv) '
```

It prints `permituserenvironment GIT_ACTOR`, `forcecommand git-serve`, and `acceptenv` with nothing but `LANG` and
`LC_*`. If the first two say something else, an earlier line sets them: change that one. The command tries one
connection only, so a `Match` block for certain addresses shows in the list above and not here. Then load it:

```sh
systemctl reload ssh   # sshd on some distributions
```

## 5. Give the server a GitHub App

Without an App, git-relay serves repositories that stay on the server, and fetches public ones from GitHub, but pushes
nothing there. For that, create an empty key, unless there is one, and go on with step 6:

```sh
install -d -m 755 /etc/git-relay && [ -e /etc/git-relay/key.pem ] || install -m 600 /dev/null /etc/git-relay/key.pem
```

With an App:

1. On GitHub, in your settings or your organization's, open **Developer settings**, **GitHub Apps** and **New GitHub
   App**. Give it a name and a homepage URL, and deselect **Active** under the webhook.
2. Let it do no more than git-relay asks for. The repository permissions are **Contents: Read & write** and **Metadata:
   Read-only**; leave every other at **No access**. It is installed **Only on this account**.
3. Note the **App ID** on the App's page, and generate a private key there, which your browser downloads.
4. Install the App on **Only select repositories**, and select no more than the server is to serve.
   [Whoever takes over the `git` user](../decisions/only-the-publisher-daemon-holds-the-app-key.md#what-it-does-not-protect-against)
   can push to every repository the App is installed on.
5. Copy the key to the server, readable by root only, with the downloaded file's name for `KEY.pem`. This replaces an
   empty key, and leaves another one alone. Keep the downloaded file until step 11 has shown that the key works:

   ```sh
   install -d -m 755 /etc/git-relay
   if [ -s /etc/git-relay/key.pem ]; then echo 'there is a key already'; else
     install -m 600 KEY.pem /etc/git-relay/key.pem.new && mv -fT /etc/git-relay/key.pem.new /etc/git-relay/key.pem
   fi
   ```

`stat -c '%A %U %s' /etc/git-relay/key.pem` prints `-rw------- root` and the size, which is 0 without an App.

## 6. Write the configuration file

Write `/etc/git-relay/config`, with your App's ID. Without an App, leave out the last two lines:

```ini
[relay]
    root = /srv/git
[publisher "credentials.github"]
    appId = 123456
```

[Configuration](../interfaces/configuration.md) lists every setting. Only root may write the file, for it can name
programs to run, and both users have to read it:

```sh
chown root:root /etc/git-relay/config && chmod 644 /etc/git-relay/config &&
  runuser -u git -- git-relay repo sync && echo read
```

## 7. Install a policy

Without a policy, the server refuses everything. [Install one](install-a-policy.md), readable by `git` and writable by
root only: whoever writes it decides what is pushed. Then test it as the user who reads it:

```sh
runuser -u git -- git-relay policy test
```

It ends with `PASS` and the number of tests.

## 8. Start the publisher daemon

```sh
install -m 644 systemd/git-relay-publisher.service /etc/systemd/system/ &&
  systemctl daemon-reload &&
  systemctl enable --now git-relay-publisher
```

The unit opens the App's key for the daemon, which may not read the file itself. It lets the daemon write only in
`/var/lib/git-relay` and `/run/git-relay`, which it creates, and in a `/tmp` of its own. It also makes the link
`/usr/local/lib/git-relay/hooks/pre-receive`, without which every push is refused. See that the daemon runs, and that
the link leads to the program and `git` can run it:

```sh
hook=/usr/local/lib/git-relay/hooks/pre-receive
systemctl is-active git-relay-publisher && runuser -u git -- test "$hook" -ef /usr/local/bin/git-relay &&
  runuser -u git -- test -x "$hook" && echo linked
```

It prints `active` and `linked`. Otherwise `journalctl -u git-relay-publisher` says why. The daemon first uses the key
when a client names a repository on GitHub, so a wrong App ID or key shows only in step 11.

Only root may write in `/usr/local/lib/git-relay/hooks`: whoever could replace the link could have pushes accepted
without the policy.

## 9. Add a first key

Each key has a line of its own in `/srv/git/.ssh/authorized_keys`. Its `GIT_ACTOR` is the name that the policy judges:
the example policy takes `user-` and `worker-` names. Put yours in place of `user-ana`, and your public key at the end:

```sh
install -d -o git -g git -m 700 /srv/git/.ssh &&
  echo 'restrict,environment="GIT_ACTOR=user-ana" ssh-ed25519 AAAA...' >> /srv/git/.ssh/authorized_keys &&
  chown git:git /srv/git/.ssh/authorized_keys && chmod 600 /srv/git/.ssh/authorized_keys
```

Then, on your own machine:

```sh
ssh git@relay.example
```

The answer is `git-serve: there is no shell here, only git fetch and git push`. git-relay runs, and knows the key.

## 10. Choose a first repository

With an App, there is nothing to do for a repository that the App is installed on, when the policy lets it be added: the
first fetch adds it. Otherwise [add one by hand](add-a-repository.md). Without an App, leave out its address, so that
pushes stay on the server.

## 11. Fetch and push

On your own machine:

```sh
branch=try-git-relay-$(date +%Y%m%d-%H%M%S)
git clone git@relay.example:OWNER/REPO.git "$branch" && cd "$branch" &&
  if git ls-remote --exit-code origin "refs/heads/$branch"; then echo 'the branch is there already'; else
    git switch -c "$branch" && git commit --allow-empty -m 'Try git-relay' && git push origin "$branch"
  fi
```

The push ends with the name of the branch, twice. For a repository on GitHub, the branch is there now, below
[`agents/`](../features/pushing.md#names-on-github). For another, `git ls-remote origin` lists it.

Delete the branch again. Each of these commands does so only while it holds your test commit. For a repository on
GitHub, use your own access to it:

```sh
git push --force-with-lease="refs/heads/agents/$branch:$(git rev-parse "$branch")" \
  https://github.com/OWNER/REPO ":refs/heads/agents/$branch"
```

For one without an upstream:

```sh
git push --force-with-lease="refs/heads/$branch:$(git rev-parse "$branch")" origin ":refs/heads/$branch"
```

A push to GitHub has shown that the App's key works. Now delete every copy of it but `/etc/git-relay/key.pem`.

When a request is refused, the line that begins with `fetch refused:` or `push refused:` says why, and
[Troubleshoot refusals](troubleshoot-refusals.md) what to do. On the server, `journalctl -t git-relay` shows what
clients are not told.

## 12. Scan for secrets

Nothing is scanned until you [add a check](add-a-check.md). Do it before you give agents a key.
