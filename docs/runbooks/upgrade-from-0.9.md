---
description: Upgrades a server from 0.9, moving repositories that it serves through symbolic links to their place.
audience: Whoever runs git-relay 0.9 and wants a newer version
---
# Upgrade from 0.9

The new program follows no symbolic link below [`relay.root`](../interfaces/configuration.md). It serves a repository
only when `OWNER` and `OWNER/REPO.git` there are both real directories. It refuses every fetch and push of any other
with `cannot open the repository; ask the server's owner`, and `git-relay repo sync` without a name leaves it out.
`relay.root` itself may still be a link.

Version 0.9 serves a moved repository as well, so move them before you replace the program, while nobody fetches or
pushes. Run the steps as root in an unpacked release, with another `relay.root` in place of `/srv/git`.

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

6. Replace the program, and restart the publisher:

   ```sh
   install -m 755 git-relay /usr/local/bin/git-relay &&
     systemctl restart git-relay-publisher
   ```
