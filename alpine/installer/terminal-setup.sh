#!/bin/sh
set -eu
cd "$(dirname "$0")"
[ "$(id -u)" = 0 ] || { echo 'Run with doas.'; exit 1; }
dir=/etc/valkyrie-terminal
svc=/etc/init.d/valkyrie-terminal
ip=192.168.1.100
ip -4 addr show | grep -Fq "inet $ip/" || { echo "Check LAN address first"; exit 1; }
id bubun >/dev/null
rc-service sshd status
test -s /etc/ssh/ssh_host_ed25519_key.pub
umask 022
apk add ttyd tmux openssl openssh-client-default
test -x /usr/bin/tmux
if ! id valterm >/dev/null 2>&1; then
    addgroup -S valterm
    adduser -S -D -H -G valterm -s /sbin/nologin valterm
fi
[ "$(id -gn valterm)" = valterm ] && [ "$(id -Gn valterm)" = valterm ] || { echo 'Unexpected terminal account groups. Check valterm.'; exit 1; }
umask 077
mkdir -p "$dir"
chown root:valterm "$dir"
chmod 750 "$dir"
echo "$ip" > "$dir/ip"
awk '$1=="ssh-ed25519" {print "127.0.0.1 " $1 " " $2}' /etc/ssh/ssh_host_ed25519_key.pub > "$dir/known_hosts"
test -s "$dir/known_hosts"
if [ ! -s "$dir/cert.pem" ] || [ ! -s "$dir/key.pem" ]; then
    openssl req -x509 -newkey rsa:3072 -nodes -days 365 -subj '/CN=valkyrie.local' \
      -addext "subjectAltName=DNS:valkyrie.local,IP:$ip" -keyout "$dir/key.pem" -out "$dir/cert.pem" 2>/dev/null
fi
cp terminal-connect.sh "$dir/connect.sh"
chown root:valterm "$dir"/*
chmod 640 "$dir/key.pem" "$dir/cert.pem" "$dir/ip" "$dir/known_hosts"
chmod 750 "$dir/connect.sh"
cp terminal-openrc "$svc"
chmod 755 "$svc"
umask 022
rc-update add valkyrie-terminal default
for f in "$dir"/* "$svc" /etc/runlevels/default/valkyrie-terminal /etc/passwd /etc/group /etc/shadow; do lbu include "$f"; done
apk cache sync
lbu commit
rc-service valkyrie-terminal restart
sleep 2
rc-service valkyrie-terminal status
echo 'Verify the separate terminal certificate before entering your SSH password:'
openssl x509 -in "$dir/cert.pem" -noout -fingerprint -sha256
