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

- [Pushing](features/pushing.md): how a push is judged and sent to GitHub, and what is refused whatever the policy says.
- [Fetching](features/fetching.md): what a fetch shows, how a first use adds a repository, and what happens when GitHub
  is down.

## Runbooks

The steps of one job on a server, for whoever is doing it. A good page is named after the job, says what goes wrong
without it, and links to the pages that explain.

- [Set up a server](runbooks/set-up-a-server.md): from Linux with Git and OpenSSH to a first push.
- [Install a policy](runbooks/install-a-policy.md): starts one from the example, and says who may read and write it.
- [Add a repository](runbooks/add-a-repository.md): says which are added on first use, or creates one by hand.
- [Add a check](runbooks/add-a-check.md): scans pushes for secrets with gitleaks, or runs a program of your own.
- [Troubleshoot refusals](runbooks/troubleshoot-refusals.md): from the message of a refused fetch or push to its cause.
- [Upgrade](runbooks/upgrade.md): from 0.6 to 0.9 to the current version, and back.

## Standards

How to write something new that users will see, so that it fits what is there.

- [Commands and messages](standards/commands-and-messages.md): how to name a command or setting and word a message.

## Decisions

Why git-relay is built as it is, where another way was possible and changing course would be costly.

- [git-relay runs system Git](decisions/git-relay-runs-system-git.md): why it implements no part of Git itself.
- [Writes go through to GitHub, with no offline fallback](decisions/writes-go-through-to-github-with-no-offline-fallback.md):
  why a push waits for GitHub, and a repository with an upstream is not served while that is down.
- [Only the publisher daemon holds the App key](decisions/only-the-publisher-daemon-holds-the-app-key.md): why the key
  has a daemon and a user of its own, and what that does not protect against.
- [The owner's policy decides](decisions/the-owners-policy-decides.md): why git-relay has no rules of its own on who may
  push what.

## Architecture

[One page](architecture.md) on the parts, the users they run as, the locks and what a server needs.

## Glossary

[One page](glossary.md) on what the words of these pages mean, such as upstream and actor.

## One subject, several pages

Take the secret scan. That a check which fails refuses the push is a feature, in [Pushing](features/pushing.md). The
JSON it prints is an interface, in [Checks](interfaces/checks.md). How the refusal is worded is a standard. How to
switch the scan on is a runbook, [Add a check](runbooks/add-a-check.md). Which secrets are let through is none of these:
it is a rule in the owner's own policy, outside this repository.
