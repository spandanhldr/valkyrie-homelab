#!/bin/sh
# Validate both application scopes without needing Alpine, root or Docker.
set -eu
ROOT=$(cd "$(dirname "$0")" && pwd)
SRC=$(cd "$ROOT/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
for kind in backend api; do
    mkdir "$tmp/$kind"
    sh "$ROOT/source-layout.sh" check "$SRC" "$kind"
    sh "$ROOT/source-layout.sh" stage "$SRC" "$tmp/$kind" "$kind"
    for f in backend/launcher/host.py backend/authentication/auth.py backend/docker/server.py backend/gateway/portal.py backend/files/fmd.py backend/virtualization/vmd.py backend/terminal/terminal-connect.sh; do
        cmp "$SRC/$f" "$tmp/$kind/$f"
    done
    if [ "$kind" = api ]; then
        for f in backend/backend.py backend/metrics.py system-agent/go.mod system-agent/cmd/valkyrie-agent/main.go system-agent/cmd/valkyrie-agent/main_test.go; do
            cmp "$SRC/$f" "$tmp/$kind/$f"
        done
    else
        test ! -e "$tmp/$kind/system-agent"
        test ! -e "$tmp/$kind/backend/backend.py"
    fi
done
mkdir "$tmp/incomplete"
if sh "$ROOT/source-layout.sh" check "$tmp/incomplete" backend 2>"$tmp/error"; then
    echo 'Incomplete sources incorrectly accepted' >&2; exit 1
fi
grep -q 'Copy the matching alpine/' "$tmp/error"
# A backend-only checkout cannot install api without the Go module.
if sh "$ROOT/source-layout.sh" check "$tmp/backend" api 2>/dev/null; then
    echo 'Incomplete API sources incorrectly accepted' >&2; exit 1
fi
echo 'Independent application source layout and staging: passed'
