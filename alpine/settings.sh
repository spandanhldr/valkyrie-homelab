# Valkyrie: this server's settings for the component scripts. Sourced, never run.
#
# install.sh exports VALKYRIE_HOSTNAME, VALKYRIE_ADMIN, VALKYRIE_IP and VALKYRIE_REPO;
# when a script runs on its own they come from /etc/valkyrie/valkyrie.conf (written by
# install.sh). Nothing about a particular server is written into the scripts themselves.
#
# After sourcing, call: need_settings host admin ip repo   (only the ones the script uses)
# It sets HOST, ADMIN, IP, REPO, FQDN (<host>.local) and ARCHIVE (the lbu archive).

VALKYRIE_CONF=${VALKYRIE_CONF:-/etc/valkyrie/valkyrie.conf}

_valkyrie_conf() { # value of KEY=value in the settings file; the file is never executed
    [ -f "$VALKYRIE_CONF" ] || return 0
    sed -n "s/^[[:space:]]*$1[[:space:]]*=[[:space:]]*[\"']\{0,1\}\([^\"']*\)[\"']\{0,1\}[[:space:]]*\$/\1/p" "$VALKYRIE_CONF" | tail -n 1
}

: "${VALKYRIE_HOSTNAME:=$(_valkyrie_conf VALKYRIE_HOSTNAME)}"
: "${VALKYRIE_ADMIN:=$(_valkyrie_conf VALKYRIE_ADMIN)}"
: "${VALKYRIE_IP:=$(_valkyrie_conf VALKYRIE_IP)}"
: "${VALKYRIE_REPO:=$(_valkyrie_conf VALKYRIE_REPO)}"

_valkyrie_missing() {
    printf '✗ Setting %s is missing or invalid (value: "%s").\n' "$1" "$2" >&2
    printf '  Run the installer, which saves it in %s: doas sh alpine/install.sh\n' "$VALKYRIE_CONF" >&2
    exit 1
}

need_settings() {
    for _k in "$@"; do
        case "$_k" in
            host) printf '%s' "$VALKYRIE_HOSTNAME" | grep -Eqx '[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?' \
                      || _valkyrie_missing VALKYRIE_HOSTNAME "$VALKYRIE_HOSTNAME" ;;
            admin) { printf '%s' "$VALKYRIE_ADMIN" | grep -Eqx '[a-z_][a-z0-9_-]{0,31}' && [ "$VALKYRIE_ADMIN" != root ]; } \
                      || _valkyrie_missing VALKYRIE_ADMIN "$VALKYRIE_ADMIN" ;;
            ip) printf '%s' "$VALKYRIE_IP" | grep -Eqx '((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])' \
                      || _valkyrie_missing VALKYRIE_IP "$VALKYRIE_IP" ;;
            repo) printf '%s' "$VALKYRIE_REPO" | grep -Eqx '[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+' \
                      || _valkyrie_missing VALKYRIE_REPO "$VALKYRIE_REPO" ;;
        esac
    done
    # shellcheck disable=SC2034  # used by the scripts that source this file
    HOST=$VALKYRIE_HOSTNAME ADMIN=$VALKYRIE_ADMIN IP=$VALKYRIE_IP REPO=$VALKYRIE_REPO
    # shellcheck disable=SC2034
    FQDN=$HOST.local
    # shellcheck disable=SC2034
    ARCHIVE=/media/usb/$HOST.apkovl.tar.gz
}
