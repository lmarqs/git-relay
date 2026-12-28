---
description: Lists every setting of /etc/git-relay/config, its default and its meaning.
audience: Whoever installs or configures git-relay, or adds a setting
---
# Configuration

Every command reads `/etc/git-relay/config`, or the file whose absolute path is in `GIT_RELAY_CONFIG`. It has the format
of Git's own config:

```ini
[relay]
    root = /srv/git
[publisher "credentials.github"]
    appId = 123456
[check "gitleaks"]
    command = /etc/git-relay/checks/gitleaks
```

| Setting | Default | Meaning |
| --- | --- | --- |
| `relay.root` | `/srv/git` | Where the repositories are |
| `relay.policy` | `/etc/git-relay/policy` | Where the [policy](policy.md) is |
| `relay.hooks` | `/usr/local/lib/git-relay/hooks` | Where the `pre-receive` link to git-relay is |
| `relay.branchPrefix` | `agents/` | Put before a branch's name on the [upstream](../glossary.md), when the upstream does not have the branch itself. Empty leaves names as they are |
| `relay.gitShell` | `git-shell` | What a request is handed to: a path, or a name on `PATH` |
| `relay.fetchTimeout` | `30s` | Time limit of a refresh's fetch. One that fails may take up to 5 s more, to put back the refs it dropped |
| `check.NAME.command` | none | The command line of a [check](checks.md), run by `sh`. Required for each check |
| `check.NAME.timeout` | `5m` | Time limit of that check |
| `publisher.socket` | `/run/git-relay/publisher.sock` | The publisher's socket |
| `publisher.state` | `/var/lib/git-relay` | The publisher's own directory |
| `publisher.credentials.github.appId` | empty | The GitHub App's ID. Empty, with an empty key, means no App |
| `publisher.pushTimeout` | `120s` | Time limit of a push to the upstream, waiting included |
| `publisher.protocols` | empty | `https:file` also allows `file://` addresses, for tests |

A check's NAME has lower-case letters, digits and `_`, and starts with a letter, so that a policy can read
`input.checks.NAME`. Paths are absolute, except where the table allows a name.

A production server keeps the default of each setting that names a path of git-relay's own: `relay.policy`,
`relay.hooks`, `publisher.socket` and `publisher.state`. The defaults follow the
[Filesystem Hierarchy Standard](https://refspecs.linuxfoundation.org/fhs.shtml), and the systemd unit relies on the last
three. Other values are for development and tests. `relay.root` is the exception: it is where you keep the repositories.

The policy depends on `relay.hooks` in particular. Only root can write to the default directory. In one that `git` can
write to, whatever runs as `git` can replace the link after `git-serve` has checked it and before Git runs it, and
the push is then accepted without the policy. git-relay does not check who can write there.

Every process must read the same file. To use another one, set `GIT_RELAY_CONFIG` for `sshd` (`SetEnv`), for the
publisher's unit (`Environment=`) and in the shell you run the commands from.

A missing file, a file that sets nothing, an unknown setting and a value that does not parse each stop every command. A
misspelled setting that was ignored would leave a server running on a default its owner believes changed.

Only root may write the file, because it names programs that run. The users `git` and `git-relay` read it. It holds no
secret: the App's key [reaches the publisher another way](../decisions/only-the-publisher-daemon-holds-the-app-key.md).

## What is stable

Setting names, their meaning and their defaults. A default that changes breaks servers that rely on it: when the hook
directory moved in v0.6.0, every push to such a server was refused until its owner moved a link. Changing or removing
one is a breaking release.
