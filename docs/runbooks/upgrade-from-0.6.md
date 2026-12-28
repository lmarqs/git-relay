---
description: Upgrades a server from 0.6 or older, whose rules were built in, to one with a policy.
audience: Whoever runs git-relay 0.6 or older and wants a newer version
---
# Upgrade from 0.6 or older

Up to 0.6, git-relay had its rules built in. From 0.7 it has none and refuses everything without a policy, does not scan
for secrets by itself, and refuses a configuration file that still has `gitleaks` in its `[relay]` section.

In a repository without a GitHub address, where a `user-*` key could push anything Git allows, some pushes are now
[refused whatever the policy says](../features/pushing.md#refused-whatever-the-policy-says). Push in parts, and keep
other refs elsewhere. A tag or Dolt ref there cannot be moved to something that leads to no commit. A
[configured check](add-a-check.md) runs on those pushes too, and one that fails or does not finish refuses them.

If `relay.root` holds symbolic links to repositories or owners, first do
[steps 1 to 5 for 0.9](upgrade-from-0.9.md): the new program serves nothing through them. The command of step 5 is
`git-relay status` in the old program.

The new program refuses every push without a link that only root can make. Make it with
[step 6 for 0.9](upgrade-from-0.9.md) before you replace the program.

Prepare everything with the new program before you replace the old one, as root in an unpacked release:

1. Save what the old program says of each repository. Its `allow` lines name the Dolt refs you opted in, and its
   `protect` lines the paths a push may not change. The new program prints neither and has no `git-relay policy` command,
   so this is your record of the rules to write. The loop stops at the first repository that fails, and then writes no
   `git-relay-status.txt`. It needs bash, for `shopt`. With another `relay.root`, put it in place of `/srv/git`:

   ```sh
   (shopt -s dotglob # for OWNER/.github and its like; no owner's name begins with a dot
   for dir in /srv/git/[!.]*/*.git; do
     repo=${dir#/srv/git/} repo=${repo%.git}
     echo "== $repo"
     runuser -u git -- git-relay status "$repo" || exit 1
   done) > git-relay-status.tmp && mv git-relay-status.tmp git-relay-status.txt
   ```

   The old program showed a fetch only the Dolt refs you had opted in. The new one shows every ref below `refs/dolt/`
   to whoever may read the repository, and no policy hides one. Before you upgrade, look at what each repository has
   there on GitHub, with your own access to it:

   ```sh
   git ls-remote https://github.com/OWNER/REPO 'refs/dolt/*'
   ```

2. Copy the configuration file, and delete `hooks` and `gitleaks` from the copy, `config.new`. Without `hooks`, git-relay
   looks where step 6 for 0.9 puts the link. A file must set something: keep `root` if nothing else is left.

   ```sh
   cp -p /etc/git-relay/config /etc/git-relay/config.new
   ```

3. Have the new program read the copy, in every command you run from this shell:

   ```sh
   export GIT_RELAY_CONFIG=/etc/git-relay/config.new
   ```

4. [Install a policy](install-a-policy.md). Nothing that `git-relay policy` set for a repository is read, so write the
   rules of `git-relay-status.txt` into your policy, in Rego. The example accepts every Dolt ref, not only the ones opted
   in. A policy written from the old rules also needs a rule that says
   [what is added on first use](add-a-repository.md), which the old program never did.
5. To go on scanning for secrets, [add the check](add-a-check.md), listing it in `config.new`: the old program refuses a
   configuration file that lists one. Then test the policy with the new program:

   ```sh
   ./git-relay policy test
   ```

6. Replace the program and the unit, put the copy in place of the configuration file, and restart the publisher:

   ```sh
   unset GIT_RELAY_CONFIG
   install -m 755 git-relay /usr/local/bin/git-relay.new &&
     mv -T /usr/local/bin/git-relay.new /usr/local/bin/git-relay &&
     mv /etc/git-relay/config.new /etc/git-relay/config &&
     install -m 644 systemd/git-relay-publisher.service /etc/systemd/system/ &&
     systemctl daemon-reload &&
     systemctl restart git-relay-publisher
   ```

7. In cron jobs, units and scripts, write `git-relay repo status` and `git-relay repo sync` for `git-relay status` and
   `git-relay sync`. Change scripts that read the `allow` and `protect` lines of `git-relay status`: `git-relay repo
   status` has none.
