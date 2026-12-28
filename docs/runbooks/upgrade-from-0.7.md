---
description: Upgrades a server from 0.7, giving its policy the rule that says what may be added.
audience: Whoever runs git-relay 0.7 and wants a newer version
---
# Upgrade from 0.7

The new program [adds a repository on its first use](../features/fetching.md#a-repository-that-is-not-on-the-server), and
[`input.on_server`](../interfaces/policy.md#the-facts) is how a policy says which. Replace the program alone and a key can
add whatever your policy admits. The rule cannot go in first either: 0.7 does not load a policy that reads the fact, and
refuses everything.

The new program also gives the policy other facts than 0.7 did, and does not load one that reads the old. The steps below
have you rewrite the copy with [the tables for 0.8](upgrade-from-0.8.md#the-facts), whose facts are those of 0.7 and
`input.on_server`.

If `relay.root` holds symbolic links to repositories or owners, first do
[steps 1 to 5 for 0.9](upgrade-from-0.9.md): the new program serves nothing through them.

The new program refuses every push without a link that only root can make. Make it with
[step 6 for 0.9](upgrade-from-0.9.md) before you replace the program, and when all is done here, do steps 8 and 9 there.

As root in an unpacked release:

1. Copy the policy directory. With another [`relay.policy`](../interfaces/configuration.md), put it in place of
   `/etc/git-relay/policy` here and below. Neither `policy.new` nor `policy.old` may exist yet: `cp` and `mv` would put
   one directory inside the other. `-L` copies what a symbolic link leads to, so that no edit of the copy reaches the
   policy in use:

   ```sh
   cp -aL /etc/git-relay/policy /etc/git-relay/policy.new
   ```

2. Add a rule on `input.on_server` to `repos/` in the copy, in a new file, `names.rego` below. If the folder has a file
   of that name already, take another. To add the repositories of one owner, copy the example's, then put the owner's
   name, in lower case, in place of `acme` in it:

   ```sh
   cp examples/policy/repos/names.rego /etc/git-relay/policy.new/repos/names.rego
   ```

   To go on adding every repository by hand, write [the rule that refuses all](add-a-repository.md) to that file
   instead.

3. Rewrite the other rules of the copy and their tests, as [the page for 0.8](upgrade-from-0.8.md#the-facts) says, and do its
   steps on checks and addresses. In the tests of `repos/`, also add `"on_server": true` to the facts, or the new rule
   refuses them.
4. Test the copy with the new program:

   ```sh
   ./git-relay policy test /etc/git-relay/policy.new
   ```

5. Put the copy in place of the policy, then replace the program and the unit, and restart the publisher. Between the
   first two, the old program cannot load the policy and refuses everything, so nothing is added that the rule would
   refuse. The old policy stays in `policy.old`:

   ```sh
   mv /etc/git-relay/policy /etc/git-relay/policy.old &&
     mv /etc/git-relay/policy.new /etc/git-relay/policy &&
     install -m 755 git-relay /usr/local/bin/git-relay.new &&
     mv -T /usr/local/bin/git-relay.new /usr/local/bin/git-relay &&
     install -m 644 systemd/git-relay-publisher.service /etc/systemd/system/ &&
     systemctl daemon-reload &&
     systemctl restart git-relay-publisher
   ```
6. If you use [the example gitleaks check](../../examples/checks/gitleaks), install it again with the first step of
   [Add a check](add-a-check.md). Merge edits of your own into the new script first.
