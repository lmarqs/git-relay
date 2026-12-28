---
description: Upgrades a server from 0.9, moving linked repositories and the link to the hook.
audience: Whoever runs git-relay 0.9 and wants a newer version
---
# Upgrade from 0.9

The new program follows no symbolic link below [`relay.root`](../interfaces/configuration.md). It serves a repository
only when `OWNER` and `OWNER/REPO.git` there are both real directories. It refuses every fetch and push of any other
with `cannot open the repository; ask the server's owner`, and `git-relay repo sync` without a name leaves it out.
`relay.root` itself may still be a link.

It also refuses every push, with `the server's pre-receive hook is not git-relay's; ask the server's owner`, until
`/usr/local/lib/git-relay/hooks/pre-receive` is a link to it. Version 0.9 makes a link in the repository at each push.

Version 0.9 serves a moved repository as well, and does not look at the new link, so do both before you replace the
program. Move repositories while nobody fetches or pushes. Run the steps as root in an unpacked release, with another
`relay.root` in place of `/srv/git`.

1. List the links. The `/` after the root matters when the root is a link itself:

   ```sh
   find /srv/git/ -mindepth 1 -maxdepth 2 -type l
   ```

   The server needs `git-shell-commands` and `git-serve` in it. If no other link is an `OWNER` or an `OWNER/REPO.git`,
   go on with step 6.

2. Save every name that 0.9 serves, those behind links included:

   ```sh
   (cd -P /srv/git && find -L . -mindepth 2 -maxdepth 2 -type d -printf '%P\n') |
     LC_ALL=C grep -xiE '[a-z0-9][a-z0-9._-]*/[a-z0-9._-]+\.git' | grep -vi '\.\..*\.git$' |
     sort > /root/served.txt
   ```

   One repository can have several names. The one that is a real directory stays or, when all are links, the first in
   the file. To keep another, move its line to the top.

3. Move what is behind the links into the root. `git` has to own it, and its group, which the publisher daemon is in,
   has to be able to read it. The old place gets a link to the new one, so that other links there still lead to it:

   ```sh
   (
     set -eu
     cd -P /srv/git
     names=$(cut -d/ -f1 /root/served.txt | awk '!seen[$0]++' && cat /root/served.txt)
     # A relative link would lead elsewhere once its owner is moved.
     for name in $names; do
       [ ! -L "$name" ] || ln -sfn "$(readlink -e "$name")" "$name"
     done
     for name in $names; do
       [ -L "$name" ] || continue
       from=$(readlink -e "$name")
       # A second name of what is in its place already.
       if echo "$names" | grep -qxF "${from#"$PWD"/}"; then continue; fi
       if [ ! -d "$from" ] || [ -e .moving ]; then
         echo "stopped at $name: $from is no directory, or $PWD/.moving exists"
         exit 1
       fi
       echo "moving $from to $name"
       mv -T "$from" .moving
       chown -hR git:git .moving
       chmod -R u+rwX,g+rX .moving
       rm "$name"
       mv -T .moving "$name"
       ln -s "$PWD/$name" "$from"
     done
   )
   ```

   If a command fails, correct the cause and do the rest of the loop by hand for the last name it printed, from that
   command on. An `mv` to another disk that fails can leave half a copy: delete `.moving` when the old place still has
   everything. Then run the whole block again. To keep the repositories on another disk, move the whole root there
   instead, and make `relay.root` the link.

4. Account for every name. Only a name that is alone on its line or `is now` another is right; do not go on while one is
   `NOT SERVED`:

   ```sh
   (cd -P /srv/git && while read -r name; do
     real=$(readlink -e "$name") real=${real#"$PWD"/}
     if [ "$real" = "$name" ]; then echo "$name"
     elif grep -qxF "$real" /root/served.txt; then echo "$name is now $real"
     else echo "NOT SERVED: $name"; fi
   done < /root/served.txt)
   ```

   Give clients the new name of each that `is now` another, and look for the old one in your
   [policy](../interfaces/policy.md).

5. Repeat step 1 and delete with `rm` the links it lists, except the two of step 1 and any that are not git-relay's.
   Then check each repository that you moved. This names what differs from GitHub, and fails when `git` cannot read the
   repository:

   ```sh
   runuser -u git -- git-relay repo status OWNER/REPO
   ```

6. Make the link to the hook, and check that `git` can reach it. The last command prints nothing when it cannot:

   ```sh
   install -d -m 755 /usr/local/lib/git-relay /usr/local/lib/git-relay/hooks &&
     ln -sfT /usr/local/bin/git-relay /usr/local/lib/git-relay/hooks/pre-receive &&
     runuser -u git -- test /usr/local/lib/git-relay/hooks/pre-receive -ef /usr/local/bin/git-relay && echo linked
   ```

7. Replace the program and the unit, and restart the publisher. The new program is renamed into place because the hook
   is a link to its path, and Git accepts a push without the policy when nothing is there. The new unit makes the link
   again whenever it is missing or wrong as the daemon starts. This overwrites edits to the unit's file: move them to
   `systemctl edit git-relay-publisher` first:

   ```sh
   install -m 755 git-relay /usr/local/bin/git-relay.new &&
     mv -T /usr/local/bin/git-relay.new /usr/local/bin/git-relay &&
     install -m 644 systemd/git-relay-publisher.service /etc/systemd/system/ &&
     systemctl daemon-reload &&
     systemctl restart git-relay-publisher
   ```

8. List what the repositories' own `relay-hooks` directories hold besides the link:

   ```sh
   find /srv/git/ -mindepth 4 -maxdepth 4 -path '*.git/relay-hooks/*' ! -name pre-receive
   ```

   Version 0.9 ran an `update`, `post-receive`, `post-update` or `reference-transaction` that it found there. The new
   program runs none, so give what such a hook did another place. A `pre-receive.NUMBER` is what a push that was cut
   short left behind.

9. Once the pushes that began before step 7 have ended, delete these directories, with all that step 8 listed:

   ```sh
   find /srv/git/ -mindepth 3 -maxdepth 3 -path '*.git/relay-hooks' -exec rm -r {} +
   ```
