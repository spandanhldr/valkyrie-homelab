#!/bin/sh
# Valkyrie console: HTTPS on port 443 (nginx) and the session gateway (sign-in, then the
# dashboard). Port 80 only redirects to HTTPS. No other LAN ports.
# Needs the core component (the gateway checks passwords through the Backend API).
# Run by install.sh from its prepared copy, as root over SSH.
set -eu
cd "$(dirname "$0")"
SRC=$(cd ../.. && pwd)
. ../settings.sh
need_settings host ip
ip=$IP
archive=$ARCHIVE
die() { printf '✗ %s\n' "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] && [ -s "$archive" ] || die 'Run with doas on the server, with the boot USB mounted.'
ip -4 addr show | grep -Fq "inet $ip/" || die "No interface has $ip."
for f in portal.py portal-login.html; do [ -f "$SRC/backend/gateway/$f" ] || die "Missing backend/gateway/$f."; done
[ -e /etc/runlevels/default/valkyrie-api ] || die 'Install the core component first.'
umask 022
apk add nginx py3-aiohttp openssl
python3 -IB -c 'import aiohttp'

say() { printf '%s\n' "$*"; }
say '--- Certificate (kept if it already exists)'
cert=/etc/valkyrie-install/cert.pem
key=/etc/valkyrie-install/key.pem
install -d -m 0700 /etc/valkyrie-install
if [ ! -s "$cert" ] || [ ! -s "$key" ]; then
    (umask 077; openssl req -x509 -newkey rsa:3072 -nodes -days 3650 -subj "/CN=$FQDN" \
        -addext "subjectAltName=DNS:$FQDN,IP:$ip" -keyout "$key" -out "$cert" 2>/dev/null)
fi
chmod 600 "$key"
chmod 644 "$cert"
openssl x509 -in "$cert" -noout -checkhost "$FQDN" | grep -q 'does match' \
    || die "$cert is not valid for $FQDN. Move it aside to create a new one."

say '--- Session gateway'
dir=/etc/valkyrie-portal
install -d -m 0700 -o root -g root "$dir"
rm -f "$dir/portal-terminal.html" "$dir/portal-bridge.html" "$dir/portal-terminal-shim.js"
for f in portal.py portal-login.html; do install -m 0600 "$SRC/backend/gateway/$f" "$dir/$f"; done
install -m 0755 portal-openrc /etc/init.d/valkyrie-portal
rc-update add valkyrie-portal default
# nginx (valkyrie-https) needs the gateway: OpenRC would restart it by itself when the gateway
# restarts, racing the restart below. Stop it first and start it once at the end.
if rc-service valkyrie-https status >/dev/null 2>&1; then rc-service valkyrie-https stop; fi
rc-service valkyrie-portal restart
i=0
until [ -S /run/valkyrie-portal/gateway.sock ]; do
    i=$((i+1)); [ "$i" -lt 20 ] || die 'Gateway did not start; see /var/log/valkyrie-portal.log.'
    sleep 1
done

say '--- HTTPS (nginx)'
install -d -m 0755 /etc/valkyrie-https
# Only devices on the server's own LAN subnet may open the console.
cidr=$(ip -o -4 addr show | awk -v ip="$ip" '{split($4, a, "/"); if (a[1] == ip) {print $4; exit}}')
lan=$(ipcalc -n -p "$cidr" | awk -F= '$1=="NETWORK"{n=$2} $1=="PREFIX"{p=$2} END{if (n != "" && p != "") print n "/" p}')
printf '%s' "$lan" | grep -Eq '^[0-9.]+/[0-9]+$' || die "Could not work out the LAN subnet of $ip."
# https-nginx.conf is a template: @IP@, @FQDN@ and @LAN@ are this server's values
# (checked above, so they contain only address and hostname characters).
sed -e "s#@LAN@#$lan#g" -e "s#@IP@#$ip#g" -e "s#@FQDN@#$FQDN#g" https-nginx.conf > /etc/valkyrie-https/nginx.conf.new
grep -Fq "allow $lan;" /etc/valkyrie-https/nginx.conf.new || die 'Could not set the allowed LAN subnet.'
! grep -q '@[A-Z]*@' /etc/valkyrie-https/nginx.conf.new || die 'nginx template has an unfilled value.'
chmod 644 /etc/valkyrie-https/nginx.conf.new
mv -f /etc/valkyrie-https/nginx.conf.new /etc/valkyrie-https/nginx.conf
echo "  Console open to $lan only"
install -m 0755 https-openrc /etc/init.d/valkyrie-https
install -d -m 0755 /run/valkyrie-https
/usr/sbin/nginx -t -c /etc/valkyrie-https/nginx.conf
rc-update add valkyrie-https default
if rc-service valkyrie-https status >/dev/null 2>&1; then
    rc-service valkyrie-https restart
else
    rc-service valkyrie-https start
fi
i=0
until rc-service valkyrie-https status >/dev/null 2>&1; do
    i=$((i+1)); [ "$i" -lt 15 ] || die 'nginx did not start; see /var/log/valkyrie-https.log.'
    sleep 1
done
say '  ✓ HTTPS running'
if netstat -lnt | grep -Eq '[:.](9444|9445|9446|9447)[[:space:]]'; then
    say '  ! A retired Valkyrie port (9444-9447) is still listening. Run the core component to retire old services.'
fi

for f in "$dir/portal.py" "$dir/portal-login.html" /etc/init.d/valkyrie-portal /etc/runlevels/default/valkyrie-portal \
         /etc/valkyrie-https/nginx.conf /etc/init.d/valkyrie-https /etc/runlevels/default/valkyrie-https "$cert" "$key"; do
    lbu include "$f"
done
for f in "$dir/portal-terminal.html" "$dir/portal-bridge.html" "$dir/portal-terminal-shim.js"; do
    lbu include -r "$f" >/dev/null 2>&1 || true
done
apk cache sync || say '  ! apk cache sync failed'
lbu commit
sync
saved=$(tar -tzf "$archive")
for f in etc/valkyrie-portal/portal.py etc/valkyrie-https/nginx.conf etc/runlevels/default/valkyrie-portal \
         etc/runlevels/default/valkyrie-https etc/valkyrie-install/key.pem; do
    echo "$saved" | grep -Fxq "$f" || die "Boot archive missing /$f. Check lbu before reboot."
done
say "Check this fingerprint in the browser before signing in at https://$FQDN/:"
openssl x509 -in "$cert" -noout -fingerprint -sha256
