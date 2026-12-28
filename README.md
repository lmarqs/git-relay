# git-relay

A Git server that vets pushes from untrusted agents and writes them through to GitHub.

Coding agents push to git-relay over SSH and never hold a GitHub credential. git-relay asks your policy about each push
and sends it to GitHub before accepting it, so a push that succeeds is already on GitHub. Fetches are refreshed from
GitHub first. A repository can also live on git-relay alone, with no copy on GitHub.

Who may push what is for you to say, in [Rego files](docs/interfaces/policy.md). git-relay ships an
[example](examples/policy) and no default: without a policy, it refuses every fetch and push.

Only a separate daemon holds the key of the GitHub App. Whoever controls the `git` user still controls what git-relay
pushes, so [install the App](docs/decisions/only-the-publisher-daemon-holds-the-app-key.md) only on the repositories the
server serves.

## Run a server

Take the program from a [release](https://github.com/lmarqs/git-relay/releases), for Linux, or
[build it](docs/architecture.md#build-and-test). Then:

1. Set up [what a server needs](docs/architecture.md#what-a-server-needs): users, sshd, the systemd unit, the App.
2. Write the [configuration file](docs/interfaces/configuration.md).
3. [Install a policy](docs/runbooks/install-a-policy.md).
4. [Add a repository](docs/runbooks/add-a-repository.md).
5. To scan for secrets, [add a check](docs/runbooks/add-a-check.md).

To upgrade from 0.6 or older, follow [these steps](docs/runbooks/upgrade-from-0.6.md) before you replace the program:
otherwise it refuses every fetch and push.

To upgrade from 0.7, follow [these steps](docs/runbooks/upgrade-from-0.7.md): otherwise a key can add any repository that
your policy admits.

To upgrade from 0.8, follow [these steps](docs/runbooks/upgrade-from-0.8.md): otherwise the program does not load your
policy, and refuses every fetch and push.

To upgrade from 0.9, follow [these steps](docs/runbooks/upgrade-from-0.9.md): otherwise the program refuses every
push, and every fetch of a repository that is a symbolic link below `relay.root`, or whose owner is one.

[The documentation](docs/README.md) has the rest: commands, settings, what happens to a push, and why.

## Develop

With [mise](https://mise.jdx.dev), `.worktrees/setup` installs the tools and creates `.data/config` from
[config.example](config.example), which keeps everything but a socket in the checkout. Then build git-relay and start
the publisher:

```sh
mise run build
mise x -- dist/git-relay publisher < /dev/null
```

Fetches and pushes are refused until you set `relay.policy` in `.data/config`, as to the absolute path of
`examples/policy`.

[AGENTS.md](AGENTS.md) has the commands, terms and rules, for people and agents.

## License

[Apache License 2.0](LICENSE).
