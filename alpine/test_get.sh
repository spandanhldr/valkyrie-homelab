#!/bin/sh
# Tests get.sh (the one-line installer) with fake wget and curl, no network:
#  - a download that fails at first (Wi-Fi waking up, one address not answering) is retried;
#  - a copy of get.sh cut off in the middle (an interrupted download piped into sh) runs nothing.
# Run on Alpine as root (it writes /tmp/valkyrie-source):  sh alpine/test_get.sh
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
GET=${GET_SH:-$root/get.sh}
t=$(mktemp -d /tmp/valkyrie-test-get.XXXXXX)
trap 'rm -rf "$t"' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
[ ! -e /tmp/valkyrie-source ] || [ -f /tmp/valkyrie-source/.test-get ] || fail "/tmp/valkyrie-source exists: run this on a test machine"

# A source archive shaped like GitHub's codeload tarball.
mkdir -p "$t/src/valkyrie-homelab-master/alpine"
printf 'echo INSTALLER-RAN\n' > "$t/src/valkyrie-homelab-master/alpine/install.sh"
: > "$t/src/valkyrie-homelab-master/.test-get"
tar -czf "$t/src.tar.gz" -C "$t/src" valkyrie-homelab-master

# Fake wget and curl: the first two attempts cannot connect, then the archive arrives.
mkdir "$t/bin"
cat > "$t/bin/fake" <<EOF
#!/bin/sh
n=\$(cat "$t/count" 2>/dev/null || echo 0); n=\$((n + 1)); echo \$n > "$t/count"
out=
while [ \$# -gt 0 ]; do case \$1 in -O|-o) out=\$2; shift ;; esac; shift; done
if [ \$n -lt 3 ]; then echo "wget: can't connect to remote host (2606:50c0:8000::154): Network unreachable" >&2; exit 1; fi
cp "$t/src.tar.gz" "\$out"
EOF
chmod +x "$t/bin/fake"
ln -s fake "$t/bin/wget"
ln -s fake "$t/bin/curl"

echo "--- get.sh retries a failed first download"
PATH="$t/bin:$PATH" sh "$GET" </dev/null > "$t/out" 2>&1 || { cat "$t/out"; fail "get.sh failed"; }
cat "$t/out"
[ "$(cat "$t/count")" = 3 ] || fail "expected 3 attempts, got $(cat "$t/count")"
grep -q 'trying again (1 of 3)' "$t/out" || fail "no retry message"
grep -q 'Source ready in /tmp/valkyrie-source' "$t/out" || fail "source not ready"
[ -f /tmp/valkyrie-source/alpine/install.sh ] || fail "source not unpacked"

echo "--- a cut-off get.sh runs nothing"
rm -f "$t/count"
size=$(wc -c < "$GET")
for cut in 200 $((size / 2)) $((size - 20)); do
    head -c "$cut" "$GET" | PATH="$t/bin:$PATH" sh > "$t/out" 2>&1 || true
    [ ! -e "$t/count" ] || fail "a script cut after $cut bytes downloaded something"
    ! grep -q 'Downloading\|INSTALLER-RAN' "$t/out" || fail "a script cut after $cut bytes ran"
done

rm -rf /tmp/valkyrie-source
echo "get.sh tests passed."
