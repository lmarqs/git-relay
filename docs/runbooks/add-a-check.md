---
description: Adds a check of pushed commits to a server, with the gitleaks example.
audience: Whoever wants pushes scanned for secrets, or looked at by another program
---
# Add a check

A [check](../interfaces/checks.md) looks at the new commits of a push, and the policy decides what its findings mean.
Without one, nothing is scanned for secrets. [The example check](../../examples/checks/gitleaks) scans with
[gitleaks](https://github.com/gitleaks/gitleaks); it needs `bash`, gitleaks, `jq`, and `tee` and `wc` from coreutils,
on the `PATH` of the `git` user's SSH sessions.

1. Install the script:

   ```sh
   install -D -m 755 examples/checks/gitleaks /etc/git-relay/checks/gitleaks
   ```

2. List it in the [configuration file](../interfaces/configuration.md):

   ```ini
   [check "gitleaks"]
       command = /etc/git-relay/checks/gitleaks
   ```

3. Uncomment the rule in `branches/secrets.rego` and `dolt/secrets.rego` of your policy.
4. Test the policy again, with the program of the release: `./git-relay policy test /etc/git-relay/policy`. It reads the
   configuration file to learn the names of the checks.

The scan reads the diffs `git log` prints, which have no text for a binary file.
