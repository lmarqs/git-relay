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
   `OWNER/REPO.git` matter below. Without any, go on with step 5.

2. See where each one leads:

   ```sh
   readlink -f /srv/git/OWNER/REPO.git
   ```

   If that is the place of a repository or an owner in the root, the link is only a second name. Give clients the
   address with the first name, look for the second in your [policy](../interfaces/policy.md), and delete the link with
   `rm`. Do not move what it leads to.

3. Move each of the others to the place of its link, while nobody fetches or pushes. For a linked owner, set `link` to
   `/srv/git/OWNER`: all its repositories move together. `git` has to own what is moved, and its group, which the
   publisher daemon is in, has to be able to read it:

   ```sh
   link=/srv/git/OWNER/REPO.git
   target=$(readlink -f "$link") &&
     mv -T "$target" /srv/git/.moving &&
     chown -hR git:git /srv/git/.moving &&
     chmod -R u+rwX,g+rX /srv/git/.moving &&
     rm "$link" &&
     mv -T /srv/git/.moving "$link"
   ```

   git-relay serves nothing in `.moving`, so no client sees half a copy when the target is on another disk. To keep the
   repositories on that disk, move the whole root there instead, and make `relay.root` the link.

4. List the links again, because an owner that you moved can hold some, and repeat until none is left to move. Then
   check each repository that you moved. This names what differs from GitHub, and fails when `git` cannot read the
   repository:

   ```sh
   runuser -u git -- git-relay repo status OWNER/REPO
   ```

5. Replace the program, and restart the publisher:

   ```sh
   install -m 755 git-relay /usr/local/bin/git-relay &&
     systemctl restart git-relay-publisher
   ```
