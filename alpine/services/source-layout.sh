#!/bin/sh
# Validate/stage only trusted project source. No changes to the host or root required.
set -eu
mode=${1:-}
src=${2:-}
case "$mode" in
    check) kind=${3:-api} ;;
    stage) kind=${4:-api} ;;
    *) echo 'Usage: source-layout.sh check SOURCE_ROOT [backend|api] | stage SOURCE_ROOT STAGE_ROOT [backend|api]' >&2; exit 2 ;;
esac
[ -n "$src" ] || exit 2
case "$kind" in backend|api) ;; *) echo 'Invalid source scope.' >&2; exit 2 ;; esac
sources='backend/launcher/host.py backend/launcher/metadata.py backend/launcher/known_hosts
backend/authentication/auth.py
backend/docker/server.py backend/docker/index.html backend/docker/power.html
backend/gateway/portal.py backend/gateway/portal-login.html backend/gateway/portal-terminal.html backend/gateway/portal-bridge.html backend/gateway/portal-terminal-shim.js
backend/terminal/terminal-connect.sh
backend/files/fmd.py backend/files/index.html backend/files/shell.html
backend/virtualization/vmd.py backend/virtualization/index.html'
if [ "$kind" = api ]; then
    sources="$sources backend/backend.py backend/metrics.py system-agent/go.mod system-agent/cmd/valkyrie-agent/main.go system-agent/cmd/valkyrie-agent/main_test.go"
fi
for f in $sources; do
    if [ ! -f "$src/$f" ]; then
        echo "Missing $src/$f. Copy the matching alpine/, backend/ and (for api) system-agent/ directories from the same reviewed source release, as siblings." >&2
        exit 1
    fi
done
if [ "$mode" = stage ]; then
    dest=${3:-}
    [ -n "$dest" ] && [ -d "$dest" ] || { echo 'Missing private stage directory.' >&2; exit 2; }
    # Stage only named production files and the Go build tests; never copy caches/credentials.
    for f in $sources; do
        mkdir -p "$dest/$(dirname "$f")"
        cp "$src/$f" "$dest/$f"
    done
fi
