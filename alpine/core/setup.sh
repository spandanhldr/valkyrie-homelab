#!/bin/sh
# Valkyrie core: the Go system agent (root) and the Backend API (FastAPI, valapi).
#
#   Browser -> HTTPS gateway -> Django (pages)          [console, homepage components]
#                            -> FastAPI (valapi) -> Go agent (root) -> Alpine
#
# The agent runs the homepage (Django as valhome), Docker inventory, Compose installs,
# virtual machines, the file manager helper, the terminal and power actions.
# Run by install.sh from its prepared copy, as root over SSH (not the browser terminal).
#
# On servers installed before this layout, the services it replaces are stopped and
# removed from the boot configuration: valkyrie-home, valkyrie-install (9444),
# valkyrie-terminal (9445), valkyrie-vm (9446) and valkyrie-files (9447). Their data
# (VMs, ISOs, Compose projects, homepage releases, app card edits) stays where it is and is
# used by the agent. If the new services fail their health check, the old ones are restarted.
set -eu
umask 022
ROOT=$(cd "$(dirname "$0")" && pwd)
SRC=$(cd "$ROOT/../.." && pwd)
. "$ROOT/../settings.sh"
need_settings host admin
archive=$ARCHIVE
LEGACY='valkyrie-vm valkyrie-files valkyrie-install valkyrie-terminal valkyrie-home'

say()  { printf '%s\n' "$*"; }
warn() { printf '  ! %s\n' "$*" >&2; }
die()  { printf '✗ %s\n' "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die 'Run with doas over SSH.'
[ -f /etc/alpine-release ] || die 'This script is for Alpine Linux.'
[ -s "$archive" ] || die "Boot archive $archive missing."
sh "$ROOT/source-layout.sh" check "$SRC"
id "$ADMIN" >/dev/null 2>&1 || die "Administrator account $ADMIN does not exist."

say '--- Packages (stable Alpine repositories only; nothing installed with pip)'
# Checked against Alpine by the backend workflow (alpine-dependencies job).
# wget and iw are for network reliability: GNU wget tries every address of a host (IPv6,
# then IPv4) and retries brief failures, where BusyBox wget gives up after one address;
# iw turns off Wi-Fi power saving (below).
PACKAGES="python3 py3-fastapi uvicorn py3-psutil py3-aiohttp py3-websockets linux-pam tmux iproute2 cifs-utils samba-client wget iw"
# Disk management (Disks page): partitioning, filesystems, health. Checked by the same job.
DISK_PACKAGES="rsync blkid sfdisk wipefs partx util-linux-misc e2fsprogs e2fsprogs-extra xfsprogs xfsprogs-extra btrfs-progs dosfstools exfatprogs ntfs-3g-progs smartmontools"
apk add $PACKAGES $DISK_PACKAGES
python3 -IB -c 'import fastapi, uvicorn, psutil, aiohttp, websockets'
python3 -IB -c 'import ctypes; ctypes.CDLL("libpam.so.0"); ctypes.CDLL("libpam_misc.so.0")'

say '--- Network: keep Wi-Fi awake'
# A dozing Wi-Fi radio makes the first connection after a quiet moment fail. Applied now
# and at every boot (OpenRC "local"); /etc/local.d is saved by lbu.
install -d -m 0755 /etc/local.d
install -m 0755 "$ROOT/wifi-awake.start" /etc/local.d/valkyrie-wifi-awake.start
rc-update add local default >/dev/null 2>&1 || true
sh /etc/local.d/valkyrie-wifi-awake.start
for dev in /sys/class/net/*; do
    if [ -e "$dev/phy80211" ] || [ -d "$dev/wireless" ]; then
        say "  ${dev##*/}: $(iw dev "${dev##*/}" get power_save 2>/dev/null || echo 'power saving unknown')"
    fi
done

say '--- Accounts'
if ! id valapi >/dev/null 2>&1; then
    getent group valapi >/dev/null 2>&1 || addgroup -S valapi
    adduser -S -D -H -G valapi -s /sbin/nologin valapi
fi
# Dedicated to the Backend API: never root, never in the docker group.
test "$(id -u valapi)" != 0
test "$(id -gn valapi)" = valapi
test "$(id -Gn valapi)" = valapi
getent passwd valapi | grep -Eq ':/sbin/nologin$'
if ! id valhome >/dev/null 2>&1; then
    adduser -S -D -H -s /sbin/nologin valhome   # runs Django (the homepage)
fi
test "$(id -u valhome)" != 0

say '--- Password check helper (PAM, used only by the agent)'
install -d -m 0700 -o root -g root /etc/valkyrie-install
install -m 0600 -o root -g root "$SRC/backend/authentication/auth.py" /etc/valkyrie-install/auth.py
install -d -m 0755 /etc/pam.d   # missing on a fresh Alpine until something else adds a PAM service
printf '%s\n' 'auth required pam_unix.so' 'account required pam_unix.so' > /etc/pam.d/valkyrie-install

say '--- Building the system agent from these sources (no downloads)'
build=$(mktemp -d /tmp/valkyrie-agent-build.XXXXXX)
builddep=0
cleanup() {
    rm -rf "$build"
    if [ "$builddep" = 1 ]; then apk del .valkyrie-agent-build >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
if ! command -v go >/dev/null 2>&1; then
    apk add --virtual .valkyrie-agent-build go
    builddep=1
fi
(
    cd "$SRC/system-agent"
    export CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOFLAGS=-mod=mod GOCACHE="$build/cache" GOPATH="$build/go"
    say '--- Testing the system agent'
    # go test separates its columns with tabs, which do not line up; print an aligned
    # table instead. Failure details are printed unchanged and stop the install.
    rc=0
    go test ./... > "$build/test.log" 2>&1 || rc=$?
    awk -F '\t' '
        { st = $1; gsub(/ /, "", st) }
        (st == "ok" || st == "?" || st == "FAIL") && NF >= 2 {
            name = $2; sub(/^valkyrie\.local\/system-agent\//, "", name)
            if (st == "ok") { mark = "ok  "; info = $3; if ($4 != "") info = info " " $4 }
            else if (st == "?") { mark = "    "; info = "no tests" }
            else { mark = "FAIL"; info = ($3 == "" ? "" : $3) }
            printf "  %s  %-30s %s\n", mark, name, info
            next
        }
        { print "  " $0 }' "$build/test.log"
    [ "$rc" -eq 0 ] || die "The system agent's tests failed (details above); nothing was installed."
    go build -trimpath -ldflags='-s -w' -o "$build/agent" ./cmd/valkyrie-agent
)

say '--- Stopping the services this release replaces (data is kept)'
retired=
for svc in $LEGACY; do
    [ -e "/etc/init.d/$svc" ] || continue
    say "  $svc"
    # valkyrie-vm shuts running VMs down cleanly before it exits.
    rc-service "$svc" stop >/dev/null 2>&1 || true
    retired="$retired $svc"
done
restore_legacy() {
    for svc in $retired; do rc-service "$svc" start >/dev/null 2>&1 || true; done
}

say '--- Installing the agent and the Backend API'
# 0755: the file manager runs this same program as the admin user (files-worker).
install -d -m 0755 -o root -g root /etc/valkyrie-agent
install -m 0755 "$build/agent" /etc/valkyrie-agent/agent.new
mv -f /etc/valkyrie-agent/agent.new /etc/valkyrie-agent/agent
install -d -m 0750 -o root -g valapi /etc/valkyrie-api /etc/valkyrie-api/valkyrie_api
rm -f /etc/valkyrie-api/metrics.py /etc/valkyrie-api/valkyrie_api/*.py
install -m 0640 -o root -g valapi "$SRC/backend/backend.py" /etc/valkyrie-api/backend.py
for f in "$SRC"/backend/valkyrie_api/*.py; do
    install -m 0640 -o root -g valapi "$f" "/etc/valkyrie-api/valkyrie_api/$(basename "$f")"
done
# Optional local overrides of the release config.json (discovery ports, title).
if [ -f /etc/valkyrie-host/local.json ] && [ ! -e /etc/valkyrie-api/local.json ]; then
    install -m 0640 -o root -g valapi /etc/valkyrie-host/local.json /etc/valkyrie-api/local.json
fi
install -m 0755 "$ROOT/agent.openrc" /etc/init.d/valkyrie-agent
# The agent's administrator account comes from OpenRC's settings file for the service.
printf '# Written by alpine/core/setup.sh from %s\nVALKYRIE_ADMIN=%s\n' "$VALKYRIE_CONF" "$ADMIN" > /etc/conf.d/valkyrie-agent
install -m 0755 "$ROOT/api.openrc" /etc/init.d/valkyrie-api
if rc-service valkyrie-api status >/dev/null 2>&1; then rc-service valkyrie-api stop; fi
rc-service valkyrie-agent restart
rc-service valkyrie-api start

say '--- Health check'
healthy() {
    python3 -IB - <<'PY'
import http.client, json, socket
class Unix(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(3)
        self.sock.connect('/run/valkyrie-api/api.sock')
try:
    c = Unix('localhost', timeout=3)
    c.request('GET', '/v1/health')
    r = c.getresponse()
    assert r.status == 200 and json.loads(r.read()).get('ok') is True
except Exception:
    raise SystemExit(1)
PY
}
i=0
until healthy; do
    i=$((i+1))
    if [ "$i" -ge 30 ]; then
        warn 'The Backend API or the agent did not become healthy. Restarting the previous services.'
        rc-service valkyrie-api stop >/dev/null 2>&1 || true
        rc-service valkyrie-agent stop >/dev/null 2>&1 || true
        restore_legacy
        die 'See /var/log/valkyrie-agent.log and /var/log/valkyrie-api.log. Nothing was saved to the boot USB.'
    fi
    sleep 1
done
say '  ✓ Backend API and agent answer'
# The files helper runs as the admin user and must be able to start the agent program.
su -s /bin/sh "$ADMIN" -c 'test -x /etc/valkyrie-agent/agent' || die "$ADMIN cannot run /etc/valkyrie-agent/agent; check its folder permissions."
if [ -s /media/usb/valkyrie-home/current.zip ]; then
    say '  Waiting for the homepage (Django) under the agent…'
    i=0
    until wget -q -O /dev/null http://127.0.0.1/ 2>/dev/null; do
        i=$((i+1))
        if [ "$i" -ge 60 ]; then warn 'Homepage not answering yet; watch: doas tail -f /var/log/valkyrie-home.log'; break; fi
        sleep 2
    done
fi

say '--- Saving to the boot USB'
# Retire the old saved LAN IP. Network consumers discover the live address.
lbu include -r /etc/valkyrie-install/ip >/dev/null 2>&1 || true
rm -f /etc/valkyrie-install/ip
rc-update add valkyrie-agent default
rc-update add valkyrie-api default
for svc in $retired; do
    rc-update del "$svc" default >/dev/null 2>&1 || true
    rm -f "/etc/init.d/$svc"
done
# Remove retired programs; keep data, certificates and local settings.
rm -rf /etc/valkyrie-files /etc/valkyrie-vm /etc/valkyrie-terminal
rm -f /etc/valkyrie-install/server.py /etc/valkyrie-install/index.html /etc/valkyrie-install/power.html \
      /etc/valkyrie-host/host.py /etc/valkyrie-host/metadata.py /etc/valkyrie-host/private-dashboard \
      /etc/valkyrie-api/enabled /etc/valkyrie-agent/power-enabled
for f in /etc/valkyrie-install/server.py /etc/valkyrie-host/host.py /etc/valkyrie-host/metadata.py /etc/valkyrie-host/private-dashboard \
         /etc/valkyrie-api/enabled /etc/valkyrie-agent/power-enabled /etc/valkyrie-api/metrics.py; do
    lbu include -r "$f" >/dev/null 2>&1 || true
done
for f in /etc/valkyrie-agent /etc/valkyrie-api /etc/valkyrie-install/auth.py /etc/pam.d/valkyrie-install \
         /etc/conf.d/valkyrie-agent "$VALKYRIE_CONF" \
         /etc/init.d/valkyrie-agent /etc/init.d/valkyrie-api /etc/runlevels/default/valkyrie-agent \
         /etc/runlevels/default/valkyrie-api /etc/passwd /etc/group /etc/shadow; do
    lbu include "$f"
done
if [ "$builddep" = 1 ]; then apk del .valkyrie-agent-build >/dev/null; builddep=0; fi
apk cache sync || warn 'apk cache sync failed; packages are downloaded again at boot'
lbu commit
sync
saved=$(tar -tzf "$archive")
for f in etc/valkyrie-agent/agent etc/valkyrie-api/backend.py etc/valkyrie-api/valkyrie_api/main.py \
         etc/valkyrie-install/auth.py etc/init.d/valkyrie-agent etc/init.d/valkyrie-api etc/conf.d/valkyrie-agent \
         etc/runlevels/default/valkyrie-agent etc/runlevels/default/valkyrie-api; do
    echo "$saved" | grep -Fxq "$f" || die "Boot archive missing $f. Do not reboot yet; check lbu."
done
for svc in $retired; do
    echo "$saved" | grep -Fxq "etc/runlevels/default/$svc" && die "Boot archive still starts $svc. Check lbu."
done
say '  ✓ Valkyrie core installed and saved'
