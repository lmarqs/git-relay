---
description: Installs a first policy from the example, and says who may read and write it.
audience: Whoever sets up a git-relay server, or finds that one refuses every fetch and push
---
# Install a policy

Until a server has a [policy](../interfaces/policy.md), it refuses every fetch and push.

The policy is the directory that [`relay.policy`](../interfaces/configuration.md) names, `/etc/git-relay/policy` unless
you set it. To start from the example, run this as root in an unpacked release, into a folder that holds no policy yet,
then edit the copy:

```sh
install -d -m 755 /etc/git-relay /etc/git-relay/policy
(umask 022 && cp -r --no-preserve=mode examples/policy/. /etc/git-relay/policy)
./git-relay policy test /etc/git-relay/policy
```

The copy replaces files of the same name. In a checkout, `mise run build` writes the program to `dist/git-relay`.

The policy also decides what is added: a key can
[add](../features/fetching.md#a-repository-that-is-not-on-the-server) each repository that the policy lets it use and
that the GitHub App reaches. The example allows that below `acme/`. Put your own owner's name, in lower case, in place
of `acme` in `repos/names.rego` and `repos/names_test.rego`. Or, to refuse every repository that is not on the server,
write [the rule that refuses all](add-a-repository.md) to `repos/names.rego` and delete `repos/names_test.rego`.

On a repository that mirrors GitHub, the example lets `worker-*` and `user-*` keys push new commits to branches below
`agents/` and Dolt's own files to Dolt refs, and refuses deletions, branch rewrites, tags and changes to `.github`,
among other things. No branch belongs to one key: any of them may fast-forward a branch another pushed. The files state
each rule. `lib/content.rego` holds the protected paths and the largest number of merge parents, for branches and Dolt
refs alike.

The `git` user must be able to read the directory. Let only root write it: whoever writes it decides what is pushed.

A server without a policy tells its clients only that no policy allows the request, and one whose policy is broken or
cannot be read says only that. Both write to syslog, tagged `git-relay`, what is missing or wrong.
