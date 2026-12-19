#!/bin/sh
# Called only by portal-setup.sh after the private backend is running.
set -eu
cd "$(dirname "$0")"
[ "$(id -u)" = 0 ] || exit 1
test -S /run/valkyrie-portal/gateway.sock
test -S /run/valkyrie-terminal/ttyd.sock
test -f /etc/valkyrie-host/private-dashboard
dir=/etc/valkyrie-https
svc=/etc/init.d/valkyrie-https
mkdir -p "$dir" /run/valkyrie-https
chown root:root "$dir" /run/valkyrie-https
chmod 755 "$dir" /run/valkyrie-https
cp https-nginx.conf "$dir/nginx.conf"
chmod 644 "$dir/nginx.conf"
/usr/sbin/nginx -t -c "$dir/nginx.conf"
cp https-openrc "$svc"
chmod 755 "$svc"
rc-update add valkyrie-https default
rc-service valkyrie-https restart
sleep 2
rc-service valkyrie-https status
for f in "$dir/nginx.conf" "$svc" /etc/runlevels/default/valkyrie-https; do lbu include "$f"; done
