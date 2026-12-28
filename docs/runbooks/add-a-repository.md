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
	not startswith(input.repo, "acme/")
}
```

Without such a rule, a key that the policy lets fetch or push any repository can add any that the App reaches.

A first download that takes longer than 30 s is refused each time. Raise
[`relay.fetchTimeout`](../interfaces/configuration.md) for it.

Create a repository by hand when it stays on the server only, or when the policy does not let it be added. Do it as the
`git` user:

```sh
git init --bare OWNER/REPO.git
git -C OWNER/REPO.git config remote.github.url https://github.com/OWNER/REPO   # leave out for one that stays local
```

With an address, the repository mirrors GitHub, and
[the first refresh replaces what is there](../features/fetching.md#the-first-fetch-replaces-what-is-there). Before you
set the address of a repository with work in it, push that work to GitHub, Dolt refs included. git-relay can push to
github.com only, and the GitHub App must be installed on the repository.

`git-relay repo sync OWNER/REPO` refreshes it at once and prints nothing when all is well.
