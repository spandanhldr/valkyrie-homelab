#!/bin/sh
# Valkyrie file sharing: Samba (SMB) for Windows, macOS, Linux, Android and iOS clients.
# Installs the packages and prepares the system; the shares themselves and their users
# are created on the dashboard's Shares page (the system agent writes smb.conf). Samba
# runs only while at least one share exists, on port 445 for the server's LAN only.
#
# Run by install.sh (component "shares") from its prepared copy, as root over SSH.
set -eu
umask 022
cd "$(dirname "$0")"
. ../settings.sh
need_settings host
archive=$ARCHIVE
say() { printf '%s\n' "$*"; }
die() { printf '✗ %s\n' "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] && [ -s "$archive" ] || die 'Run with doas on the server, with the boot USB mounted.'
[ -x /etc/valkyrie-agent/agent ] || die 'Install the core component first.'

apk add samba samba-common-tools
for c in smbd smbpasswd testparm smbstatus smbcontrol; do
    command -v "$c" >/dev/null || die "Samba command $c is missing after installing the packages."
done

# Share users are recognised by this group (no shell, no home, no Linux password).
getent group valshare >/dev/null 2>&1 || addgroup -S valshare

# SMB over port 445 only: no NetBIOS name service (nmbd).
printf '%s\n' '# Written by alpine/shares/setup.sh: SMB on port 445 only (no NetBIOS).' 'daemon_list="smbd"' > /etc/conf.d/samba

install -d -m 0755 /etc/valkyrie-shares /var/log/samba
install -d -m 0700 /var/lib/samba/private

# macOS and Linux file browsers find the server through Avahi (installed by "base").
if [ -d /etc/avahi/services ]; then
    cat > /etc/avahi/services/valkyrie-smb.service <<'EOF'
<?xml version="1.0" standalone='no'?>
<!DOCTYPE service-group SYSTEM "avahi-service.dtd">
<service-group>
  <name replace-wildcards="yes">%h</name>
  <service>
    <type>_smb._tcp</type>
    <port>445</port>
  </service>
</service-group>
EOF
    rc-service avahi-daemon reload >/dev/null 2>&1 || true
fi

# Shares that already exist (when updating) keep running.
if [ -s /etc/valkyrie-shares/shares.json ] && grep -q '"name"' /etc/valkyrie-shares/shares.json; then
    rc-update add samba default
    rc-service samba restart
    say '  ✓ Existing shares running again'
fi

say '--- Saving to the boot USB'
# Samba's user database (share user passwords, as hashes) lives outside /etc.
lbu include /var/lib/samba/private
(umask 022; apk cache sync) || say '  ! apk cache sync failed; packages are downloaded again at boot'
lbu commit
sync
saved=$(tar -tzf "$archive")
for f in etc/conf.d/samba etc/group; do
    echo "$saved" | grep -Fxq "$f" || die "Boot archive missing /$f. Check lbu before reboot."
done
say "  ✓ File sharing ready. Create shares and share users on the dashboard: https://$FQDN/#shares"
