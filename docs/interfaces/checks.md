---
description: Defines how git-relay runs a check script and what the script must print.
audience: Whoever writes a check for git-relay, such as a secret scan, or changes how checks run
keywords: [gitleaks, findings, plug-in, GIT_RELAY_REVISIONS]
---
# Checks

A check looks at the new commits of a push and prints what it found. The [policy](policy.md) decides what that means. A
server runs the checks its [configuration](configuration.md) lists, and none otherwise.
[examples/checks/gitleaks](../../examples/checks/gitleaks) is a complete one.

## What it gets

A check runs once for each pushed ref, except a deletion, in the bare repository, as the `git` user. Git commands there
see the new commits.
A push that leaves out more commits than the variable can hold is refused.

| Variable | Value |
| --- | --- |
| `GIT_RELAY_REPO` | `OWNER/REPO` |
| `GIT_RELAY_ACTOR` | The key's name |
| `GIT_RELAY_KIND` | `branch`, `tag` or `dolt` |
| `GIT_RELAY_NAME` | As `input.name` in the [policy](policy.md#the-facts) |
| `GIT_RELAY_TARGET` | As `input.target` |
| `GIT_RELAY_ACTION` | As `input.action` |
| `GIT_RELAY_REVISIONS` | Arguments for `git log` or `git rev-list` that select the new commits: object IDs and `--not`. Split them at spaces |

## What it prints

One JSON object, on standard output, with exit code 0:

```json
{"findings": [{"rule": "gpl-3.0", "message": "GPL license", "path": "lib/x.go", "commit": "9f2c", "id": "a1"}]}
```

Every field is text. `rule` and `message` are required; `path`, `commit` and `id` are empty when left out. With nothing
found, the list is empty.

Anything else refuses the push: another exit code, other output, a field that is not listed, over 1 MiB, or no end
within the time limit. A check that broke has not looked. The pusher sees the last 5 lines of the last 2 KiB of its
standard error, joined into one line, so it must not print secrets there. Programs it leaves running are stopped, and
one that still holds the check's output open refuses the push too.

The path in a finding is only as good as the tool: for a secret typed into a merge conflict, gitleaks 8.30.1 reports
`b/file` instead of `file`. A rule that lets a directory through then refuses it.

gitleaks also does not say when the Git it runs is killed without a word, as when memory runs out. The example then
finds nothing, and the push goes on unscanned.

## What is stable

The variables, the JSON fields and what refuses a push. A new variable may come in any release; anything else is a
breaking release.
