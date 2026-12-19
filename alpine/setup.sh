#!/bin/sh
set -eu
umask 022
cd "$(dirname "$0")"
SOURCES="$(pwd)/../backend/launcher"
for f in host.py metadata.py known_hosts; do test -f "$SOURCES/$f" || { echo "Missing $SOURCES/$f; copy the matching backend/ beside alpine/."; exit 1; }; done
dir=/etc/valkyrie-host
svc=/etc/init.d/valkyrie-home
archive=/media/usb/valkyrie.apkovl.tar.gz
[ "$(id -u)" = 0 ] && [ -s "$archive" ] || { echo "Use doas on valkyrie with USB mounted"; exit 1; }
if [ "${1:-}" = refresh ]; then
    # Update the trusted launcher code only (checked before the fresh-install guard below:
    # a customised service file or an old /etc/valkyrie-home must not block an update).
    # The deploy key, local.json and the private-dashboard flag stay exactly as they are.
    [ -d "$dir" ] && [ -e "$svc" ] || { echo 'Homepage launcher not installed; run without refresh first.'; exit 1; }
    changed=0
    for f in host.py metadata.py known_hosts; do
        cmp -s "$SOURCES/$f" "$dir/$f" && continue
        cp "$SOURCES/$f" "$dir/$f.new" && mv "$dir/$f.new" "$dir/$f"
        lbu include "$dir/$f"
        changed=1
        echo "Updated $dir/$f"
    done
    if [ "$changed" = 1 ]; then
        lbu commit
        rc-service valkyrie-home restart
        echo 'Launcher restarted. The homepage is back within about 30 seconds.'
    else
        echo 'Launcher files are already up to date.'
    fi
    exit 0
fi
if [ -e /etc/valkyrie-home ] || { [ -e "$svc" ] && ! cmp -s openrc "$svc"; }; then
    echo 'Existing standalone homepage detected. No replacement performed.'; exit 1
fi
if [ ! -e "$svc" ] && netstat -lnt | grep -q ':80[[:space:]]'; then
    echo 'Port 80 busy'; exit 1
fi
if [ ! -d "$dir" ]; then
    apk add python3 py3-django py3-psutil git openssh-client-default openssh-keygen
    if id valhome >/dev/null 2>&1; then echo 'Account valhome exists, inspect first'; exit 1; fi
    adduser -S -D -H -s /sbin/nologin valhome
    mkdir "$dir"
    cp "$SOURCES/host.py" "$SOURCES/known_hosts" "$SOURCES/metadata.py" "$dir/"
    ssh-keygen -q -t ed25519 -N '' -C valkyrie-readonly -f "$dir/deploy_key"
    chmod 600 "$dir/deploy_key"
fi
if [ "${1:-}" != enable ]; then
    echo 'Add just this public key to GitHub Settings > Deploy keys. Keep write access OFF.'
    cat "$dir/deploy_key.pub"
    echo 'Then run this script again with enable. Do not reboot yet.'
    exit 0
fi
export GIT_SSH_COMMAND="ssh -F /dev/null -i $dir/deploy_key -o BatchMode=yes -o IdentitiesOnly=yes -o UserKnownHostsFile=$dir/known_hosts -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519"
git ls-remote --exit-code git@github.com:spandanhldr/valkyrie-homelab.git refs/heads/deploy/homepage || { echo 'Check the deploy key and the first Actions run.'; exit 1; }
cp openrc "$svc"
chmod 755 "$svc"
rc-update add valkyrie-home default
for path in "$dir"/* "$svc" /etc/runlevels/default/valkyrie-home /etc/passwd /etc/group /etc/shadow; do
    lbu include "$path"
done
apk cache sync
lbu commit
sync
saved=$(tar -tzf "$archive")
for path in "$dir"/* "$svc" /etc/runlevels/default/valkyrie-home /etc/passwd; do
    echo "$saved" | grep -Fq "${path#/}" || { echo "Archive missing $path. Check before reboot."; exit 1; }
done
rc-service valkyrie-home start
echo 'Check /var/log/valkyrie-home.log for Saved on USB before reboot.'

