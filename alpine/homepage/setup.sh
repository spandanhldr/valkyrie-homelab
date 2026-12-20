#!/bin/sh
# Valkyrie homepage: installs the dashboard pages (Django) from this source folder.
#
# It packs ../../homepage into a release zip and leaves it for the system agent (component
# "core") as /media/usb/valkyrie-home/incoming.zip. The agent starts it as the
# unprivileged 'valhome' user on 127.0.0.1:80 and checks its health. A healthy release
# becomes current.zip (the one before it is kept as previous.zip); an unhealthy one is
# rejected and the running release stays. Nothing is downloaded.
#
# Run by install.sh from its prepared copy, as root over SSH. To update the dashboard,
# get newer sources (get.sh) and run the installer again, ticking homepage.
set -eu
umask 022
cd "$(dirname "$0")"
SRC=$(cd ../.. && pwd)
. ../settings.sh
need_settings host
archive=$ARCHIVE
releases=/media/usb/valkyrie-home
say() { printf '%s\n' "$*"; }
die() { printf '✗ %s\n' "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] && [ -s "$archive" ] || die 'Run with doas on the server, with the boot USB mounted.'
[ -x /etc/valkyrie-agent/agent ] && [ -e /etc/runlevels/default/valkyrie-agent ] || die 'Install the core component first.'
id valhome >/dev/null 2>&1 || die 'Account valhome missing; install the core component first.'
[ -f "$SRC/homepage/main.py" ] && [ -f "$SRC/homepage/templates/index.html" ] \
    || die "Missing $SRC/homepage. Copy the homepage/ folder next to alpine/ (get.sh does this)."

apk add py3-django
python3 -IB -c 'import django'

# Versions before local installs updated the dashboard from GitHub. Remove what they left:
# the read-only deploy key, GitHub's pinned host key and the update markers.
removed=
for f in deploy_key deploy_key.pub known_hosts public-source paused; do
    if [ -e "/etc/valkyrie-host/$f" ]; then
        lbu include -r "/etc/valkyrie-host/$f" >/dev/null 2>&1 || true
        rm -f "/etc/valkyrie-host/$f"
        removed="$removed $f"
    fi
done
[ -z "$removed" ] || say "  Removed the old GitHub update files from /etc/valkyrie-host:$removed"

# The release: every file of homepage/ except tests and caches, at the zip's top level.
# Its name (the zip comment) is a fingerprint of the contents.
tmp=$(mktemp -d /tmp/valkyrie-homepage.XXXXXX)
trap 'rm -rf "$tmp"' EXIT INT TERM
rev=$(python3 -I - "$SRC/homepage" "$tmp/release.zip" <<'PY'
import hashlib, os, sys, zipfile
src, out = sys.argv[1], sys.argv[2]
files = []
for root, dirs, names in os.walk(src):
    dirs[:] = sorted(d for d in dirs if d not in ("__pycache__", ".venv", "node_modules"))
    for n in sorted(names):
        rel = os.path.relpath(os.path.join(root, n), src)
        if n.startswith("test_") or n.endswith((".pyc", ".pyo")) or os.path.islink(os.path.join(root, n)):
            continue
        files.append(rel)
digest = hashlib.sha256()
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as z:
    for rel in files:
        data = open(os.path.join(src, rel), "rb").read()
        digest.update(rel.encode() + b"\0" + hashlib.sha256(data).digest())
        z.writestr(zipfile.ZipInfo(rel, (2020, 1, 1, 0, 0, 0)), data, zipfile.ZIP_DEFLATED)
    rev = digest.hexdigest()[:40]
    z.comment = rev.encode()
print(rev)
PY
)
printf '%s' "$rev" | grep -Eqx '[0-9a-f]{40}' || die 'Could not build the release.'
say "  Release ${rev%"${rev#????????}"} built from $SRC/homepage"

current_rev() { python3 -I -c 'import sys,zipfile; print(zipfile.ZipFile(sys.argv[1]).comment.decode())' "$releases/current.zip" 2>/dev/null || true; }
healthy() { wget -q -O /dev/null http://127.0.0.1/ 2>/dev/null; }
if [ "$(current_rev)" = "$rev" ] && healthy; then
    say '  ✓ The dashboard already runs this release'
else
    [ -d "$releases" ] || install -d -m 0700 "$releases"
    rm -f "$releases/rejected"
    cp "$tmp/release.zip" "$releases/incoming.zip.partial"
    mv -f "$releases/incoming.zip.partial" "$releases/incoming.zip"
    say '  Waiting for the system agent to check and start it (up to 2 minutes)…'
    i=0
    while :; do
        if [ "$(current_rev)" = "$rev" ] && [ ! -e "$releases/incoming.zip" ] && healthy; then
            say '  ✓ Dashboard pages running'
            break
        fi
        if [ -f "$releases/rejected" ] && grep -qx "$rev" "$releases/rejected"; then
            die 'The new dashboard failed its health check, so the previous one keeps running. See: doas tail -n 40 /var/log/valkyrie-home.log'
        fi
        i=$((i+1))
        [ "$i" -lt 60 ] || die 'The system agent did not start the dashboard in time. Check: doas rc-service valkyrie-agent status; doas tail -n 40 /var/log/valkyrie-home.log'
        sleep 2
    done
fi
sync
if [ -n "$removed" ]; then
    lbu commit
    saved=$(tar -tzf "$archive")
    for f in $removed; do
        ! echo "$saved" | grep -Fxq "etc/valkyrie-host/$f" || die "Boot archive still holds /etc/valkyrie-host/$f. Check lbu."
    done
fi
say "  Releases on the boot USB: $releases (current.zip, previous.zip)"
