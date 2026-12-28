---
description: Upgrades a server from 0.9, moving repositories that it serves through symbolic links to their place.
audience: Whoever runs git-relay 0.9 and wants a newer version
---
# Upgrade from 0.9

The new program follows no symbolic link below [`relay.root`](../interfaces/configuration.md). It serves a repository
only when `OWNER` and `OWNER/REPO.git` there are both real directories. It refuses every fetch and push of any other
with `cannot open the repository; ask the server's owner`, and `git-relay repo sync` without a name leaves it out.
`relay.root` itself may still be a link.

Version 0.9 serves a moved repository as well, so move them before you replace the program. As root in an unpacked
release, with another `relay.root` in place of `/srv/git`:

1. List the links. The `/` after the root matters when the root is a link itself:

   ```sh
   find /srv/git/ -mindepth 1 -maxdepth 2 -type l
   ```

   Leave `git-shell-commands/git-serve` as it is: the server needs that link. Only links named `OWNER` or
   `OWNER/REPO.git` matter below. Without any, go on with step 6.

2. Before you move or delete anything, save where each link leads. A linked owner can hold links too, which step 1 does
   not show, and a relative one such as `../app.git` leads elsewhere once its owner is moved. This lists them all:

   ```sh
   find /srv/git/ /srv/git/*/ -mindepth 1 -maxdepth 1 -type l -exec sh -c \
     'printf "%s -> %s\n" "$1" "$(readlink -e "$1")"' sh {} \; | tee git-relay-links.txt
   ```

3. Delete with `rm` the links that are not to be moved. Give clients the address with the name that stays, and look for
   the other in your [policy](../interfaces/policy.md). These are:

   - a second name: a link to a repository or an owner that has a real directory in the root, or that is in the
     directory of a linked owner;
   - all but one of the links that lead to the same place;
   - a link that leads nowhere, which has nothing after the arrow.

4. Move what each of the other links leads to into the place of the link, while nobody fetches or pushes. Move every
   linked repository first, those inside a linked owner included, and the linked owners last. For an owner, set `link`
   to `/srv/git/OWNER`: all its repositories move together. Set `target` to what `git-relay-links.txt` has after the
   arrow. Do not look it up again: a link that led there through one you have deleted now leads nowhere. `git` has to
   own what is moved, and its group, which the publisher daemon is in, has to be able to read it:

   ```sh
   link=/srv/git/OWNER/REPO.git
   target=/path/from/git-relay-links.txt
   if test -d "$target"; then
     mv -T "$target" /srv/git/.moving &&
       chown -hR git:git /srv/git/.moving &&
       chmod -R u+rwX,g+rX /srv/git/.moving &&
       rm "$link" &&
       mv -T /srv/git/.moving "$link"
   else
     echo "nothing moved: $target is not a directory"
   fi
   ```

   git-relay serves nothing in `.moving`, so no client sees half a copy when the target is on another disk. To keep the
   repositories on that disk, move the whole root there instead, and make `relay.root` the link.

5. Repeat the command of step 1, which now lists none but the server's own link. Then check each repository that you
   moved, those of a moved owner included. This names what differs from GitHub, and fails when `git` cannot read the
   repository:

   ```sh
   runuser -u git -- git-relay repo status OWNER/REPO
   ```

6. Replace the program, and restart the publisher:

   ```sh
   install -m 755 git-relay /usr/local/bin/git-relay &&
     systemctl restart git-relay-publisher
   ```
