# git-relay

A Git server that vets pushes from untrusted agents and writes them through to GitHub.

Coding agents push to git-relay over SSH and never hold a GitHub credential. git-relay checks each push and sends it to
GitHub before accepting it, so a push that succeeds is already on GitHub. Fetches are refreshed from GitHub first. A
repository can also live on git-relay alone, with no copy on GitHub.

This page is for whoever runs the server. It assumes you know Git, SSH and systemd.

## What a push may do

git-relay ships no policy. A new server refuses every fetch and push until its owner
[writes a policy](docs/interfaces/policy.md), or copies [the example](examples/policy) and edits it.
[Install a policy](#install-a-policy) says how. The rest of this section describes the example.

Each SSH key names its actor: `worker-*` for an agent, `user-*` for a person. In a repository that mirrors GitHub, both
follow the same rules:

| Push | Result |
| --- | --- |
| A branch GitHub does not have | Created or fast-forwarded. GitHub gets it as `agents/<branch>` |
| A branch GitHub has, `main` included | Refused |
| A `refs/dolt/*` ref | Published when the repository's policy allows it, refused otherwise |
| A tag, a deletion or a rewrite of a branch's pushed commits | Refused |

A push is also refused when its new commits:

- change a protected path, other than by merging what GitHub already has. `.github` is protected until the repository's
  policy says otherwise;
- hold a secret that gitleaks finds;
- add a file over 5 MiB, or 100 MiB on a Dolt ref, that no branch on GitHub has yet;
- merge more than two parents.

When GitHub cannot be reached, fetches and pushes are refused: git-relay serves no stale copy.

In a repository without an upstream, a `user-*` key pushes anything. A `worker-*` key pushes vetted branches other than
the default one, and nothing goes to GitHub.

## How it works

One binary plays three parts:

| Part | Started by | Runs as |
| --- | --- | --- |
| `git-relay serve`, linked as `git-serve` | sshd, for each connection | `git` |
| `git-relay pre-receive`, linked as `pre-receive` | Git, for each push | `git` |
| `git-relay publisher` | systemd | `git-relay` |

The publisher alone holds the credential for GitHub, and pushes for the hook, which reaches it over a Unix socket. The
`git` user, which handles what agents send, cannot read the credential.

Whoever controls the `git` user controls what git-relay pushes, so install the App only on the repositories this server
serves. [The key's decision record](docs/decisions/only-the-publisher-daemon-holds-the-app-key.md) has the details.

## Build

With [mise](https://mise.jdx.dev), which installs the Go version this repository pins:

```sh
mise run build --os linux --arch amd64   # writes dist/git-relay
```

The server also needs Git, OpenSSH and [gitleaks](https://github.com/gitleaks/gitleaks). Without gitleaks, every push
that has to be vetted is refused.

The publisher runs from [its systemd unit](systemd/git-relay-publisher.service), which names the
user, the group and the files it expects. [What a server needs](docs/architecture.md#what-a-server-needs) has the rest.

## Install a policy

The policy is the directory that `relay.policy` names, `/etc/git-relay/policy` unless you set it. To start from the
example, run this as root in an unpacked release, into a folder that holds no policy yet, then edit the copy:

```sh
mkdir -p /etc/git-relay/policy
cp -r examples/policy/. /etc/git-relay/policy
./git-relay policy test /etc/git-relay/policy
```

The copy replaces files of the same name. In a checkout, `mise run build` writes the program to `dist/git-relay`.

A server without a policy tells its clients only that no policy allows the request, and writes to syslog, tagged
`git-relay`, which directory is missing.

## Upgrade

A version of `git-relay` that reads no policy directory had its rules built in. Before you replace it, install a
policy, or every fetch and push is refused. Check the policy with the new program, as above: the installed one cannot.

## Operate

git-relay serves every repository under its Git root. To add one, create it there as the `git` user:

```sh
git init --bare OWNER/REPO.git
git -C OWNER/REPO.git config remote.github.url https://github.com/OWNER/REPO   # leave out for one that stays local
```

With an address, the repository mirrors GitHub. The first refresh deletes every branch, tag and `refs/dolt/` ref that
the mirror does not show, and resets those that differ from GitHub's, losing commits that only this server has. Before
you set the address of a repository with work in it, push that work to GitHub, and add the Dolt refs to keep with
`git-relay policy`. git-relay can push to github.com only.

Run these on the server as the `git` user. `OWNER/REPO` is a repository under the Git root.

| Command | What it does |
| --- | --- |
| `git-relay status OWNER/REPO` | Prints its policy, its last refresh and how its refs compare with GitHub's, or with the last fetch, warning on stderr, when GitHub cannot be reached |
| `git-relay sync [OWNER/REPO]` | Refreshes one repository from GitHub, or all |
| `git-relay policy OWNER/REPO [--add REF]... [--remove REF]...` | Changes which `refs/dolt/` refs a push may publish |
| `git-relay policy OWNER/REPO [--protect PATH]... [--unprotect PATH]...` | Changes which files and directories a push may not change |

## Configure

Every command reads `/etc/git-relay/config`, in the format of Git's own config, and fails without it. Set only what
differs from the defaults, or `relay.root` if nothing does: a file that sets nothing is refused.

```ini
[relay]
    root = /srv/git
[publisher "credentials.github"]
    appId = 123456
```

Only root may write the file, and the `git` and `git-relay` users must be able to read it.
[The architecture page](docs/architecture.md#settings-come-from-one-file) lists every setting. To use another file, put
its absolute path in `GIT_RELAY_CONFIG`, for `sshd` (`SetEnv`), for the publisher's unit (`Environment=`) and in the
shell you run the commands from: they must all read the same file.

The credential is a GitHub App: the publisher takes its ID from `publisher.credentials.github.appId`, and its private
key from standard input, where the systemd unit puts it. For each push, it gets a token that writes to that one
repository. Without an App, it cannot push to GitHub.

## Develop

`.worktrees/setup` installs the tools and creates `.data/config` from [config.example](config.example), which keeps
everything but a socket in the checkout. `mise` points git-relay at it. Then build it and start the publisher:

```sh
mise run build
mise x -- dist/git-relay publisher < /dev/null
```

[AGENTS.md](AGENTS.md) has the commands, terms and rules, for people and agents.

## License

[Apache License 2.0](LICENSE).
