---
description: Sets how a new git-relay command, option, setting or message is named and worded.
audience: Whoever adds or reviews something users will see
---
# Commands and messages

The first draft of the policy work had a command `git-relay test-policy` beside `git-relay sync`, only because nothing
said how commands are named. Users learn one pattern, and a script keeps it for years.

MUST, SHOULD and MAY are used as in [BCP 14](https://www.rfc-editor.org/info/bcp14).

## Agree first

- A new or changed command, setting, fact, check field or message format MUST be written on its
  [interface page](../README.md#interfaces), a fact in [`openapi.yaml`](../../internal/policy/openapi.yaml), and agreed
  with the owner before it is built.
- The page and the code MUST change in the same pull request. Tests compare three tables with the code: the commands,
  the settings with their defaults, and the variables of a check. Nothing but review compares the rest, such as messages
  and output.
- Changing something a page calls stable MUST be a breaking release, whose note says what to do before upgrading.

## Commands

- A command that people type MUST be `git-relay <thing> <action>`, as `git-relay policy test`: the thing in the
  singular, operands last. People then find what they can do to a thing by its name.
- A command that sshd, Git or systemd starts MUST be one word, as `publisher`. Nobody types it, and renaming one stops
  servers that still have the old unit file.
- A renamed command gets no alias. Two names for one thing never go away.
- An option MUST be long, as `--name`, and SHOULD exist only when an operand cannot do.

## Messages

- A message MUST begin with what was refused or which command failed, then which repository or ref, then the reason. An
  agent reads the line without its context.
- It SHOULD say what to do next when that is not plain from the reason.
- It MUST use the user's words: "cannot reach the upstream", not the name of a function or a package. "Upstream" is the
  term for the repository on GitHub; the [glossary](../glossary.md) has the others.
- It MUST NOT hold a credential or the text of a secret.
- A refusal comes from `internal/relay`, through `relay.Refusal` when `cmd/` has the reason. Any other message goes
  through `say` or `relay.WithoutRetryPhrases`, for [the reason the Git page gives](../interfaces/git.md#messages).

## Settings

- A setting is `section.name` in Git's config format, with the program that reads it as its section.
- It SHOULD have a default that works, and MUST be added only when two servers really need different values.
