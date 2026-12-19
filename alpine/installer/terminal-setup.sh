#!/bin/sh
set -eu
cd "$(dirname "$0")"
SOURCES="$(pwd)/../../backend/terminal"
test -f "$SOURCES/terminal-connect.sh" || { echo "Missing backend/terminal source."; exit 1; }
[ "$(id -u)" = 0 ] || exit 1
dir=/etc/valkyrie-terminal
svc=/etc/init.d/valkyrie-terminal
id bubun >/dev/null
test -d /home/bubun
apk add ttyd tmux
ttyd --help 2>&1 | grep -qi 'UNIX domain socket' || { echo "This ttyd build does not support UNIX sockets."; exit 1; }
if [ -e "$svc" ]; then rc-service valkyrie-terminal stop || true; fi
mkdir -p "$dir"
chown "root:$(id -gn bubun)" "$dir"
chmod 750 "$dir"
# Do not expose any previously generated TLS private key.
if [ -f "$dir/key.pem" ]; then chown root:root "$dir/key.pem"; chmod 600 "$dir/key.pem"; fi
cp "$SOURCES/terminal-connect.sh" "$dir/connect.sh"
chown "root:$(id -gn bubun)" "$dir/connect.sh"
chmod 750 "$dir/connect.sh"
cp terminal-openrc "$svc"
chmod 755 "$svc"
rc-update add valkyrie-terminal default
rc-service valkyrie-terminal start
sleep 2
rc-service valkyrie-terminal status
test -S /run/valkyrie-terminal/ttyd.sock
for f in "$dir/connect.sh" "$svc" /etc/runlevels/default/valkyrie-terminal; do lbu include "$f"; done

