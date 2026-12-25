#!/bin/sh
# Valkyrie: let <hostname>.local resolve for IPv4 and IPv6 clients. Sets four keys in
# avahi-daemon.conf and leaves everything else as it is:
#   [server]  use-ipv4=yes, use-ipv6=yes                    answer queries on both
#   [publish] publish-aaaa-on-ipv4=yes, publish-a-on-ipv6=yes  every address, whichever way
#                                                           the client asks
# Usage: avahi-ipv6.sh /etc/avahi/avahi-daemon.conf   (prints "changed" if it changed it)
set -eu
conf=$1
[ -f "$conf" ] || { printf '[server]\n[publish]\n' > "$conf"; }
tmp=$conf.valkyrie-tmp
awk '
function want(sec, key) {
    if (sec == "server" && (key == "use-ipv4" || key == "use-ipv6")) return 1
    if (sec == "publish" && (key == "publish-aaaa-on-ipv4" || key == "publish-a-on-ipv6")) return 1
    return 0
}
function flush(sec,   k) {
    if (sec == "server") { if (!done["use-ipv4"]) print "use-ipv4=yes"; if (!done["use-ipv6"]) print "use-ipv6=yes" }
    if (sec == "publish") { if (!done["publish-aaaa-on-ipv4"]) print "publish-aaaa-on-ipv4=yes"; if (!done["publish-a-on-ipv6"]) print "publish-a-on-ipv6=yes" }
    seen[sec] = 1
}
/^[[:space:]]*\[[^]]+\][[:space:]]*$/ {
    flush(sec)
    sec = $0; gsub(/[][[:space:]]/, "", sec); print; next
}
{
    line = $0; sub(/^[[:space:]]*#?[[:space:]]*/, "", line)
    key = line; sub(/[[:space:]]*=.*/, "", key)
    if (line ~ /=/ && want(sec, key)) {
        if (!done[key]) { print key "=yes"; done[key] = 1 }
        next
    }
    print
}
END {
    flush(sec)
    if (!seen["server"]) { print "[server]"; flush("server") }
    if (!seen["publish"]) { print "[publish]"; flush("publish") }
}' "$conf" > "$tmp"
if cmp -s "$conf" "$tmp"; then rm -f "$tmp"; else cat "$tmp" > "$conf"; rm -f "$tmp"; echo changed; fi
