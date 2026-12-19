#!/bin/sh
# Validate/stage only the independent API stack project files. This helper
# makes no changes to the host and does not require root.
set -eu
mode=${1:-}
src=${2:-}
case "$mode" in
    check|stage) ;;
    *) echo 'Usage: source-layout.sh check SOURCE_ROOT | stage SOURCE_ROOT STAGE_ROOT' >&2; exit 2 ;;
esac
[ -n "$src" ] || exit 2
for f in backend/backend.py backend/metrics.py system-agent/go.mod system-agent/cmd/valkyrie-agent/main.go system-agent/cmd/valkyrie-agent/main_test.go; do
    if [ ! -f "$src/$f" ]; then
        echo "Missing $src/$f. Copy the matching alpine/, backend/ and system-agent/ directories from the same reviewed source release, as siblings." >&2
        exit 1
    fi
done
if [ "$mode" = stage ]; then
    dest=${3:-}
    [ -n "$dest" ] && [ -d "$dest" ] || { echo 'Missing private stage directory.' >&2; exit 2; }
    # Copy only reviewed source; do not copy working-tree caches or credentials.
    mkdir "$dest/backend" "$dest/system-agent"
    mkdir -p "$dest/system-agent/cmd/valkyrie-agent"
    cp "$src/backend/backend.py" "$src/backend/metrics.py" "$dest/backend/"
    cp "$src/system-agent/go.mod" "$dest/system-agent/"
    cp "$src/system-agent/cmd/valkyrie-agent/"*.go "$dest/system-agent/cmd/valkyrie-agent/"
fi
