#!/bin/sh
# Create bridge br0 on a WIRED interface so VMs in "Bridge" mode join the LAN with their own
# router-assigned addresses. Wi-Fi cannot be bridged; use the VM's "Routed LAN IP" mode there.
#
#   doas sh bridge.sh eth0      apply, with automatic rollback after 3 minutes
#   doas sh bridge.sh confirm   keep the new setup (run after reconnecting)
#   doas sh bridge.sh remove    restore the network configuration saved before the bridge
#
# Safer from the server's own keyboard/screen. Over SSH the connection drops for a few seconds;
# the server keeps its MAC address (bridge-hw), so a DHCP reservation keeps its IP.
set -eu
conf=/etc/network/interfaces
backup=/etc/network/interfaces.valkyrie-before-bridge
flag=/run/valkyrie-bridge-confirmed
rollback=/run/valkyrie-bridge-rollback.sh
die() { printf '✗ %s\n' "$*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || die 'Run with doas.'
[ $# -eq 1 ] || die 'Usage: doas sh bridge.sh <ethernet-interface> | confirm | remove'

case "$1" in
confirm)
    [ -f "$rollback" ] || die 'Nothing to confirm.'
    touch "$flag"
    pkill -f "$rollback" 2>/dev/null || true
    rm -f "$rollback"
    lbu include "$conf"
    lbu commit
    echo '✓ Bridge br0 kept and saved to the boot USB. Bridge mode is now available for VMs.'
    exit 0 ;;
remove)
    [ -f "$backup" ] || die "No saved configuration ($backup)."
    cp "$backup" "$conf"
    lbu commit
    echo 'Restoring the previous network configuration (the connection may drop briefly)...'
    rc-service networking restart
    exit 0 ;;
esac

ifc=$1
printf '%s' "$ifc" | grep -Eq '^[a-z0-9]{1,15}$' || die "Invalid interface name: $ifc"
[ -d "/sys/class/net/$ifc" ] || die "No interface $ifc. Wired interfaces: $(ls /sys/class/net | grep -Ev '^(lo|br|docker|veth|vv|wl)' | tr '\n' ' ')"
[ ! -d "/sys/class/net/$ifc/wireless" ] || die "$ifc is Wi-Fi. Access points accept only one device address per client, so it cannot be bridged. Use the VM's 'Routed LAN IP' network mode instead."
[ ! -e /sys/class/net/br0 ] || die 'br0 already exists.'
grep -Eq "^[[:space:]]*iface[[:space:]]+${ifc}[[:space:]]+inet[[:space:]]" "$conf" || die "$conf has no 'iface $ifc inet ...' entry. Configure $ifc with setup-interfaces first."
mac=$(cat "/sys/class/net/$ifc/address")

apk add bridge
cp -p "$conf" "$backup"
# Move the interface's IPv4 settings (dhcp or static lines) to br0 and make it a bridge port.
awk -v ifc="$ifc" -v mac="$mac" '
    $1=="auto" { for (i=2;i<=NF;i++) if ($i==ifc) $i="br0"; print; next }
    $1=="iface" && $2==ifc && $3=="inet" {
        print "iface br0 inet " $4; print "\tbridge-ports " ifc; print "\tbridge-stp off";
        print "\tbridge-fd 0"; print "\tbridge-hw " mac; next }
    { print }' "$backup" > "$conf.new"
echo "--- Planned change to $conf:"
diff "$backup" "$conf.new" || true
mv "$conf.new" "$conf"

cat > "$rollback" <<EOF
#!/bin/sh
sleep 180
if [ ! -f $flag ]; then
    cp $backup $conf
    rc-service networking restart
    logger -t valkyrie 'Bridge not confirmed within 3 minutes: network configuration restored.'
fi
rm -f $rollback
EOF
chmod 700 "$rollback"
rm -f "$flag"
setsid nohup sh "$rollback" >/dev/null 2>&1 &

echo
echo 'Applying. If you are on SSH the session may freeze for a few seconds.'
echo 'Reconnect (same address) and run within 3 minutes:   doas sh bridge.sh confirm'
echo 'Without confirmation the previous network setup is restored automatically.'
rc-service networking restart
