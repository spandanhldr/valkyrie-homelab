#!/bin/sh
set -eu
cd "$(dirname "$0")"
SOURCES="$(pwd)/../../backend"
sh ../services/source-layout.sh check "$(pwd)/../.." backend
umask 077
dir=/etc/valkyrie-install
svc=/etc/init.d/valkyrie-install
ip=192.168.1.100
ip -4 addr show | grep -Fq "inet $ip/" || { echo "Check LAN address first"; exit 1; }
docker compose version
docker info >/dev/null
umask 022
apk add openssl linux-pam
id bubun >/dev/null
umask 077
mkdir -p "$dir"
chmod 700 "$dir"
cp "$SOURCES/docker/index.html" "$SOURCES/docker/server.py" "$SOURCES/authentication/auth.py" "$SOURCES/docker/power.html" "$dir/"
chmod 600 "$dir/power.html" "$dir/auth.py" "$dir/index.html" "$dir/server.py"
echo "$ip" > "$dir/ip"
mkdir -p /etc/pam.d
printf '%s\n' 'auth required pam_unix.so' 'account required pam_unix.so' > /etc/pam.d/valkyrie-install
python3 -IB -c 'import ctypes; ctypes.CDLL("libpam.so.0"); ctypes.CDLL("libpam_misc.so.0")'
if [ -f "$dir/token" ]; then
    lbu exclude "$dir/token" || true
    rm -f "$dir/token"
fi
if [ ! -s "$dir/cert.pem" ] || [ ! -s "$dir/key.pem" ]; then
    openssl req -x509 -newkey rsa:3072 -nodes -days 365 -subj '/CN=valkyrie.local' \
      -addext "subjectAltName=DNS:valkyrie.local,IP:$ip" -keyout "$dir/key.pem" -out "$dir/cert.pem" 2>/dev/null
fi
cp openrc "$svc"
chmod 755 "$svc"
umask 022
rc-update add valkyrie-install default
for f in /etc/pam.d/valkyrie-install "$dir"/* "$svc" /etc/runlevels/default/valkyrie-install; do lbu include "$f"; done
apk cache sync
lbu commit
rc-service valkyrie-install restart
sleep 2
rc-service valkyrie-install status
openssl x509 -in "$dir/cert.pem" -noout -fingerprint -sha256
echo "Verify this fingerprint at https://valkyrie.local:9444/ before using your bubun password."

sh portal-setup.sh

