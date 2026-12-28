---
description: Why git-relay has no rules of its own on who may push what, and asks Rego files that the owner writes.
audience: Whoever wants to build a rule into git-relay, or to replace Rego or OPA.
---
# The owner's policy decides

git-relay asks Rego files of the server's owner whether a fetch or push may go on, through the OPA library. It ships no
policy, only [an example](../../examples/policy), and refuses everything on a server without one.

## What forces it

- Servers differ in who may push what: which names keys have, which branches and tags they may write, which files are
  protected, how large a file may be. A rule of git-relay's own would be wrong for some of them.
- The rules guard against untrusted agents, so no push may change them, and a mistake in them must not open the server.
- An owner has to be able to test a change of the rules before a push meets it.

## Options

- **Rules in the program, adjusted by settings.** Nothing to write before the first push. Every new wish is a new
  setting and a release, and the rules that fit no setting are not to be had.
- **A script of the owner's that answers for each ref.** Any language. Each script would gather its own facts from Git,
  and could reach the network and the clock, so what it decides could not be tested from its input alone.
- **A policy server that git-relay asks over the network.** One place for many servers' rules. It adds a service to run,
  and every fetch and push would fail with it.
- **Rego files, evaluated in the process** (chosen). A policy is a function of the facts it is given, with tests in the
  same language, and no service. OPA checks it against [the definition of the facts](../../internal/policy/openapi.yaml)
  when it loads, and can find a misspelled fact there.

## Consequences

- The policy belongs to whoever writes it: git-relay asks it with true facts and obeys the answer. Finding typos in a
  policy or its tests is not this repository's responsibility.
- A new server refuses everything until its owner writes or copies a policy, and upgrading from built-in rules needs one
  first.
- The facts are [a contract](../interfaces/policy.md#what-is-stable): changing or removing one is a breaking release. One
  OpenAPI file defines them, and git-relay refuses a request whose facts do not fit it: Rego skips a rule that reads a
  missing fact, which would let the push through.
- What needs a program of its own, such as a secret scan, is [a check](../interfaces/checks.md), whose findings the
  policy judges.
- git-relay depends on OPA, its one direct dependency.
- [The publisher daemon does not ask the policy](only-the-publisher-daemon-holds-the-app-key.md#what-it-does-not-protect-against):
  the rules hold for what comes through the hook.
