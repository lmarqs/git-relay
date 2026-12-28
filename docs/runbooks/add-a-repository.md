---
description: Adds a repository to a server, with or without a copy on GitHub.
audience: Whoever wants git-relay to serve one more repository
---
# Add a repository

git-relay serves every repository under its Git root. Create the new one there as the `git` user:

```sh
git init --bare OWNER/REPO.git
git -C OWNER/REPO.git config remote.github.url https://github.com/OWNER/REPO   # leave out for one that stays local
```

With an address, the repository mirrors GitHub, and
[the first refresh replaces what is there](../features/fetching.md#the-first-fetch-replaces-what-is-there). Before you
set the address of a repository with work in it, push that work to GitHub, Dolt refs included. git-relay can push to
github.com only, and the GitHub App must be installed on the repository.

`git-relay repo sync OWNER/REPO` refreshes it at once and prints nothing when all is well.
