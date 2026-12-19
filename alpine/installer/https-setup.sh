#!/bin/sh
set -eu
cd "$(dirname "$0")"
[ "$(id -u)" = 0 ] || { echo 'Run with doas.'; exit 1; }
dir=/etc/valkyrie-https
svc=/etc/init.d/valkyrie-https
ip=192.168.1.100
ip -4 addr show | grep -Fq "inet $ip/" || { echo 'Check LAN address first.'; exit 1; }
test -s /etc/valkyrie-install/cert.pem
test -s /etc/valkyrie-install/key.pem
if [ ! -e "$svc" ] && netstat -lnt | grep -q ':443[[:space:]]'; then
    echo 'TCP 443 is in use. No gateway installed; inspect the listening service.'
    exit 1
fi
umask 022
apk add nginx
mkdir -p "$dir" /run/valkyrie-https
chown root:root "$dir" /run/valkyrie-https
chmod 755 "$dir" /run/valkyrie-https
cp https-nginx.conf "$dir/nginx.conf"
chmod 644 "$dir/nginx.conf"
/usr/sbin/nginx -t -c "$dir/nginx.conf"
cp https-openrc "$svc"
chmod 755 "$svc"
rc-service valkyrie-https restart
sleep 2
rc-service valkyrie-https status
rc-update add valkyrie-https default
for f in "$dir/nginx.conf" "$svc" /etc/runlevels/default/valkyrie-https; do lbu include "$f"; done
apk cache sync
lbu commit
echo 'Verify the dashboard certificate at https://valkyrie.local/ (same certificate as port 9444):'
openssl x509 -in /etc/valkyrie-install/cert.pem -noout -fingerprint -sha256
