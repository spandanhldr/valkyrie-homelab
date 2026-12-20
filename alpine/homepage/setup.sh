#!/bin/sh
# Valkyrie homepage: tells the system agent where dashboard releases come from.
# The agent (component "core") downloads each release from the deploy/homepage branch,
# runs Django as the unprivileged 'valhome' user on 127.0.0.1:80, keeps the last two
# releases on the boot USB and rolls back a release that fails its health check.
#
#   sh setup.sh public   public repository: anonymous HTTPS, no key
#   sh setup.sh          private fork: create the read-only deploy key (once) and print it
#   sh setup.sh enable   private fork: check GitHub accepts the key, save it to the boot USB
#
# Run by install.sh from its prepared copy, as root over SSH.
set -eu
umask 077
cd "$(dirname "$0")"
dir=/etc/valkyrie-host
. ../settings.sh
need_settings host repo
archive=$ARCHIVE
repo=$REPO
die() { printf '✗ %s\n' "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] && [ -s "$archive" ] || die 'Run with doas on the server, with the boot USB mounted.'
[ -x /etc/valkyrie-agent/agent ] && [ -e /etc/runlevels/default/valkyrie-agent ] || die 'Install the core component first.'
id valhome >/dev/null 2>&1 || die 'Account valhome missing; install the core component first.'

(umask 022; apk add py3-django git openssh-client-default openssh-keygen)
python3 -IB -c 'import django'
mkdir -p "$dir"
chmod 700 "$dir"

save() { # lbu include + commit, then check the boot archive holds every file given
    for f in "$@"; do lbu include "$f"; done
    (umask 022; apk cache sync) || echo '  ! apk cache sync failed' >&2
    lbu commit
    sync
    saved=$(tar -tzf "$archive")
    for f in "$@"; do
        echo "$saved" | grep -Fxq "${f#/}" || die "Boot archive missing $f. Check lbu before reboot."
    done
}

if [ "${1:-}" = public ]; then
    # Updates come from the public project over HTTPS. Anyone who can push to that
    # repository's deploy/homepage branch decides what the dashboard pages run (as the
    # unprivileged valhome account): only use repositories you trust.
    git ls-remote --exit-code "https://github.com/$repo.git" refs/heads/deploy/homepage >/dev/null \
        || die "https://github.com/$repo has no public deploy/homepage branch (is the repository public, and has its Homepage workflow run?)."
    if [ -e "$dir/deploy_key" ]; then
        echo '  A deploy key exists, so the private-fork setup stays in use. Remove /etc/valkyrie-host/deploy_key* to switch.'
    fi
    : > "$dir/public-source"
    chmod 644 "$dir/public-source"
    save "$dir/public-source"
    echo "Public updates from https://github.com/$repo enabled. The system agent picks them up within 10 seconds (log: /var/log/valkyrie-home.log)."
    exit 0
fi
install -m 0600 known_hosts "$dir/known_hosts"
if [ ! -s "$dir/deploy_key" ]; then
    ssh-keygen -q -t ed25519 -N '' -C "$(hostname)-readonly" -f "$dir/deploy_key"
fi
chmod 600 "$dir/deploy_key"

if [ "${1:-}" != enable ]; then
    echo 'Add just this public key to GitHub: Settings > Deploy keys > Add deploy key. Keep write access OFF.'
    cat "$dir/deploy_key.pub"
    exit 0
fi
export GIT_SSH_COMMAND="ssh -F /dev/null -i $dir/deploy_key -o BatchMode=yes -o IdentitiesOnly=yes -o UserKnownHostsFile=$dir/known_hosts -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519 -o ConnectTimeout=10"
git ls-remote --exit-code "git@github.com:$repo.git" refs/heads/deploy/homepage >/dev/null \
    || die 'GitHub refuses the key, or deploy/homepage does not exist yet (run the Homepage workflow once).'
rm -f "$dir/public-source"
save "$dir/deploy_key" "$dir/deploy_key.pub" "$dir/known_hosts"
echo 'Deploy key saved. The system agent picks it up within 10 seconds (log: /var/log/valkyrie-home.log).'
