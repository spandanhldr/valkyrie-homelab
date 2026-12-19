#!/bin/sh
# Trusted host install/upgrade. Always run from a reviewed source checkout over SSH.
set -eu
umask 077
ROOT=$(cd "$(dirname "$0")" && pwd)
SOURCE_ROOT=$(cd "$ROOT/../.." && pwd)
BACKEND="$SOURCE_ROOT/backend"
AGENT="$SOURCE_ROOT/system-agent"
[ "$(id -u)" = 0 ] || { echo 'Run with doas over SSH.'; exit 1; }
test -f /etc/alpine-release
test -f /etc/valkyrie-install/auth.py
test -f /etc/pam.d/valkyrie-install
test -f /etc/valkyrie-portal/portal.py
test -f /etc/init.d/valkyrie-portal
archive=/media/usb/$(hostname).apkovl.tar.gz
test -s "$archive"
sh "$ROOT/source-layout.sh" check "$SOURCE_ROOT"
# Check packages before touching the existing console. No edge repository or pip root install.
apk add py3-fastapi py3-uvicorn py3-psutil
python3 -IB -c 'import fastapi, uvicorn, psutil'
if ! id valapi >/dev/null 2>&1; then
    getent group valapi >/dev/null 2>&1 || addgroup -S valapi
    adduser -S -D -H -G valapi -s /sbin/nologin valapi
fi
# This account is dedicated to the API. Refuse an unsafe pre-existing identity.
test "$(id -u valapi)" != 0
test "$(id -gn valapi)" = valapi
test "$(id -Gn valapi)" = valapi
getent passwd valapi | grep -Eq ':/sbin/nologin$'
build=$(mktemp -d /tmp/valkyrie-agent-build.XXXXXX)
builddep=0
cleanup() {
    rm -rf "$build"
    if [ "$builddep" = 1 ]; then apk del .valkyrie-agent-build >/dev/null || true; fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
if ! command -v go >/dev/null 2>&1; then
    apk add --virtual .valkyrie-agent-build go
    builddep=1
fi
# No remote modules or automatic toolchain downloads.
(
    cd "$AGENT"
    export CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOCACHE="$build/cache"
    go test ./...
    go build -trimpath -ldflags='-s -w' -o "$build/agent" ./cmd/valkyrie-agent
)
# Avoid touching the existing portal until new services pass their health check.
# For upgrades the enabled marker remains; login fails closed during the brief restart.
install -d -m 0750 -o root -g valapi /etc/valkyrie-api
install -d -m 0700 -o root -g root /etc/valkyrie-agent
install -m 0755 "$build/agent" /etc/valkyrie-agent/agent.new
mv -f /etc/valkyrie-agent/agent.new /etc/valkyrie-agent/agent
for f in backend.py metrics.py; do
    install -m 0640 -o root -g valapi "$BACKEND/$f" "/etc/valkyrie-api/$f"
done
install -m 0755 "$ROOT/system-agent.openrc" /etc/init.d/valkyrie-agent
install -m 0755 "$ROOT/backend.openrc" /etc/init.d/valkyrie-api
# Stop dependent API first; no other service or storage is changed.
if rc-service valkyrie-api status >/dev/null 2>&1; then rc-service valkyrie-api stop; fi
rc-service valkyrie-agent restart
rc-service valkyrie-api start
# Wait for the private API to reach the agent. No real password is sent.
i=0
until python3 -IB - <<'PY'
import socket, json, http.client
class UnixHTTP(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX,socket.SOCK_STREAM)
        self.sock.settimeout(2)
        self.sock.connect(self.socket_path)
try:
    for path, endpoint in [('/run/valkyrie-api/api.sock','/v1/health'), ('/run/valkyrie-agent/agent.sock','/internal/power/health')]:
        c = UnixHTTP('localhost',timeout=2)
        c.socket_path = path
        c.request('GET',endpoint)
        r = c.getresponse()
        assert r.status == 200 and json.loads(r.read()).get('ok') is True
        c.close()
except Exception:
    raise SystemExit(1)
PY
do
    i=$((i+1)); [ "$i" -lt 20 ] || { echo 'API health check failed; see /var/log/valkyrie-api.log and /var/log/valkyrie-agent.log.'; exit 1; }
    sleep 1
done
# Keep the existing TLS, sessions, WebSocket, installer and file/VM routes.
# Save the old gateway so the operator can recover via SSH if needed.
install -m 0600 /etc/valkyrie-portal/portal.py "$build/portal.previous.py"
install -m 0755 /etc/init.d/valkyrie-portal "$build/portal.previous.rc"
install -m 0600 "$BACKEND/gateway/portal.py" /etc/valkyrie-portal/portal.py
install -m 0755 "$ROOT/../installer/portal-openrc" /etc/init.d/valkyrie-portal
touch /etc/valkyrie-api/enabled
if ! rc-service valkyrie-portal restart || ! rc-service valkyrie-portal status; then
    rm -f /etc/valkyrie-api/enabled
    cp "$build/portal.previous.py" /etc/valkyrie-portal/portal.py
    cp "$build/portal.previous.rc" /etc/init.d/valkyrie-portal
    rc-service valkyrie-portal restart
    echo 'Gateway upgrade failed; previous gateway restored.'; exit 1
fi
touch /etc/valkyrie-agent/power-enabled
chmod 0600 /etc/valkyrie-agent/power-enabled
rc-update add valkyrie-agent default
rc-update add valkyrie-api default
# The executable is required at every diskless boot. Compiler and build cache are not.
if [ "$builddep" = 1 ]; then apk del .valkyrie-agent-build; builddep=0; fi
for f in /etc/valkyrie-agent/power-enabled /etc/valkyrie-agent/agent /etc/valkyrie-api/backend.py /etc/valkyrie-api/metrics.py /etc/valkyrie-api/enabled /etc/init.d/valkyrie-agent /etc/init.d/valkyrie-api /etc/runlevels/default/valkyrie-agent /etc/runlevels/default/valkyrie-api /etc/valkyrie-portal/portal.py /etc/init.d/valkyrie-portal; do
    lbu include "$f"
done
apk cache sync
lbu commit
saved=$(tar -tzf "$archive")
for f in etc/valkyrie-agent/power-enabled etc/valkyrie-agent/agent etc/valkyrie-api/backend.py etc/valkyrie-api/metrics.py etc/valkyrie-api/enabled etc/init.d/valkyrie-agent etc/init.d/valkyrie-api etc/runlevels/default/valkyrie-agent etc/runlevels/default/valkyrie-api; do
    echo "$saved" | grep -Fxq "$f" || { echo "Boot archive missing $f. Do not reboot yet."; exit 1; }
done
echo "Backend API and System Agent ready. Sign in again at https://$(hostname).local/."

