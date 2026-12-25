#!/bin/sh
# Tests for avahi-ipv6.sh on copies of avahi-daemon.conf (never the real one).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
fail() { echo "avahi-ipv6: $*" >&2; exit 1; }
# Alpine-style file: the keys commented out or set to no, and other settings to keep.
cat > "$d/a.conf" <<'C'
[server]
#host-name=foo
use-ipv4=yes
use-ipv6=no
ratelimit-interval-usec=1000000

[wide-area]
enable-wide-area=yes

[publish]
#publish-aaaa-on-ipv4=yes
#publish-a-on-ipv6=no
publish-hinfo=no
C
[ "$(sh "$here/avahi-ipv6.sh" "$d/a.conf")" = changed ] || fail "first run did not change"
for want in use-ipv4=yes use-ipv6=yes publish-aaaa-on-ipv4=yes publish-a-on-ipv6=yes \
            '#host-name=foo' ratelimit-interval-usec=1000000 enable-wide-area=yes publish-hinfo=no; do
    grep -qx "$want" "$d/a.conf" || fail "missing $want"
done
grep -q 'use-ipv6=no\|publish-a-on-ipv6=no' "$d/a.conf" && fail "old value kept"
[ "$(grep -c '^use-ipv6=' "$d/a.conf")" = 1 ] || fail "duplicate key"
# Keys must stay in their section (enable-wide-area is in [wide-area], publish in [publish]).
awk '/^\[/{s=$0} /^publish-a-on-ipv6=/{print s}' "$d/a.conf" | grep -qx '\[publish\]' || fail "key in wrong section"
awk '/^\[/{s=$0} /^use-ipv6=/{print s}' "$d/a.conf" | grep -qx '\[server\]' || fail "key in wrong section"
# Running again changes nothing.
[ -z "$(sh "$here/avahi-ipv6.sh" "$d/a.conf")" ] || fail "second run changed the file"
# Missing sections are added; a missing file is created.
printf '[server]\nhost-name=x\n' > "$d/b.conf"
sh "$here/avahi-ipv6.sh" "$d/b.conf" >/dev/null
grep -qx '\[publish\]' "$d/b.conf" && grep -qx publish-a-on-ipv6=yes "$d/b.conf" && grep -qx host-name=x "$d/b.conf" || fail "sections not added"
sh "$here/avahi-ipv6.sh" "$d/new.conf" >/dev/null
grep -qx use-ipv6=yes "$d/new.conf" || fail "new file"
echo "avahi-ipv6: all tests passed"
