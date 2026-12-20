#!/bin/sh
# Check source staging without Alpine, root or Docker.
set -eu
ROOT=$(cd "$(dirname "$0")" && pwd)
SRC=$(cd "$ROOT/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
sh "$ROOT/source-layout.sh" check "$SRC"
mkdir "$tmp/stage"
sh "$ROOT/source-layout.sh" stage "$SRC" "$tmp/stage"
for f in backend/backend.py backend/valkyrie_api/main.py backend/valkyrie_api/discovery.py backend/authentication/auth.py \
         backend/gateway/portal.py backend/gateway/portal-login.html system-agent/go.mod system-agent/cmd/valkyrie-agent/main.go \
         system-agent/internal/vm/manager.go system-agent/internal/files/ops_test.go; do
    cmp "$SRC/$f" "$tmp/stage/$f"
done
if find "$tmp/stage" -name '__pycache__' -o -name 'test_*.py' | grep -q .; then
    echo 'Tests or caches were packaged' >&2
    exit 1
fi
mkdir "$tmp/incomplete"
if sh "$ROOT/source-layout.sh" check "$tmp/incomplete" 2>"$tmp/error"; then
    echo 'Incomplete sources incorrectly accepted' >&2; exit 1
fi
grep -q 'Copy the matching alpine/' "$tmp/error"
echo 'Source layout and staging: passed'
