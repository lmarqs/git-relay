# git-relay

A Git server that vets pushes from untrusted agents and writes them through to GitHub.

Coding agents push to git-relay over SSH and never hold a GitHub credential. git-relay asks your policy about each push
and sends it to GitHub before accepting it, so a push that succeeds is already on GitHub. Fetches are refreshed from
GitHub first. A repository can also live on git-relay alone, with no copy on GitHub.

Who may push what is for you to say, in [Rego files](docs/interfaces/policy.md). git-relay ships an
[example](examples/policy) and no default: without a policy, it refuses every fetch and push.

Only a separate daemon holds the key of the GitHub App. Whoever controls the `git` user
[still controls what git-relay pushes](docs/decisions/only-the-publisher-daemon-holds-the-app-key.md), to every
repository that [the App is installed on](docs/runbooks/set-up-a-server.md#5-give-the-server-a-github-app).

## Run a server

[What a server needs](docs/architecture.md#what-a-server-needs) helps you decide. Then
[set up a server](docs/runbooks/set-up-a-server.md): the steps lead from Linux with Git and OpenSSH to a first push. Take
the program from a [release](https://github.com/lmarqs/git-relay/releases), or
[build it](docs/architecture.md#build-and-test).

To upgrade from 0.9 or older, follow [the steps for your version](docs/runbooks/upgrade.md) before you replace the
program. Otherwise it refuses every push, and with some versions every fetch, or lets a key add repositories you did not
mean to serve.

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
