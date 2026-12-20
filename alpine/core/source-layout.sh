#!/bin/sh
# Check or stage the application sources the installer needs. No host changes, no root.
#   source-layout.sh check SOURCE_ROOT
#   source-layout.sh stage SOURCE_ROOT STAGE_ROOT
set -eu
mode=${1:-}
src=${2:-}
case "$mode" in check|stage) ;; *) echo 'Usage: source-layout.sh check SOURCE_ROOT | stage SOURCE_ROOT STAGE_ROOT' >&2; exit 2 ;; esac
[ -n "$src" ] || exit 2
missing() {
    echo "Missing $1. Copy the matching alpine/, backend/, homepage/ and system-agent/ folders from the same revision, side by side." >&2
    exit 1
}
for f in backend/backend.py backend/valkyrie_api/main.py backend/authentication/auth.py backend/gateway/portal.py \
         backend/gateway/portal-login.html system-agent/go.mod system-agent/cmd/valkyrie-agent/main.go \
         homepage/main.py homepage/templates/index.html; do
    [ -f "$src/$f" ] || missing "$src/$f"
done
# Only source files: no caches, virtual environments, credentials or test data.
list() {
    (cd "$src" && find backend/backend.py backend/valkyrie_api backend/authentication backend/gateway system-agent \
        -type f \( -name '*.py' -o -name '*.go' -o -name 'go.mod' -o -name 'go.sum' -o -name '*.html' \) \
        ! -path '*/__pycache__/*' ! -path '*/.venv/*' ! -name 'test_*.py' | sort
     cd "$src" && find homepage -type f ! -path '*/__pycache__/*' ! -path '*/.venv/*' ! -path '*/node_modules/*' \
        ! -name 'test_*' ! -name '*.pyc' | sort)
}
if [ "$mode" = stage ]; then
    dest=${3:-}
    [ -n "$dest" ] && [ -d "$dest" ] || { echo 'Missing private stage directory.' >&2; exit 2; }
    list | while IFS= read -r f; do
        mkdir -p "$dest/$(dirname "$f")"
        cp "$src/$f" "$dest/$f"
    done
fi
