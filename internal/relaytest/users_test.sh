#!/usr/bin/env bash
# git-relay under the Unix users the git server gives it, behind a real sshd.
# mise run test:relay-users runs this as root in a throwaway ubuntu container,
# with the binary beside it.
set -euo pipefail

export DEBIAN_FRONTEND=noninteractive
apt-get update -qq > /dev/null
apt-get install -y -qq git openssh-server openssh-client curl > /dev/null

here="$(cd "$(dirname "$0")" && pwd)"
key=/etc/git-relay/key.pem
socket=/run/git-relay/publisher.sock
upstream=/srv/upstream/r.git
relay=/srv/git/o/r.git

as() {
  local user="$1"
  shift
  setpriv --reuid="$user" --regid="$(id -g "$user")" --init-groups -- "$@"
}

fail() {
  echo "FAIL: $1" >&2
  [[ ! -f /tmp/daemon.log ]] || sed 's/^/  daemon: /' /tmp/daemon.log >&2
  exit 1
}

# Usage: denied USER FILE. The file must be there, so that only its permissions
# can be what stops the user.
denied() {
  local out
  [[ -s "$2" ]] || fail "$2 is missing or empty, so denying it proves nothing"
  if out="$(as "$1" cat "$2" 2>&1)"; then
    fail "$1 can read $2"
  fi
  [[ "$out" == *"Permission denied"* ]] || fail "$1 reading $2: $out"
  echo "ok: $1 cannot read $2"
}

install -m 755 "$here/git-relay" /usr/local/bin/git-relay
printf '#!/bin/sh\nexit 0\n' > /usr/local/bin/gitleaks
chmod 755 /usr/local/bin/gitleaks

# The users and directories of the git server.
useradd --system --create-home --home-dir /srv/git --shell "$(command -v git-shell)" git
usermod --password '*' git
chmod 750 /srv/git
install -d -m 700 -o git -g git /srv/git/.ssh
useradd --system --no-create-home --home-dir /var/lib/git-relay --gid git --shell /usr/sbin/nologin git-relay
useradd --create-home --shell /bin/bash worker
useradd --system --no-create-home --home-dir /var/lib/git-publish --shell /usr/sbin/nologin publisher
usermod -a -G git publisher
# The Bash publisher's directories, as git-server.sh makes them.
bash <(grep -E '^install -d .*/var/lib/git-publish' "$here/git-server.sh")
useradd --system --no-create-home --shell /usr/sbin/nologin intruder
install -d -m 755 /etc/git-relay
# What the key holds does not matter: the upstream here is not on GitHub.
(umask 077 && echo 'not a real key' > "$key")
install -d -m 750 -o git-relay -g git /run/git-relay
install -d -m 700 -o git-relay -g git /var/lib/git-relay

# The upstream belongs to the daemon, which pushes to it; serve only reads it.
git -c init.defaultBranch=main init -q /tmp/seed
git -C /tmp/seed -c user.name=seed -c user.email=seed@example.test commit -q --allow-empty -m initial
git init -q --bare -b main "$upstream"
git -C /tmp/seed push -q "$upstream" main
# GitHub runs none of the git server's hooks.
git -C "$upstream" config core.hooksPath hooks
chown -R git-relay:git "$upstream"
git config --system safe.directory "$upstream"

# The Bash server's hooks, system-wide as git-server:up installs them: only what
# serve sets per request keeps them from a switched repo.
install -d -m 755 /usr/local/share/git-hooks
install -m 755 "$here/git-ref-policy" /usr/local/bin/git-ref-policy
ln -s /usr/local/bin/git-ref-policy /usr/local/share/git-hooks/git-ref-policy
install -m 755 "$here/git-pre-receive" "$here/git-post-receive" /usr/local/share/git-hooks/
mv /usr/local/share/git-hooks/git-pre-receive /usr/local/share/git-hooks/pre-receive
mv /usr/local/share/git-hooks/git-post-receive /usr/local/share/git-hooks/post-receive
git config --system core.hooksPath /usr/local/share/git-hooks

# A repo switched to git-relay.
as git env HOME=/srv/git git init -q --bare -b main "$relay"
as git git --git-dir="$relay" config remote.github.url "file://$upstream"
as git git --git-dir="$relay" config relay.enabled true
install -d -m 755 /usr/local/share/git-relay-hooks /srv/git/git-shell-commands
ln -s /usr/local/bin/git-relay /usr/local/share/git-relay-hooks/pre-receive
ln -s /usr/local/bin/git-relay /srv/git/git-shell-commands/git-serve

install -d -m 700 -o worker -g worker /home/worker/.ssh
as worker ssh-keygen -q -t ed25519 -N '' -C worker-1 -f /home/worker/.ssh/id_ed25519
echo "restrict,environment=\"GIT_ACTOR=worker-1\" $(cat /home/worker/.ssh/id_ed25519.pub)" > /srv/git/.ssh/authorized_keys
chown git:git /srv/git/.ssh/authorized_keys
chmod 600 /srv/git/.ssh/authorized_keys

ssh-keygen -A > /dev/null
cat > /etc/ssh/sshd_config.d/10-git-server.conf << 'CONF'
PasswordAuthentication no
PermitUserEnvironment GIT_ACTOR
Match User git
    ForceCommand git-serve
CONF
install -d /run/sshd
/usr/sbin/sshd

# The daemon as its unit starts it: this root shell opens the key and passes it
# on standard input, and the umask is the unit's.
# It replaces the shell that calls it, so that $! is the daemon.
start_daemon() {
  umask 007
  exec setpriv --reuid=git-relay --regid=git --clear-groups -- env -i PATH="$PATH" GIT_RELAY_APP_ID=1 \
    GIT_RELAY_PROTOCOLS=https:file STATE_DIRECTORY=/var/lib/git-relay git-relay publisher
}

# The daemon refuses an App ID without a key, so its starting below shows that
# the key reached it.
if out="$(timeout 10 bash -c "$(declare -f start_daemon); start_daemon" < /dev/null 2>&1)"; then
  fail "the daemon started without a key"
fi
[[ "$out" == *"its key is empty"* ]] || fail "the daemon without a key said: $out"
echo "ok: the daemon does not start without the key"

start_daemon < "$key" 2> /tmp/daemon.log &
daemon=$!

ask() {
  as "$1" curl -sS --max-time 10 --unix-socket "$socket" -o /dev/null -w '%{http_code}' \
    -d '{"url":""}' http://publisher/read-token
}
for _ in $(seq 100); do
  [[ -S "$socket" ]] && break
  sleep 0.1
done

# The socket is open to the git group alone.
[[ "$(ask git)" == 200 ]] || fail "git cannot ask the daemon"
echo "ok: git can open the socket"
rc=0
out="$(ask intruder 2>&1)" || rc=$?
# curl exits 7 when it cannot connect.
[[ "$rc" == 7 ]] || fail "another user asking the daemon: exit $rc, $out"
echo "ok: another user cannot open the socket"

# By number: ps cuts a name as long as git-relay short.
read -r uid gid < <(ps -o uid=,gid= -p "$daemon")
[[ "$uid $gid" == "$(id -u git-relay) $(id -g git)" ]] || fail "the daemon runs as $uid $gid"
# Its own user can read where its descriptors lead. Seeing the socket among them
# shows that a key file held open would show too.
held="$(as git-relay ls -l "/proc/$daemon/fd")" || fail "cannot list the daemon's descriptors: $held"
[[ "$held" == *socket:* ]] || fail "the daemon's socket is not among its descriptors: $held"
[[ "$held" != *key.pem* ]] || fail "the daemon still holds the key file open: $held"
echo "ok: the daemon runs as git-relay and has closed the key file"

# A worker pushes over ssh.
worker() {
  as worker env HOME=/home/worker GIT_AUTHOR_NAME=w GIT_AUTHOR_EMAIL=w@example.test \
    GIT_COMMITTER_NAME=w GIT_COMMITTER_EMAIL=w@example.test \
    GIT_SSH_COMMAND='ssh -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR' \
    "$@"
}
worker git clone -q git@127.0.0.1:o/r.git /home/worker/r || fail "the clone failed"
worker sh -c 'cd /home/worker/r && echo work > file && git add file && git commit -qm work' || fail "the commit failed"
worker git -C /home/worker/r push -q origin HEAD:refs/heads/x || fail "the push failed"
head="$(worker git -C /home/worker/r rev-parse HEAD)"
[[ "$(as git-relay git --git-dir="$upstream" rev-parse refs/heads/agents/x)" == "$head" ]] || fail "the upstream lacks the push"
[[ "$(as git git --git-dir="$relay" rev-parse refs/heads/x)" == "$head" ]] || fail "the relay lacks the push"
echo "ok: a push succeeds and reaches the upstream"

# Positive cases first: each user can read what is theirs.
[[ "$(cat "$key")" == 'not a real key' ]] || fail "root cannot read the key"
as git cat /srv/git/.ssh/authorized_keys > /dev/null || fail "git cannot read its authorized_keys"
as git-relay cat "$relay/config" > /dev/null || fail "git-relay cannot read the relay repo"
denied git "$key"
denied git-relay "$key"
denied git-relay /srv/git/.ssh/authorized_keys

# Back to the Bash server: switch runs as git, queues what the upstream has and
# leaves the receipts to the publisher, whose directories git cannot write.
# As git-publish makes it on its first run.
as publisher mkdir -p /var/lib/git-publish/marks
install -m 755 "$here/git-serve" /usr/local/bin/git-serve-bash
install -m 755 "$here/git-sync" /usr/local/bin/git-sync
as git env HOME=/srv/git git-relay switch o/r off > /dev/null || fail "switch off as git failed"
[[ "$(as git git --git-dir="$relay" rev-parse refs/vetted/heads/x)" == "$head" ]] || fail "switch off did not queue x"
for dir in /var/lib/git-publish /var/lib/git-publish/marks /var/lib/git-publish/read-tokens; do
  [[ -d "$dir" ]] || fail "$dir is missing, so that git cannot write it proves nothing"
  if out="$(as git touch "$dir/planted" 2>&1)"; then
    fail "git can write $dir"
  fi
  [[ "$out" == *"Permission denied"* ]] || fail "git writing $dir: $out"
done
echo "ok: git cannot write the publisher's directories"
# As git-publish writes a receipt.
mark="/var/lib/git-publish/marks/$(printf '%s %s' "$relay" x | sha1sum | cut -d' ' -f1)"
as publisher sh -c 'printf "%s\n" "$2" > "$1.tmp" && mv "$1.tmp" "$1"' _ "$mark" "$head" ||
  fail "the publisher cannot write a receipt"
as git git config --file "$relay/publish-policy" worker.publishRef refs/tags/
worker git -C /home/worker/r push -q origin "$head:refs/tags/v1" || fail "the Bash hook refused a tag on a published commit"
echo "ok: after switch off the Bash server takes a tag the publisher has a receipt for"

echo "all checks passed"
