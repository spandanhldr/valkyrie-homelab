#!/bin/sh
# Review this trusted host upgrade before running as root from SSH, not the browser terminal.
set -eu
cd "$(dirname "$0")"
sh ../services/source-layout.sh check "$(pwd)/../.." backend
SOURCES="$(pwd)/../../backend/gateway"
for f in portal.py portal-login.html portal-terminal.html portal-bridge.html portal-terminal-shim.js; do test -f "$SOURCES/$f" || { echo "Missing $SOURCES/$f; copy the matching backend/ beside alpine/."; exit 1; }; done
[ "$(id -u)" = 0 ] || { echo 'Run with doas from SSH.'; exit 1; }
archive=/media/usb/valkyrie.apkovl.tar.gz
test -s "$archive"
ip=192.168.1.100
ip -4 addr show | grep -Fq "inet $ip/" || { echo 'Check LAN IP.'; exit 1; }
test -f /etc/valkyrie-host/host.py
test -f /etc/valkyrie-install/auth.py
test -f /etc/pam.d/valkyrie-install
test -s /etc/valkyrie-install/cert.pem
test -s /etc/valkyrie-install/key.pem
rc-service avahi-daemon status
rc-service valkyrie-home status
rc-service valkyrie-install status
apk add nginx py3-aiohttp openssl
python3 -IB -c 'import aiohttp'
dir=/etc/valkyrie-portal
svc=/etc/init.d/valkyrie-portal
umask 077
mkdir -p "$dir"
chown root:root "$dir"
chmod 700 "$dir"
for file in portal.py portal-login.html portal-terminal.html portal-bridge.html portal-terminal-shim.js; do
    cp "$SOURCES/$file" "$dir/$file"
    chown root:root "$dir/$file"
    chmod 600 "$dir/$file"
done
# Reuse the existing certificate valid for the original hostname.
openssl x509 -in /etc/valkyrie-install/cert.pem -noout -checkhost valkyrie.local | grep -q 'does match'
# Patch only the expected trusted files, never replace a customized launcher or deployment key.
# Abort before shutting down the existing web services if the source differs.
python3 -IB - <<'PYCODE'
from pathlib import Path
import os
def patch(path, old, new):
    p=Path(path)
    if p.is_symlink() or p.stat().st_uid != 0:
        raise SystemExit("Unsafe trusted file: "+path)
    s=p.read_text()
    if new in s: return
    if s.count(old)!=1:
        raise SystemExit("Unexpected trusted file; inspect manually: "+path)
    tmp=p.with_suffix(".portal-new")
    fd=os.open(tmp,os.O_CREAT|os.O_EXCL|os.O_WRONLY,p.stat().st_mode & 0o777)
    with os.fdopen(fd,"w") as f:
        f.write(s.replace(old,new))
    os.replace(tmp,p)
patch("/etc/valkyrie-host/host.py",
 "sock.bind(('0.0.0.0',PORT))",
 "sock.bind(('127.0.0.1' if (HERE/'private-dashboard').is_file() else '0.0.0.0',PORT))")
patch("/etc/valkyrie-install/server.py",
 'ancestors = "https://valkyrie-console.local https://valkyrie.local https://192.168.1.100" if embedded',
 'ancestors = "https://valkyrie.local https://192.168.1.100" if embedded')
PYCODE
# Do not leave the old public HTTPS proxy serving private dashboard routes.
if [ -e /etc/init.d/valkyrie-https ]; then rc-service valkyrie-https stop; fi
# Replace the legacy proxy before persisting the private binding. If a later
# step fails, this config fails closed instead of restoring unauthenticated HTTPS.
mkdir -p /etc/valkyrie-https
cp https-nginx.conf /etc/valkyrie-https/nginx.conf
cp https-openrc /etc/init.d/valkyrie-https
chmod 644 /etc/valkyrie-https/nginx.conf
chmod 755 /etc/init.d/valkyrie-https
lbu include /etc/valkyrie-https/nginx.conf
lbu include /etc/init.d/valkyrie-https
touch /etc/valkyrie-host/private-dashboard
rc-service valkyrie-home restart
# Persist the private binding immediately; a failed migration must not expose a public dashboard after reboot.
lbu include /etc/valkyrie-host/host.py
lbu include /etc/valkyrie-host/private-dashboard
lbu commit
# Wait for the launcher to load its cached release; refuse a wildcard listener.
i=0
while [ "$i" -lt 30 ]; do
    netstat -lnt | grep -q '127.0.0.1:80[[:space:]]' && break
    i=$((i+1)); sleep 1
done
netstat -lnt | grep -q '127.0.0.1:80[[:space:]]' || { echo 'Homepage not listening on loopback; inspect its log.'; exit 1; }
if netstat -lnt | grep -Eq '(0\.0\.0\.0|:::|\*):?80[[:space:]]'; then echo 'Unexpected public port 80.'; exit 1; fi
sh terminal-setup.sh
cp portal-openrc "$svc"
chmod 755 "$svc"
rc-update add valkyrie-portal default
rc-service valkyrie-portal restart
sleep 2
rc-service valkyrie-portal status
test -S /run/valkyrie-portal/gateway.sock
rc-service valkyrie-install restart
rc-service valkyrie-install status
sh https-setup.sh
# Remove only the old automatically added alias, if this host received the
# earlier implementation. Do not change the hostname or any other DNS mappings.
if [ -f /etc/avahi/hosts ] && grep -Eq '^192\.168\.1\.100[[:space:]]+valkyrie-console\.local[[:space:]]*$' /etc/avahi/hosts; then
    sed -E -i '/^192\.168\.1\.100[[:space:]]+valkyrie-console\.local[[:space:]]*$/d' /etc/avahi/hosts
    rc-service avahi-daemon restart
    lbu include /etc/avahi/hosts
fi
for f in /etc/valkyrie-install/server.py "$dir/portal.py" "$dir/portal-login.html" "$dir/portal-terminal.html" "$dir/portal-bridge.html" "$dir/portal-terminal-shim.js" "$svc" /etc/runlevels/default/valkyrie-portal; do lbu include "$f"; done
apk cache sync
lbu commit
sync
saved=$(tar -tzf "$archive")
for f in /etc/valkyrie-host/private-dashboard /etc/valkyrie-host/host.py /etc/valkyrie-install/server.py /etc/valkyrie-terminal/connect.sh "$dir/portal.py" "$dir/portal-login.html" "$dir/portal-terminal.html" "$dir/portal-bridge.html" "$dir/portal-terminal-shim.js" "$svc" /etc/init.d/valkyrie-terminal /etc/init.d/valkyrie-https /etc/valkyrie-https/nginx.conf /etc/runlevels/default/valkyrie-portal /etc/runlevels/default/valkyrie-terminal /etc/runlevels/default/valkyrie-https; do
    echo "$saved" | grep -Fxq "${f#/}" || { echo "Boot archive missing $f. Check before reboot."; exit 1; }
done
echo 'Verify the existing installer certificate before entering a password at https://valkyrie.local/:'
openssl x509 -in /etc/valkyrie-install/cert.pem -noout -fingerprint -sha256
echo 'The original homepage and terminal addresses are restored. Sign in with bubun.'

