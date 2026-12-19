#!/bin/sh
# Install the Valkyrie file manager (port 9447). Run by install.sh (component "files") from its
# prepared copy, as root over SSH. Requires the secure console (component "console").
set -eu
cd "$(dirname "$0")"
SOURCES="$(pwd)/../../backend/files"
for f in fmd.py index.html shell.html; do test -f "$SOURCES/$f" || { echo "Missing $SOURCES/$f; copy the matching backend/ beside alpine/."; exit 1; }; done
umask 022
dir=/etc/valkyrie-files
svc=/etc/init.d/valkyrie-files
archive=/media/usb/valkyrie.apkovl.tar.gz
die() { printf '✗ %s\n' "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || die 'Run with doas.'
[ -s "$archive" ] || die "Boot archive $archive missing."
for f in /etc/valkyrie-install/cert.pem /etc/valkyrie-install/key.pem /etc/valkyrie-install/ip /etc/valkyrie-install/auth.py; do
    [ -s "$f" ] || die "Secure console not installed ($f missing). Install the console component first."
done
id bubun >/dev/null 2>&1 || die 'Admin user bubun not found.'
apk add python3
if [ -e "$svc" ]; then rc-service valkyrie-files stop || true; fi
mkdir -p "$dir"
chmod 700 "$dir"
for f in fmd.py index.html shell.html; do
    cp "$SOURCES/$f" "$dir/$f"
    chmod 600 "$dir/$f"
done
cp openrc "$svc"
chmod 755 "$svc"
rc-update add valkyrie-files default
rc-service valkyrie-files start
sleep 2
rc-service valkyrie-files status
for path in "$dir/fmd.py" "$dir/index.html" "$dir/shell.html" "$svc" /etc/runlevels/default/valkyrie-files; do lbu include "$path"; done
lbu commit
sync
saved=$(tar -tzf "$archive")
for path in "$dir/fmd.py" "$dir/index.html" "$dir/shell.html" "$svc" /etc/runlevels/default/valkyrie-files; do
    echo "$saved" | grep -Fq "${path#/}" || die "Boot archive missing $path. Check lbu before reboot."
done
echo "  ✓ File manager running: https://valkyrie.local:9447/ (also in the dashboard sidebar)"

