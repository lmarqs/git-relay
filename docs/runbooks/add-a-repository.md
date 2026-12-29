---
description: Adds a repository to a server, with or without a copy on GitHub.
audience: Whoever wants git-relay to serve one more repository
---
# Add a repository

git-relay serves every repository under its Git root. It adds a GitHub repository there by itself,
[the first time a client names it](../features/fetching.md#a-repository-that-is-not-on-the-server), when the policy
allows it and the GitHub App is installed on it. Nothing below is then needed. Say in the policy's `repos/` folder what
may be added, such as the repositories of one owner, in lower case:

```rego
package relay.repos

deny contains "only repositories below acme/ are added on first use" if {
	not input.on_server
	input.repo.owner.name != "acme"
}
```

To add none, and every repository by hand, use this rule instead:

```rego
package relay.repos

deny contains "only repositories on the server may be used" if not input.on_server
```

Without either rule, a key that the policy lets fetch or push any repository can add any that the App reaches.

A first download that takes longer than 30 s is refused each time. Raise
[`relay.fetchTimeout`](../interfaces/configuration.md) for it.

Create a repository by hand when it stays on the server only, when the policy does not let it be added, or when it is
public and the App is not installed on it: it can then be fetched but not pushed. Run these commands in the Git root,
[`relay.root`](../interfaces/configuration.md), as the `git` user. The publisher daemon reads the repository through the
group `git`, so the `umask` must let the group read, or pushes to GitHub fail:

```sh
umask 022
git init --bare OWNER/REPO.git
git -C OWNER/REPO.git config remote.github.url https://github.com/OWNER/REPO   # leave out for one that stays local
git -C OWNER/REPO.git symbolic-ref HEAD refs/heads/main   # only for one that stays local: its default branch
```

Without an address, the default branch is the one that `HEAD` names, whether it exists yet or not. Your policy may
protect it, as the example does. Name it before anybody pushes, because Git starts with a name of its own choice.

With an address, the repository mirrors GitHub, and
[the first refresh replaces what is there](../features/fetching.md#the-first-fetch-replaces-what-is-there). Before you
set the address of a repository with work in it, push that work to GitHub, Dolt refs included. git-relay can push to
github.com only, and only where the GitHub App is installed. The address must say its host, owner and name, or every
request for the repository is refused.

`git-relay repo sync OWNER/REPO` refreshes it at once. When all is well, it prints nothing but
[a warning for a branch that the server cannot show](../interfaces/command-line.md).
