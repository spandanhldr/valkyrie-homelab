#!/bin/sh
# Valkyrie installer for a fresh *diskless* Alpine Linux (Extended) server.
#
#   Guided:      doas sh install.sh
#   Unattended:  doas sh install.sh --config my-valkyrie.conf --yes
#   Check only:  doas sh install.sh --check
#
# Run it from an SSH session (not the browser terminal). It is safe to run again:
# finished components are detected and skipped, and your answers are remembered
# in /etc/valkyrie/valkyrie.conf. Nothing here partitions or formats a disk.
set -eu
umask 022

SRC=$(cd "$(dirname "$0")" && pwd)
SOURCE_ROOT=$(cd "$SRC/.." && pwd)
SAVED_CONF=/etc/valkyrie/valkyrie.conf
USB=/media/usb
ALL_COMPONENTS="base docker portainer core homepage console vm"
CONFIG_FILE=
ASSUME_YES=0
CHECK_ONLY=0
STAGE=
STAGE_ROOT=

# ----------------------------------------------------------------- output ---
if [ -t 1 ]; then B=$(printf '\033[1m'); G=$(printf '\033[32m'); Y=$(printf '\033[33m'); R=$(printf '\033[31m'); C=$(printf '\033[36m'); N=$(printf '\033[0m')
else B=; G=; Y=; R=; C=; N=; fi
say()  { printf '%s\n' "$*"; }
step() { printf '\n%s==> %s%s\n' "$B$C" "$*" "$N"; }
ok()   { printf '%s  ✓ %s%s\n' "$G" "$*" "$N"; }
warn() { printf '%s  ! %s%s\n' "$Y" "$*" "$N" >&2; }
die()  { printf '\n%s✗ %s%s\n' "$R" "$*" "$N" >&2; exit 1; }

usage() {
    cat <<EOF
Valkyrie installer for diskless Alpine Linux.

Usage: doas sh install.sh [--config FILE] [--yes] [--check]

  --config FILE  Read answers from FILE (see valkyrie.conf.example) instead of asking.
  --yes, -y      Do not ask for confirmation (use with --config for unattended installs).
  --check        Only run the pre-flight checks and show the plan. Changes nothing.
  --help, -h     Show this help.

Components (installed in this order):
  base       Community repository, OpenSSH with SFTP (WinSCP/FileZilla), Avahi (hostname.local), saved to USB
  docker     Docker Engine and Compose, started at boot
  portainer  Portainer CE with its database in an image file on the boot USB
  core       System agent (Go, root) and Backend API (FastAPI, unprivileged): Docker, Compose,
             files, terminal, VMs, power. Private Unix sockets only. Replaces the old 9444-9447 services.
  homepage   Django dashboard pages, auto-updated from your private GitHub fork (deploy key)
  console    HTTPS sign-in on port 443 (port 80 redirects); the only way into the dashboard
  vm         Host packages for virtual machines (QEMU/KVM, UEFI, TPM, noVNC); checks VT-x, offers IOMMU
EOF
}

while [ $# -gt 0 ]; do
    case "$1" in
        --config) [ $# -ge 2 ] || die '--config needs a file name.'; CONFIG_FILE=$2; shift 2 ;;
        --config=*) CONFIG_FILE=${1#--config=}; shift ;;
        --yes|-y) ASSUME_YES=1; shift ;;
        --check) CHECK_ONLY=1; shift ;;
        --help|-h) usage; exit 0 ;;
        *) usage >&2; die "Unknown option: $1" ;;
    esac
done

INTERACTIVE=1
if [ -n "$CONFIG_FILE" ] || ! [ -t 0 ]; then INTERACTIVE=0; fi

confirm() { # confirm "Question" default(y|n)
    [ "$ASSUME_YES" = 1 ] && return 0
    [ "$INTERACTIVE" = 1 ] || { [ "$2" = y ]; return; }
    hint='[y/N]'; [ "$2" = y ] && hint='[Y/n]'
    printf '%s %s ' "$1" "$hint"
    read -r reply || reply=
    [ -z "$reply" ] && reply=$2
    case "$reply" in [Yy]*) return 0 ;; *) return 1 ;; esac
}

# ---------------------------------------------------------------- values ---
valid_host() { printf '%s' "$1" | grep -Eq '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'; }
valid_user() { printf '%s' "$1" | grep -Eq '^[a-z_][a-z0-9_-]{0,31}$' && [ "$1" != root ]; }
valid_repo() { printf '%s' "$1" | grep -Eq '^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$'; }
valid_ip() {
    printf '%s' "$1" | grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}$' || return 1
    for octet in $(printf '%s' "$1" | tr . ' '); do [ "$octet" -le 255 ] || return 1; done
}
valid_components() {
    for c in $1; do case " $ALL_COMPONENTS " in *" $c "*) ;; *) return 1 ;; esac; done
}

conf_get() { # conf_get KEY FILE -> value of KEY=value (quotes optional); never executes the file
    [ -f "$2" ] || return 0
    sed -n "s/^[[:space:]]*$1[[:space:]]*=[[:space:]]*[\"']\{0,1\}\([^\"']*\)[\"']\{0,1\}[[:space:]]*\$/\1/p" "$2" | tail -n 1
}

detect_admin() {
    [ -n "${DOAS_USER:-}" ] && [ "$DOAS_USER" != root ] && { echo "$DOAS_USER"; return; }
    awk -F: '$3>=1000 && $3<60000 && $6 ~ "^/home/" {print $1; exit}' /etc/passwd
}
detect_ip() {
    addr=$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="src"){print $(i+1); exit}}')
    [ -n "$addr" ] || addr=$(ip -4 addr show 2>/dev/null | awk '$1=="inet" && $2 !~ /^127\./ {sub("/.*","",$2); print $2; exit}')
    echo "$addr"
}
detect_repo() { # from an existing service, e.g. a server set up before this installer existed
    if [ -f /etc/init.d/valkyrie-agent ]; then
        sed -n 's|.*-repo \([A-Za-z0-9_.-]*/[A-Za-z0-9_.-]*\).*|\1|p' /etc/init.d/valkyrie-agent | head -n 1
    elif [ -f /etc/valkyrie-host/host.py ]; then
        sed -n "s|^REMOTE='git@github.com:\([^']*\)\.git'.*|\1|p" /etc/valkyrie-host/host.py | head -n 1
    fi
}

ask() { # ask VAR "Question" default validator "error message"
    var=$1; question=$2; default=$3; check=$4; err=$5
    while :; do
        if [ -n "$default" ]; then printf '%s [%s]: ' "$question" "$default"; else printf '%s: ' "$question"; fi
        read -r answer || answer=
        [ -z "$answer" ] && answer=$default
        if [ -n "$answer" ] && $check "$answer"; then eval "$var=\$answer"; return; fi
        warn "$err"
    done
}

# Answers: --config file > previously saved answers > detected from this machine.
src_conf=${CONFIG_FILE:-$SAVED_CONF}
if [ -n "$CONFIG_FILE" ] && [ ! -f "$CONFIG_FILE" ]; then die "Config file not found: $CONFIG_FILE"; fi
V_HOST=$(conf_get VALKYRIE_HOSTNAME "$src_conf");    [ -n "$V_HOST" ] || V_HOST=$(hostname)
V_ADMIN=$(conf_get VALKYRIE_ADMIN "$src_conf");      [ -n "$V_ADMIN" ] || V_ADMIN=$(detect_admin)
V_IP=$(conf_get VALKYRIE_IP "$src_conf");            [ -n "$V_IP" ] || V_IP=$(detect_ip)
V_REPO=$(conf_get VALKYRIE_REPO "$src_conf");        [ -n "$V_REPO" ] || V_REPO=$(detect_repo)
V_COMPONENTS=$(conf_get VALKYRIE_COMPONENTS "$src_conf")
V_IOMMU=$(conf_get VALKYRIE_IOMMU "$src_conf"); [ -n "$V_IOMMU" ] || V_IOMMU=ask

# -------------------------------------------------------------- detection ---
# Services from before the system agent. Their presence means core must be (re)installed.
legacy_present() {
    for svc in valkyrie-home valkyrie-install valkyrie-terminal valkyrie-vm valkyrie-files; do
        [ -e "/etc/init.d/$svc" ] && return 0
    done
    return 1
}
is_installed() {
    case "$1" in
        base)      [ -e /etc/runlevels/default/avahi-daemon ] && [ -e /etc/runlevels/default/sshd ] && [ -x /usr/lib/ssh/sftp-server ] \
                       && grep -Eq '^[^#].*/community$' /etc/apk/repositories ;;
        docker)    command -v docker >/dev/null 2>&1 && [ -e /etc/runlevels/default/docker ] ;;
        portainer) [ -e /etc/init.d/portainer-usb ] ;;
        core)      [ -x /etc/valkyrie-agent/agent ] && [ -e /etc/runlevels/default/valkyrie-agent ] \
                       && [ -e /etc/runlevels/default/valkyrie-api ] && ! legacy_present ;;
        homepage)  is_installed core && [ -s /etc/valkyrie-host/deploy_key ] && python3 -IB -c 'import django' 2>/dev/null ;;
        console)   [ -e /etc/runlevels/default/valkyrie-portal ] && [ -e /etc/runlevels/default/valkyrie-https ] \
                       && [ -f /etc/valkyrie-https/nginx.conf ] && ! grep -q ':9445' /etc/valkyrie-https/nginx.conf ;;
        vm)        id valvm >/dev/null 2>&1 && command -v qemu-system-x86_64 >/dev/null 2>&1 && [ ! -e /etc/init.d/valkyrie-vm ] ;;
    esac
}
describe() {
    case "$1" in
        base)      echo 'Community repo, OpenSSH + SFTP for file transfers, Avahi for <hostname>.local' ;;
        docker)    echo 'Docker Engine and Docker Compose, started at boot' ;;
        portainer) echo 'Portainer CE on port 9443, database kept on the boot USB' ;;
        core)      echo 'System agent + Backend API: Docker, Compose installs, files, terminal, VMs, power (no LAN ports)' ;;
        homepage)  echo 'Dashboard pages, auto-updated from your private GitHub fork' ;;
        console)   echo 'HTTPS sign-in on port 443 (port 80 redirects to it)' ;;
        vm)        echo 'Virtual machine host packages: QEMU/KVM, UEFI, TPM, browser console; VT-x and IOMMU checks' ;;
    esac
}
selected() { case " $V_COMPONENTS " in *" $1 "*) return 0 ;; *) return 1 ;; esac; }

# -------------------------------------------------------------- pre-flight ---
step 'Pre-flight checks'
[ "$(id -u)" = 0 ] || die "Run as root from your admin account: doas sh $0"
[ -f /etc/alpine-release ] || die 'This installer only supports Alpine Linux.'
ok "Alpine $(cat /etc/alpine-release)"
command -v rc-service >/dev/null 2>&1 && command -v lbu >/dev/null 2>&1 || die 'OpenRC and lbu are required (standard on Alpine).'
rootfs=$(awk '$2=="/" {t=$3} END{print t}' /proc/mounts)
case "$rootfs" in
    tmpfs|rootfs) ok 'Root filesystem runs from RAM (diskless mode)' ;;
    *) die "The root filesystem is '$rootfs', not RAM. These scripts are only for diskless Alpine booted from USB (see docs/01-alpine-install.md)." ;;
esac
awk -v m="$USB" '$2==m && $3=="vfat" {ok=1} END{exit !ok}' /proc/mounts \
    || die "No FAT boot USB mounted at $USB. Boot from the Alpine USB and check with: mount | grep $USB"
ok "Boot USB mounted at $USB"

if [ "$INTERACTIVE" = 1 ]; then
    say
    say "${B}Answer a few questions. Press Enter to accept the value in [brackets].${N}"
    ask V_HOST 'Server hostname (you will open https://<hostname>.local)' "$V_HOST" valid_host \
        'Use lowercase letters, digits and hyphens only.'
    ask V_ADMIN 'Admin user that signs in to the dashboard (created by setup-alpine)' "$V_ADMIN" valid_user \
        'Enter an existing non-root user name.'
    ask V_IP "Server LAN IPv4 address (reserve it in your router's DHCP)" "$V_IP" valid_ip \
        'Enter an IPv4 address such as 192.168.1.50.'
fi

valid_host "$V_HOST" || die "Invalid hostname '$V_HOST'."
valid_user "$V_ADMIN" || die "Invalid admin user '$V_ADMIN'."
valid_ip "$V_IP" || die "Invalid LAN IP '$V_IP'."

[ "$(hostname)" = "$V_HOST" ] || die "This server's hostname is '$(hostname)', not '$V_HOST'. Use the current name, or change it first:
    doas setup-hostname $V_HOST && doas rc-service hostname restart && doas lbu commit
then reboot and run the installer again."
ok "Hostname $V_HOST"
ARCHIVE=$USB/$V_HOST.apkovl.tar.gz
[ -s "$ARCHIVE" ] || die "The boot USB has no saved configuration ($ARCHIVE).
Set up Alpine's local backup first, choosing 'usb' when asked:
    doas setup-lbu && doas setup-apkcache && doas lbu commit
then run the installer again."
ok "Saved configuration $ARCHIVE"
id "$V_ADMIN" >/dev/null 2>&1 || die "User '$V_ADMIN' does not exist. Create it with: doas setup-user $V_ADMIN"
[ "$(getent passwd "$V_ADMIN" | cut -d: -f6)" = "/home/$V_ADMIN" ] && [ -d "/home/$V_ADMIN" ] \
    || die "User '$V_ADMIN' must have the home directory /home/$V_ADMIN."
ok "Admin user $V_ADMIN"
ip -4 addr show | grep -Fq "inet $V_IP/" || die "No network interface has the address $V_IP. Current addresses:
$(ip -4 addr show | awk '$1=="inet"{print "    "$2}')
Reserve the address for this server in your router (DHCP reservation), reboot, and try again."
ok "LAN address $V_IP"

# ------------------------------------------------------------------- plan ---
if [ -z "$V_COMPONENTS" ] && [ "$INTERACTIVE" = 0 ]; then V_COMPONENTS=$ALL_COMPONENTS; fi
if [ "$INTERACTIVE" = 1 ]; then
    step 'Choose components'
    picked=
    for c in $ALL_COMPONENTS; do
        if is_installed "$c"; then
            case "$c" in
                portainer) say "  ${G}$c${N}: already installed — keeping it as it is."; continue ;;
                homepage|console|vm|core) confirm "  ${B}$c${N}: installed. Update its files from this folder?" n && picked="$picked $c"; continue ;;
                *) say "  ${G}$c${N}: already installed."; continue ;;
            esac
        fi
        confirm "  Install ${B}$c${N} — $(describe "$c")?" y && picked="$picked $c"
    done
    V_COMPONENTS=$(echo $picked)
fi
valid_components "$V_COMPONENTS" || die "VALKYRIE_COMPONENTS may only contain: $ALL_COMPONENTS"

# Moving from the old services: the old sign-in page cannot reach the new core, so the
# console is updated in the same run, and the homepage keeps its existing deploy key.
if selected core && [ -e /etc/init.d/valkyrie-portal ] && ! selected console; then
    say "  ${Y}console${N} will be updated too: the existing sign-in page needs the new core."
    V_COMPONENTS="$V_COMPONENTS console"
fi
if selected homepage || selected core; then
    if [ "$INTERACTIVE" = 1 ]; then
        say
        say 'The homepage updates itself from YOUR private copy (fork) of the valkyrie-homelab repository.'
        ask V_REPO 'GitHub repository as owner/name' "$V_REPO" valid_repo 'Use the form owner/name, e.g. alice/valkyrie-homelab.'
    fi
    valid_repo "$V_REPO" || die "Set VALKYRIE_REPO to your GitHub fork as owner/name (in the --config file), or run the installer in a terminal to be asked."
fi

need() { # need COMPONENT REQUIRED
    selected "$2" || is_installed "$2" || die "'$1' needs '$2'. Add $2 to the components or install it first."
}
selected portainer && need portainer docker
selected core && { need core base; need core docker; }
selected homepage && need homepage core
selected console && { need console core; need console homepage; }
selected vm && need vm core
if selected core || selected console; then
    sh "$SRC/core/source-layout.sh" check "$SOURCE_ROOT" || die 'Application source siblings are required. See alpine/README.md.'
fi

say
say "${B}Plan${N}"
say "  Hostname   $V_HOST  (https://$V_HOST.local)"
say "  Admin      $V_ADMIN"
say "  LAN IP     $V_IP"
[ -n "$V_REPO" ] && say "  Fork       $V_REPO"
for c in $ALL_COMPONENTS; do
    if selected "$c"; then say "  ${G}install${N}    $c — $(describe "$c")"
    elif is_installed "$c"; then say "  ${G}present${N}    $c"
    else say "  ${Y}skip${N}       $c"
    fi
done
[ -n "$V_COMPONENTS" ] || { say; ok 'Nothing to do.'; exit 0; }
if [ "$CHECK_ONLY" = 1 ]; then say; ok 'Checks passed. Nothing was changed (--check).'; exit 0; fi
say
confirm 'Continue?' y || die 'Cancelled. Nothing was changed.'

# ---------------------------------------------------------------- staging ---
# The component scripts are written for the reference server (valkyrie / bubun /
# 192.168.1.100). Copy them to a private folder with this server's values in place.
STAGE_ROOT=$(mktemp -d /tmp/valkyrie-install.XXXXXX)
trap '[ -n "$STAGE_ROOT" ] && rm -rf "$STAGE_ROOT"' EXIT INT TERM
STAGE="$STAGE_ROOT/alpine"
mkdir "$STAGE"
cp -R "$SRC"/. "$STAGE"/
# Application sources stay siblings of alpine/ (the scripts find them at ../../).
sh "$STAGE/core/source-layout.sh" check "$SOURCE_ROOT" >/dev/null 2>&1 \
    && sh "$STAGE/core/source-layout.sh" stage "$SOURCE_ROOT" "$STAGE_ROOT"
find "$STAGE" -name 'test_*' -exec rm -f {} +
# Put this server's values into the Alpine scripts, the sign-in gateway and the PAM helper.
# The Go module and the Backend API are staged unchanged (the Go import path contains
# "valkyrie.local" and must not be rewritten).
{
    find "$STAGE" -type f ! -name install.sh ! -name '*.md' ! -name '*.example'
    [ -d "$STAGE_ROOT/backend/gateway" ] && find "$STAGE_ROOT/backend/gateway" "$STAGE_ROOT/backend/authentication" -type f
} | while IFS= read -r f; do
    sed -i -e "s#valkyrie\\.apkovl\\.tar\\.gz#$V_HOST.apkovl.tar.gz#g" \
           -e "s#valkyrie\\.local#$V_HOST.local#g" \
           -e "s#192\\.168\\.1\\.100#$V_IP#g" \
           -e "s#bubun#$V_ADMIN#g" "$f"
    if [ -n "$V_REPO" ]; then sed -i "s#spandanhldr/valkyrie-homelab#$V_REPO#g" "$f"; fi
done
ok 'Prepared installation files for this server'

save_config() {
    mkdir -p /etc/valkyrie
    cat > "$SAVED_CONF" <<EOF
# Written by alpine/install.sh. Re-run the installer to change components.
VALKYRIE_HOSTNAME=$V_HOST
VALKYRIE_ADMIN=$V_ADMIN
VALKYRIE_IP=$V_IP
VALKYRIE_REPO=$V_REPO
VALKYRIE_COMPONENTS="$1"
VALKYRIE_IOMMU=$V_IOMMU
EOF
    chmod 644 "$SAVED_CONF"
    lbu include "$SAVED_CONF"
}
installed_list() { l=; for c in $ALL_COMPONENTS; do is_installed "$c" && l="$l $c"; done; echo $l; }
save_config "$(installed_list)"

persist() { apk cache sync >/dev/null 2>&1 || warn 'apk cache sync failed; check /media/usb/cache'; lbu commit; sync; }

# ------------------------------------------------------------- components ---
install_base() {
    step 'Base: community repository, OpenSSH with SFTP, Avahi (.local names)'
    if ! grep -Eq '^[^#].*/community$' /etc/apk/repositories; then
        # Enable the stable community repository that matches main; never edge.
        sed -i -E '/edge/!s|^#[[:space:]]*(https?://.*/community)$|\1|' /etc/apk/repositories
    fi
    grep -Eq '^[^#].*/community$' /etc/apk/repositories \
        || die 'No community repository in /etc/apk/repositories. Run: doas setup-apkrepos -c   then re-run.'
    apk update
    # SSH is how you administer the server; SFTP lets WinSCP/FileZilla copy files.
    # Only packages and the boot runlevel change: your sshd_config is left as it is.
    apk add openssh openssh-sftp-server
    rc-update add sshd default
    rc-service sshd status >/dev/null 2>&1 || rc-service sshd start
    sftp=1
    if ! cat /etc/ssh/sshd_config /etc/ssh/sshd_config.d/*.conf 2>/dev/null | grep -Eqi '^[[:space:]]*Subsystem[[:space:]]+sftp[[:space:]]'; then
        sftp=0
        warn 'sshd_config has no "Subsystem sftp" line; SFTP stays off until you add: Subsystem sftp /usr/lib/ssh/sftp-server'
    fi
    apk add avahi avahi-openrc dbus dbus-openrc
    rc-update add dbus default
    rc-update add avahi-daemon default
    rc-service dbus start
    rc-service avahi-daemon start
    persist
    if [ "$sftp" = 1 ]; then
        ok "SSH and SFTP ready: ssh $V_ADMIN@$V_HOST.local, or WinSCP with protocol SFTP, port 22, user $V_ADMIN"
    else
        ok "SSH ready: ssh $V_ADMIN@$V_HOST.local (SFTP needs the Subsystem line above; WinSCP can use protocol SCP meanwhile)"
    fi
}

install_docker() {
    step 'Docker Engine and Compose'
    apk add docker docker-cli-compose
    rc-update add cgroups boot
    rc-update add containerd default
    rc-update add docker default
    rc-service cgroups start
    rc-service containerd start
    rc-service docker start
    i=0
    until docker info >/dev/null 2>&1; do
        i=$((i+1)); [ "$i" -lt 45 ] || die 'Docker did not start. Check: doas tail /var/log/docker.log'
        sleep 1
    done
    docker compose version
    persist
    ok 'Docker is running and starts at boot. Images and containers live in RAM unless you choose USB/SSD storage.'
}

install_portainer() {
    step 'Portainer CE (USB-backed)'
    sh "$STAGE/portainer-usb.sh"
    ok "Portainer: open https://$V_HOST.local:9443 within a few minutes to create its admin account."
}

install_core() {
    step 'Core: system agent and Backend API'
    if legacy_present; then
        say 'The old services (ports 9444-9447 and the old homepage launcher) are replaced now.'
        say 'Running VMs are shut down cleanly first; VM disks, files, Compose projects and homepage'
        say 'releases stay where they are. If you are connected through the browser terminal, stop now and use SSH.'
        confirm 'Replace the old services?' y || die 'Cancelled before any change to the services.'
    fi
    sh "$STAGE/core/setup.sh"
    ok 'System agent and Backend API running (private sockets only).'
}

deploy_key_works() {
    GIT_SSH_COMMAND="ssh -F /dev/null -i /etc/valkyrie-host/deploy_key -o BatchMode=yes -o IdentitiesOnly=yes -o UserKnownHostsFile=/etc/valkyrie-host/known_hosts -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519 -o ConnectTimeout=10" \
        git ls-remote --exit-code "git@github.com:$V_REPO.git" refs/heads/deploy/homepage >/dev/null 2>&1
}

install_homepage() {
    step 'Homepage (dashboard pages from your fork)'
    sh "$STAGE/homepage/setup.sh"
    until deploy_key_works; do
        say
        say "${B}Connect this server to your fork (one time):${N}"
        say "  1. Open https://github.com/$V_REPO/settings/keys and choose 'Add deploy key'."
        say "  2. Title: $V_HOST-readonly. Paste the key printed above. Leave 'Allow write access' OFF."
        say "  3. Make sure the Homepage workflow has run once on master, so the deploy/homepage branch exists:"
        say "     https://github.com/$V_REPO/actions/workflows/homepage.yml  (Run workflow)"
        if [ "$INTERACTIVE" = 0 ] || [ "$ASSUME_YES" = 1 ]; then
            die 'Deploy key not accepted yet. Finish the steps above, then run the same command again.'
        fi
        printf 'Press Enter when done (or type q to stop and continue later): '
        read -r reply || reply=q
        [ "$reply" = q ] && die 'Stopped. Run the installer again after adding the deploy key.'
        deploy_key_works || warn 'GitHub still refuses the key or deploy/homepage does not exist yet.'
    done
    ok 'GitHub accepts the deploy key'
    sh "$STAGE/homepage/setup.sh" enable
    say 'Waiting for the homepage (the first download can take a minute)…'
    i=0
    until wget -q -O /dev/null http://127.0.0.1/ 2>/dev/null; do
        i=$((i+1))
        [ "$i" -lt 60 ] || { warn 'No healthy release yet. Watch: doas tail -f /var/log/valkyrie-home.log'; return 0; }
        sleep 3
    done
    ok 'Homepage running (on the server only; open it through the console)'
}

install_console() {
    step 'Console: HTTPS sign-in'
    sh "$STAGE/console/setup.sh"
    ok "Console ready: https://$V_HOST.local/"
}

install_vm() {
    step 'Virtual machines: host packages and checks'
    iommu=$V_IOMMU
    [ "$INTERACTIVE" = 0 ] && [ "$iommu" = ask ] && iommu=no
    VALKYRIE_IOMMU=$iommu sh "$STAGE/vm/setup.sh"
    ok "Virtual machines ready: https://$V_HOST.local/#vms"
}

for c in $ALL_COMPONENTS; do
    if selected "$c"; then
        "install_$c"
        save_config "$(installed_list)"
        persist >/dev/null 2>&1 || true
    fi
done

# ---------------------------------------------------------------- summary ---
step 'Done'
is_installed console && say "  Dashboard     https://$V_HOST.local/   (sign in as $V_ADMIN with the Alpine password)"
is_installed portainer && say "  Portainer     https://$V_HOST.local:9443/"
is_installed console && say "  Docker apps   https://$V_HOST.local/#docker"
is_installed console && say "  Files         https://$V_HOST.local/#files"
is_installed console && say "  Terminal      https://$V_HOST.local/#terminal"
is_installed vm && say "  VMs           https://$V_HOST.local/#vms"
if [ -s /etc/valkyrie-install/cert.pem ]; then
    say
    say 'Your browser will warn that the certificate is self-signed. Before typing a password, check that the'
    say 'fingerprint the browser shows matches this one:'
    say "  $(openssl x509 -in /etc/valkyrie-install/cert.pem -noout -fingerprint -sha256)"
fi
say
say "Your answers are saved in $SAVED_CONF and on the boot USB."
say "Finally, test that everything comes back after a restart:  ${B}doas reboot${N}"


