#!/bin/sh
# Tests for alpine/settings.sh (run: sh alpine/test_settings.sh). Not copied by install.sh.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
run() { env -i PATH="$PATH" VALKYRIE_CONF="$tmp/conf" "$@" sh -c ". '$here/settings.sh'; need_settings host admin; echo \"\$HOST|\$ADMIN|\$FQDN|\$ARCHIVE\"" 2>&1; }

cat > "$tmp/conf" <<'C'
# comment
VALKYRIE_HOSTNAME=nas
VALKYRIE_ADMIN="alice"
VALKYRIE_IP='10.0.0.7'
VALKYRIE_HOSTNAME=nas2
C
[ "$(run)" = 'nas2|alice|nas2.local|/media/usb/nas2.apkovl.tar.gz' ] || fail "from file: $(run)"
[ "$(run VALKYRIE_HOSTNAME=box VALKYRIE_ADMIN=bob)" = 'box|bob|box.local|/media/usb/box.apkovl.tar.gz' ] || fail "environment first"
# Old installer answers, even stale or invalid IPs, must not block setup.
[ "$(run VALKYRIE_IP=10.0.0.300)" = 'nas2|alice|nas2.local|/media/usb/nas2.apkovl.tar.gz' ] || fail "legacy IP not ignored"
for bad in 'VALKYRIE_HOSTNAME=Bad_Name' 'VALKYRIE_ADMIN=root' 'VALKYRIE_HOSTNAME=$(id)'; do
    out=$(run "$bad") && fail "accepted $bad"
    echo "$out" | grep -q 'missing or invalid' || fail "message for $bad: $out"
done
# The file is never executed.
printf 'VALKYRIE_HOSTNAME=$(touch %s/pwned)\n' "$tmp" > "$tmp/conf"
run >/dev/null || true
[ ! -e "$tmp/pwned" ] || fail 'settings file was executed'
rm -f "$tmp/conf"
run | grep -q 'VALKYRIE_HOSTNAME is missing' || fail 'no settings file'
echo 'settings.sh: all tests passed'

