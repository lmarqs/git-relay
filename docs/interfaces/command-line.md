---
description: Lists the git-relay commands, their output and exit codes, and which of it is stable.
audience: Whoever runs git-relay on a server, scripts it, or changes a command
---
# Command line

People type these on the server, as the `git` user:

| Command | What it does |
| --- | --- |
| `git-relay policy test [DIR]` | Loads the policy in DIR, or the installed one, and runs its tests |
| `git-relay repo status OWNER/REPO` | Prints the last refresh and how each ref compares with GitHub's |
| `git-relay repo sync [OWNER/REPO]` | Refreshes one repository from GitHub, or all |

Other programs start these:

| Command | Started by |
| --- | --- |
| `git-relay serve` | sshd, for each connection, under the name `git-serve` |
| `git-relay pre-receive` | Git, for each push, under the name `pre-receive` |
| `git-relay publisher` | systemd |

## Exit codes and output

| Code | Meaning |
| --- | --- |
| 0 | It did what was asked |
| 1 | It failed, or found something wrong |
| 2 | The command was typed wrong; the usage is on standard error |

Standard output holds the answer and nothing else. Errors and warnings go to standard error, as
`git-relay repo sync: OWNER/REPO: what went wrong`. No command asks a question.

**`policy test`** exits 1 when the policy does not load or a test fails, and names the file and line, or the test. Given
a DIR, it also runs where git-relay is not configured, and warns that it then knows no checks. `lib/` is compiled even
when no other folder uses it. Without `repos/`, it runs what is there with the same exit code, and warns that every
fetch and push is refused. Its text is for people and may change.

**`repo status`** prints one line for each fact, which scripts may read:

```
last refresh: 2026-01-31T09:30:00Z
same refs/heads/main
differs refs/heads/fix
```

The time is in UTC, or the word `never`. A repository without a GitHub address has no ref lines. When GitHub cannot be
reached, it warns, compares with the last fetch and exits 0.

**`repo sync`** prints nothing when all is well. A repository that fails does not stop the others; the command then
exits 1.

## What is stable

Command names, operands, exit codes and the lines of `repo status`. Changing one is a breaking release.
