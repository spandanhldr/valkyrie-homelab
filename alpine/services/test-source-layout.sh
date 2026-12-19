#!/bin/sh
# Test the shared installer staging without needing Alpine, root, or Docker.
set -eu
ROOT=$(cd "$(dirname "$0")" && pwd)
SRC=$(cd "$ROOT/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
sh "$ROOT/source-layout.sh" check "$SRC"
mkdir "$tmp/stage"
sh "$ROOT/source-layout.sh" stage "$SRC" "$tmp/stage"
for f in backend/backend.py backend/metrics.py system-agent/go.mod system-agent/cmd/valkyrie-agent/main.go system-agent/cmd/valkyrie-agent/main_test.go; do
    cmp "$SRC/$f" "$tmp/stage/$f"
done
# An old Alpine-only upload must fail before package installs or service changes.
mkdir "$tmp/incomplete"
if sh "$ROOT/source-layout.sh" check "$tmp/incomplete" 2>"$tmp/error"; then
    echo 'Incomplete sources incorrectly accepted' >&2; exit 1
fi
grep -q 'Copy the matching alpine/' "$tmp/error"
echo 'Independent source layout and staging: passed'
