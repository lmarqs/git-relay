# git-relay

A Git server that vets pushes from untrusted agents and writes them through to GitHub.

Coding agents push to git-relay over SSH and never hold a GitHub credential. git-relay checks each push and sends it to
GitHub before accepting it, so a push that succeeds is already on GitHub. Fetches are refreshed from GitHub first. A
repository can also live on git-relay alone, with no copy on GitHub.

This page is for whoever runs the server. It assumes you know Git, SSH and systemd.

## Who may push what

That is for you to say. git-relay ships no policy: until a server has one, it refuses every fetch and push. Either
[write the rules](docs/interfaces/policy.md), or copy [the example](examples/policy) and edit it, as
[Install a policy](#install-a-policy) shows.

On a repository that mirrors GitHub, the example lets `worker-*` and `user-*` keys push new commits to branches below
`agents/` and to Dolt refs, and refuses deletions, branch rewrites, tags and changes to `.github`, among other things.
No branch belongs to one key: any of them may fast-forward a branch another pushed. The files of the example state each
rule.

[Pushing](docs/features/pushing.md) and [Fetching](docs/features/fetching.md) say what git-relay does with a request,
and what it refuses whatever the policy says.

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

The server also needs Git 2.38 or later with `git-shell`, OpenSSH, and whatever your [checks](#add-a-check) need.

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

The `git` user must be able to read the directory. Let only root write it: whoever writes it decides what is pushed.

A server without a policy tells its clients only that no policy allows the request, and one whose policy is broken or
cannot be read says only that. Both write to syslog, tagged `git-relay`, what is missing or wrong.

## Add a check

A [check](docs/interfaces/checks.md) looks at the new commits of a push, and the policy decides what its findings mean.
Without one, nothing is scanned for secrets. [The example check](examples/checks/gitleaks) scans with
[gitleaks](https://github.com/gitleaks/gitleaks); it needs `bash`, gitleaks and `jq` on the `PATH` of the `git` user's
SSH sessions.

1. Install the script:

   ```sh
   install -D -m 755 examples/checks/gitleaks /etc/git-relay/checks/gitleaks
   ```

2. List it in the [configuration file](#configure):

   ```ini
   [check "gitleaks"]
       command = /etc/git-relay/checks/gitleaks
   ```

3. Uncomment the rule in `branches/secrets.rego` and `dolt/secrets.rego` of your policy.
4. Test the policy again, with the program of the release: `./git-relay policy test /etc/git-relay/policy`. It reads the
   configuration file to learn the names of the checks.

The scan reads the diffs `git log` prints, which have no text for a binary file.

## Upgrade

A version of `git-relay` that reads no policy directory had its rules built in. A newer one has none, does not scan for
secrets by itself, and refuses a configuration file that still has `hooks` or `gitleaks` in its `[relay]` section.

In a repository without a GitHub address, where a `user-*` key could push anything Git allows, some pushes are now
[refused whatever the policy says](docs/features/pushing.md#refused-whatever-the-policy-says). Push in parts, and keep
other refs elsewhere. A tag or Dolt ref there that leads to no commit cannot be moved: delete it, then create it anew. A
[configured check](#add-a-check) runs on those pushes too, and one that fails or does not finish refuses them.

Prepare everything with the new program before you replace the old one, as root in an unpacked release:

1. Save what the old program says of each repository. Its `allow` lines name the Dolt refs you opted in, and its
   `protect` lines the paths a push may not change. The new program prints neither and has no `git-relay policy` command,
   so this is your record of the rules to write. The loop stops at the first repository that fails, and then writes no
   `git-relay-status.txt`. It needs bash, for `shopt`. With another `relay.root`, put it in place of `/srv/git`:

   ```sh
   (shopt -s dotglob # for OWNER/.github and its like; no owner's name begins with a dot
   for dir in /srv/git/[!.]*/*.git; do
     repo=${dir#/srv/git/} repo=${repo%.git}
     echo "== $repo"
     runuser -u git -- git-relay status "$repo" || exit 1
   done) > git-relay-status.tmp && mv git-relay-status.tmp git-relay-status.txt
   ```

   The old program showed a fetch only the Dolt refs you had opted in. The new one shows every ref below `refs/dolt/`
   to whoever may read the repository, and no policy hides one. Before you upgrade, look at what each repository has
   there on GitHub, with your own access to it:

   ```sh
   git ls-remote https://github.com/OWNER/REPO 'refs/dolt/*'
   ```

2. Copy the configuration file, and delete `hooks` and `gitleaks` from the copy, `config.new`. A file must set
   something: keep `root` if nothing else is left.

   ```sh
   cp -p /etc/git-relay/config /etc/git-relay/config.new
   ```

3. Have the new program read the copy, in every command you run from this shell:

   ```sh
   export GIT_RELAY_CONFIG=/etc/git-relay/config.new
   ```

4. [Install a policy](#install-a-policy). Nothing that `git-relay policy` set for a repository is read, so write the
   rules of `git-relay-status.txt` into your policy, in Rego. The example accepts every Dolt ref, not only the ones opted
   in.
5. To go on scanning for secrets, [add the check](#add-a-check), listing it in `config.new`: the old program refuses a
   configuration file that lists one. Then test the policy with the new program:

   ```sh
   ./git-relay policy test
   ```

6. Replace the program, put the copy in place of the configuration file, and restart the publisher:

   ```sh
   unset GIT_RELAY_CONFIG
   install -m 755 git-relay /usr/local/bin/git-relay
   mv /etc/git-relay/config.new /etc/git-relay/config
   systemctl restart git-relay-publisher
   ```

7. In cron jobs, units and scripts, write `git-relay repo status` and `git-relay repo sync` for `git-relay status` and
   `git-relay sync`. Change scripts that read the `allow` and `protect` lines of `git-relay status`: `git-relay repo
   status` has none.

## Operate

git-relay serves every repository under its Git root. To add one, create it there as the `git` user:

```sh
git init --bare OWNER/REPO.git
git -C OWNER/REPO.git config remote.github.url https://github.com/OWNER/REPO   # leave out for one that stays local
```

With an address, the repository mirrors GitHub. The first refresh deletes every branch, tag and `refs/dolt/` ref that
GitHub does not have, and resets those that differ, losing commits that only this server has. Before you set the address
of a repository with work in it, push that work to GitHub, Dolt refs included. git-relay can push to github.com only.

[The command line](docs/interfaces/command-line.md) lists the commands you run on the server, as the `git` user.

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
[Configuration](docs/interfaces/configuration.md) lists every setting. To use another file, put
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

Fetches and pushes are refused until you set `relay.policy` in `.data/config`, as to the absolute path of
`examples/policy`.

[AGENTS.md](AGENTS.md) has the commands, terms and rules, for people and agents.

## License

[Apache License 2.0](LICENSE).
