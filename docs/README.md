---
description: Maps the kinds of page kept here, and what each one owns.
audience: Whoever looks for a fact about git-relay or is about to write one down
---
# Documentation

People, scripts and agents rely on what git-relay shows them: its commands, settings, messages and the facts it gives a
policy. Those are a contract. The [interfaces](#interfaces) own it, and the code follows them: change the page first,
with the owner's agreement, then the code.

Each fact has one page. Other pages link to it.

## Interfaces

What someone outside git-relay calls, writes or reads, and may depend on. A good page lists all of it, says what will
not change without a breaking release, and what may. A name, a format or an exit code belongs here.

- [Command line](interfaces/command-line.md): the commands people run on the server.
- [Configuration](interfaces/configuration.md): the settings file.
- [Policy](interfaces/policy.md): the Rego folders, the facts they get and the answer they give. The fields of the
  facts are defined in [`internal/policy/openapi.yaml`](../internal/policy/openapi.yaml), which the program reads.
- [Checks](interfaces/checks.md): how a check script is run and what it prints.
- [Git over SSH](interfaces/git.md): keys, addresses and the messages someone pushing or fetching sees.

## Features

What git-relay does for its users, step by step, and what it does not do. A good page explains a behavior and why it is
so, and names no output format.

- [Pushing](features/pushing.md)
- [Fetching](features/fetching.md)

## Runbooks

The steps of one job on a server, for whoever is doing it. A good page is named after the job, says what goes wrong
without it, and links to the pages that explain.

- [Install a policy](runbooks/install-a-policy.md)
- [Add a repository](runbooks/add-a-repository.md)
- [Add a check](runbooks/add-a-check.md)
- [Upgrade from 0.6 or older](runbooks/upgrade-from-0.6.md)
- [Upgrade from 0.7](runbooks/upgrade-from-0.7.md)
- [Upgrade from 0.8](runbooks/upgrade-from-0.8.md)
- [Upgrade from 0.9](runbooks/upgrade-from-0.9.md)

## Standards

How to write something new that users will see, so that it fits what is there.

- [Commands and messages](standards/commands-and-messages.md)

## Decisions

Why git-relay is built as it is, where another way was possible and changing course would be costly:
[system Git](decisions/git-relay-runs-system-git.md),
[no offline copy](decisions/writes-go-through-to-github-with-no-offline-fallback.md),
[who holds the key](decisions/only-the-publisher-daemon-holds-the-app-key.md),
[who says what may be pushed](decisions/the-owners-policy-decides.md).

## Architecture

[One page](architecture.md) on the parts, the users they run as, the locks and what a server needs.

## One subject, several pages

Take the secret scan. That a check which fails refuses the push is a feature, in [Pushing](features/pushing.md). The
JSON it prints is an interface, in [Checks](interfaces/checks.md). How the refusal is worded is a standard. How to
switch the scan on is a runbook, [Add a check](runbooks/add-a-check.md). Which secrets are let through is none of these:
it is a rule in the owner's own policy, outside this repository.
