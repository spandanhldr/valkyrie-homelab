#!/bin/sh
# Valkyrie one-line installer for diskless Alpine Linux (run on the server, as root):
#
#   wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
#   curl -fsSL https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
#
# It downloads this repository's source (HTTPS, from GitHub) to /tmp/valkyrie-source and
# starts alpine/install.sh in your terminal, which shows menus, checks the machine and
# asks before changing anything. Read this file first if you like: it is short.
#
# Options go after "sh -s --", for example:  ... | doas sh -s -- --plain
#   VALKYRIE_SOURCE_REPO=owner/name   download another fork (default: the project)
#   VALKYRIE_REF=<branch|tag|commit>  download that version (default: master)
set -eu

REPO=${VALKYRIE_SOURCE_REPO:-spandanhldr/valkyrie-homelab}
REF=${VALKYRIE_REF:-master}
DEST=/tmp/valkyrie-source

die() { printf '\n✗ %s\n' "$*" >&2; exit 1; }
say() { printf '%s\n' "$*"; }

[ "$(id -u)" = 0 ] || die 'Run as root: ... | doas sh   (or: su -c "...")'
[ -f /etc/alpine-release ] || die 'Valkyrie runs on Alpine Linux (diskless, booted from USB).'
printf '%s' "$REPO" | grep -Eqx '[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}' || die "Invalid VALKYRIE_SOURCE_REPO: $REPO"
printf '%s' "$REF" | grep -Eqx '[A-Za-z0-9._/-]{1,100}' && ! printf '%s' "$REF" | grep -q '\.\.' || die "Invalid VALKYRIE_REF: $REF"

url="https://codeload.github.com/$REPO/tar.gz/$REF"
tmp=$(mktemp -d /tmp/valkyrie-get.XXXXXX)
trap 'rm -rf "$tmp"' EXIT INT TERM

say "Downloading Valkyrie ($REPO, $REF)…"
if command -v curl >/dev/null 2>&1; then
    curl -fsSL --proto '=https' --tlsv1.2 -o "$tmp/src.tar.gz" "$url" || die "Download failed: $url"
else
    wget -q -O "$tmp/src.tar.gz" "$url" || die "Download failed: $url (check the network, DNS and the date: date)"
fi
mkdir "$tmp/x"
tar -xzf "$tmp/src.tar.gz" -C "$tmp/x" || die 'The download is not a valid archive.'
top=$(find "$tmp/x" -mindepth 1 -maxdepth 1 -type d | head -n 1)
[ -n "$top" ] && [ -f "$top/alpine/install.sh" ] || die 'The download does not contain alpine/install.sh.'

# Replace an earlier download, but never a folder that is something else.
if [ -e "$DEST" ]; then
    [ -f "$DEST/alpine/install.sh" ] || die "$DEST exists and is not a Valkyrie source folder. Move it away and try again."
    rm -rf "$DEST"
fi
mv "$top" "$DEST"
chmod -R go-w "$DEST"
say "Source ready in $DEST"

rm -rf "$tmp"; trap - EXIT INT TERM
export VALKYRIE_SOURCE_REPO="$REPO"
# The script itself arrived on stdin, so the installer reads the keyboard from the terminal.
if [ -t 0 ]; then
    exec sh "$DEST/alpine/install.sh" "$@"
elif [ -e /dev/tty ] && (: </dev/tty) 2>/dev/null; then
    exec sh "$DEST/alpine/install.sh" "$@" </dev/tty
else
    say 'No terminal: start the installer yourself, or use an answers file:'
    say "  doas sh $DEST/alpine/install.sh --config my.conf --yes"
    exit 0
fi
