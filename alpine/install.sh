#!/bin/sh
# Valkyrie installer for a fresh *diskless* Alpine Linux (Extended) server.
#
#   Guided (menus):  doas sh install.sh
#   Plain prompts:   doas sh install.sh --plain
#   Unattended:      doas sh install.sh --config my-valkyrie.conf --yes
#   Check only:      doas sh install.sh --check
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
PLAIN=0
UI=plain        # tui: full-screen menus (dialog); plain: questions line by line
IN_STEP=0       # 1 while a component runs inside the progress window
LOG=/var/log/valkyrie-install.log
CHECKS=
STAGE=
STAGE_ROOT=

# ----------------------------------------------------------------- output ---
if [ -t 1 ]; then B=$(printf '\033[1m'); G=$(printf '\033[32m'); Y=$(printf '\033[33m'); R=$(printf '\033[31m'); C=$(printf '\033[36m'); N=$(printf '\033[0m')
else B=; G=; Y=; R=; C=; N=; fi
# In menu mode, messages before the installation are collected for the plan screen;
# inside a component they go to the progress window and the log.
menu_mode() { [ "$UI" = tui ] && [ "$IN_STEP" = 0 ]; }
say()  { printf '%s\n' "$*"; }
step() { menu_mode && return 0; printf '\n%s==> %s%s\n' "$B$C" "$*" "$N"; }
ok()   { if menu_mode; then CHECKS="$CHECKS  ok  $*
"; else printf '%s  ✓ %s%s\n' "$G" "$*" "$N"; fi; }
warn() { if menu_mode; then CHECKS="$CHECKS  !!  $*
"; else printf '%s  ! %s%s\n' "$Y" "$*" "$N" >&2; fi; }
die()  {
    if menu_mode; then
        dialog --backtitle "$BACKTITLE" --title ' Cannot continue ' --msgbox "$*" 0 0 || true
        clear
    fi
    printf '\n%s✗ %s%s\n' "$R" "$*" "$N" >&2; exit 1
}
BACKTITLE='Valkyrie installer'
choice=''; form=''; picked=''; answer=''   # menu answers, set by tui_get

usage() {
    cat <<EOF
Valkyrie installer for diskless Alpine Linux.

Usage: doas sh install.sh [--config FILE] [--yes] [--check] [--plain]

In a terminal the installer shows full-screen menus (it adds Alpine's small 'dialog'
package if needed). Use the arrow keys, Space to tick, Tab to move between buttons,
Enter to choose, Esc to go back.

  --config FILE  Read answers from FILE (see valkyrie.conf.example) instead of asking.
  --yes, -y      Do not ask for confirmation (use with --config for unattended installs).
  --check        Only run the pre-flight checks and show the plan. Changes nothing.
  --plain        Ask questions line by line instead of showing menus.
  --help, -h     Show this help.

Components (installed in this order):
  base       Community repository, OpenSSH with SFTP (WinSCP/FileZilla), Avahi (hostname.local), saved to USB
  docker     Docker Engine and Compose, started at boot
  portainer  Portainer CE with its database in an image file on the boot USB
  core       System agent (Go, root) and Backend API (FastAPI, unprivileged): Docker, Compose,
             files, terminal, VMs, power. Private Unix sockets only. Replaces the old 9444-9447 services.
  homepage   Django dashboard pages, auto-updated from GitHub (public project, or your private fork with a deploy key)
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
        --plain) PLAIN=1; shift ;;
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
valid_source() { [ "$1" = public ] || [ "$1" = fork ]; }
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
    if [ -f /etc/conf.d/valkyrie-agent ]; then
        conf_get VALKYRIE_REPO /etc/conf.d/valkyrie-agent
    elif [ -f /etc/init.d/valkyrie-agent ]; then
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
# Where dashboard releases come from: the public project (HTTPS, no key) or a private
# fork (read-only deploy key). Servers that already have a deploy key keep their fork.
V_SOURCE=$(conf_get VALKYRIE_HOMEPAGE_SOURCE "$src_conf")
if [ -z "$V_SOURCE" ]; then
    if [ -s /etc/valkyrie-host/deploy_key ]; then V_SOURCE=fork; else V_SOURCE=public; fi
fi
# The project this copy was downloaded from (get.sh sets it), else the project's home.
UPSTREAM=${VALKYRIE_SOURCE_REPO:-spandanhldr/valkyrie-homelab}
[ -n "$V_REPO" ] || [ "$V_SOURCE" = fork ] || V_REPO=$UPSTREAM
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
        homepage)  echo 'Dashboard pages, auto-updated from GitHub (public project or your fork)' ;;
        console)   echo 'HTTPS sign-in on port 443 (port 80 redirects to it)' ;;
        vm)        echo 'Virtual machine host packages: QEMU/KVM, UEFI, TPM, browser console; VT-x and IOMMU checks' ;;
    esac
}
short() { # one line for the 78-column checklist
    case "$1" in
        base)      echo 'SSH + SFTP, <hostname>.local names, community repo' ;;
        docker)    echo 'Docker Engine and Compose' ;;
        portainer) echo 'Portainer CE on port 9443' ;;
        core)      echo 'System agent + Backend API (no LAN ports)' ;;
        homepage)  echo 'Dashboard pages, auto-updated from GitHub' ;;
        console)   echo 'HTTPS sign-in on port 443' ;;
        vm)        echo 'Virtual machines: QEMU/KVM, UEFI, TPM, console' ;;
    esac
}
selected() { case " $V_COMPONENTS " in *" $1 "*) return 0 ;; *) return 1 ;; esac; }

# ------------------------------------------------------------ menu screens ---
# Full-screen menus with Alpine's 'dialog'. Answers come back on stderr.
tui_size() { # TH/TW: the largest comfortable window for this terminal
    # shellcheck disable=SC2046  # "rows cols" is split on purpose
    set -- $(stty size </dev/tty 2>/dev/null || echo '24 80')
    TH=$(( $1 - 4 )); TW=$(( $2 - 6 ))
    [ "$TW" -gt 110 ] && TW=110; [ "$TH" -lt 12 ] && TH=12; [ "$TW" -lt 60 ] && TW=60
    return 0
}
# Without a locale (common over SSH on Alpine) dialog would garble UTF-8 output such as
# the check marks printed by the component scripts; C.UTF-8 is built into Alpine's libc.
D() { if [ -z "${LC_ALL:-}${LANG:-}" ]; then LANG=C.UTF-8 dialog --backtitle "$BACKTITLE" "$@"; else dialog --backtitle "$BACKTITLE" "$@"; fi; }
# tui_get assigns the named variable (choice, form, picked, answer) with eval.
# shellcheck disable=SC2034
tui_get() { # tui_get VAR dialog-args... : VAR gets the answer; returns dialog's status (0 = OK)
    tg_var=$1; shift; tg_rc=0
    tg_out=$(D "$@" 2>&1 >/dev/tty) || tg_rc=$?
    eval "$tg_var=\$tg_out"
    return "$tg_rc"
}
quit_unchanged() { clear; say 'Cancelled. Nothing was changed.'; exit 0; }

service_state() { # running | stopped | absent
    [ -e "/etc/init.d/$1" ] || { echo absent; return; }
    if rc-service "$1" status >/dev/null 2>&1; then echo running; else echo stopped; fi
}
tui_status() {
    text="Components
"
    for c in $ALL_COMPONENTS; do
        if is_installed "$c"; then text="$text  [x] $c
"; else text="$text  [ ] $c
"; fi
    done
    text="$text
Services
"
    found=0
    for svc in sshd avahi-daemon docker portainer-usb valkyrie-agent valkyrie-api valkyrie-portal valkyrie-https; do
        st=$(service_state "$svc"); [ "$st" = absent ] && continue
        found=1
        text="$text  $(printf '%-16s' "$svc") $st
"
    done
    [ "$found" = 1 ] || text="$text  (none yet)
"
    [ -f "$SAVED_CONF" ] && text="$text
Saved answers: $SAVED_CONF"
    D --title ' Status ' --no-collapse --msgbox "$text" 0 50 || true
}
tui_menu() {
    while :; do
        tui_size
        tui_get choice --title ' Valkyrie on this server ' --ok-label Select --cancel-label Quit --menu \
"Install Valkyrie, or update installed parts from this folder ($SOURCE_ROOT).

Arrow keys to move, Enter to choose, Tab to reach the buttons, Esc to go back." 15 74 4 \
            install 'Install or update components' \
            status  'Show what is installed and running' \
            log     'Show the last installation log' || quit_unchanged
        case "$choice" in
            install) return 0 ;;
            status) tui_status ;;
            log) if [ -s "$LOG" ]; then tui_size; D --title " $LOG " --exit-label Back --textbox "$LOG" "$TH" "$TW" || true
                 else D --msgbox "No installation log yet ($LOG)." 6 60 || true; fi ;;
        esac
    done
}
tui_answers() {
    while :; do
        tui_get form --title ' This server ' --no-collapse --ok-label Next --cancel-label Quit --form \
"These values are written into the installed files.
Tab or arrow keys move between fields; Enter continues.

  Hostname    you will open https://<hostname>.local
  Admin user  the account from setup-alpine; it signs in to the dashboard
  LAN IPv4    reserve it for this server in your router (DHCP)" 16 78 3 \
            'Hostname'   1 2 "$V_HOST"  1 15 40 63 \
            'Admin user' 2 2 "$V_ADMIN" 2 15 40 32 \
            'LAN IPv4'   3 2 "$V_IP"    3 15 40 15 || quit_unchanged
        V_HOST=$(printf '%s\n' "$form" | sed -n 1p); V_ADMIN=$(printf '%s\n' "$form" | sed -n 2p); V_IP=$(printf '%s\n' "$form" | sed -n 3p)
        err=
        valid_host "$V_HOST" || err="${err}Hostname: use lowercase letters, digits and hyphens only.
"
        valid_user "$V_ADMIN" || err="${err}Admin user: enter an existing non-root user name.
"
        valid_ip "$V_IP" || err="${err}LAN IPv4: enter an address such as 192.168.1.50.
"
        [ -z "$err" ] && return 0
        D --title ' Please check ' --msgbox "$err" 0 0 || true
    done
}
deps_problem() { # prints the first unmet dependency of the selection, if any
    for pair in portainer:docker core:base core:docker homepage:core console:core console:homepage vm:core; do
        c=${pair%%:*}; d=${pair#*:}
        if selected "$c" && ! selected "$d" && ! is_installed "$d"; then
            echo "'$c' needs '$d'. Tick $d too, or install it first."; return 0
        fi
    done
}
tui_components() {
    while :; do
        set --
        done_list=
        for c in $ALL_COMPONENTS; do
            if is_installed "$c"; then
                case "$c" in
                    base|docker|portainer) done_list="$done_list $c" ;;
                    *) set -- "$@" "$c" "update: $(short "$c")" off ;;
                esac
            else
                set -- "$@" "$c" "$(short "$c")" on
            fi
        done
        intro="Space ticks or unticks. Enter continues."
        [ -n "$done_list" ] && intro="$intro
Already installed (kept as they are):$done_list"
        intro="$intro
Ticked 'update' lines copy the new files from this folder."
        tui_size
        ch=$(( $# / 3 + 11 )); [ "$ch" -gt "$TH" ] && ch=$TH
        tui_get picked --title ' Components ' --ok-label Next --cancel-label Quit --separate-output \
            --checklist "$intro" "$ch" 78 $(( $# / 3 )) "$@" || quit_unchanged
        V_COMPONENTS=
        for c in $ALL_COMPONENTS; do
            printf '%s\n' "$picked" | grep -qx "$c" && V_COMPONENTS="$V_COMPONENTS $c"
        done
        V_COMPONENTS=$(echo $V_COMPONENTS)
        if [ -z "$V_COMPONENTS" ]; then
            D --title ' Nothing selected ' --yesno 'Nothing is ticked, so nothing would change. Quit?' 7 60 && quit_unchanged
            continue
        fi
        if selected core && [ -e /etc/init.d/valkyrie-portal ] && ! selected console; then
            V_COMPONENTS="$V_COMPONENTS console"
            ok 'console is updated too: the existing sign-in page needs the new core.'
        fi
        problem=$(deps_problem)
        [ -z "$problem" ] && return 0
        D --title ' Missing part ' --msgbox "$problem" 7 70 || true
    done
}
tui_repo() {
    tui_get V_SOURCE --title ' Dashboard updates ' --ok-label Next --cancel-label Quit --default-item "$V_SOURCE" --menu \
"The dashboard pages update themselves from the deploy/homepage branch of a GitHub repository.

Whoever can change that branch decides what the dashboard pages run (as an unprivileged account)." 15 78 2 \
        public 'The public Valkyrie project (or another public repository)' \
        fork   'Your own private fork (read-only deploy key)' || quit_unchanged
    if [ "$V_SOURCE" = public ] && [ -z "$V_REPO" ]; then V_REPO=$UPSTREAM; fi
    while :; do
        if [ "$V_SOURCE" = public ]; then
            text="Public repository as owner/name (Enter keeps the Valkyrie project):"
        else
            text="Your private fork as owner/name, for example alice/valkyrie-homelab:"
        fi
        tui_get answer --title ' Repository ' --ok-label Next --cancel-label Quit --inputbox "$text" 9 74 "$V_REPO" || quit_unchanged
        if valid_repo "$answer"; then V_REPO=$answer; return 0; fi
        D --msgbox 'Use the form owner/name, for example alice/valkyrie-homelab.' 6 66 || true
    done
}
plan_text() {
    printf 'Hostname   %s  (https://%s.local)\n' "$V_HOST" "$V_HOST"
    printf 'Admin      %s\nLAN IP     %s\n' "$V_ADMIN" "$V_IP"
    if [ -n "$V_REPO" ]; then
        if [ "$V_SOURCE" = fork ]; then printf 'Updates    private fork %s (deploy key)\n' "$V_REPO"
        else printf 'Updates    public %s (HTTPS)\n' "$V_REPO"; fi
    fi
    printf '\n'
    for c in $ALL_COMPONENTS; do
        if selected "$c"; then
            if is_installed "$c"; then printf '  update   %-10s %s\n' "$c" "$(describe "$c")"
            else printf '  install  %-10s %s\n' "$c" "$(describe "$c")"; fi
        elif is_installed "$c"; then printf '  keep     %s\n' "$c"
        else printf '  skip     %s\n' "$c"
        fi
    done
    if [ -n "${RUN_IOMMU:-}" ]; then printf '\nIOMMU      %s\n' "$([ "$RUN_IOMMU" = yes ] && echo 'turn on if needed (after a reboot)' || echo 'leave as it is')"; fi
    return 0
}
# tui_run "Title" function: runs one part in a scrolling window; output also goes to $LOG.
tui_run() {
    tr_title=$1; shift
    tui_size
    printf '\n===== %s  %s\n' "$(date '+%F %T')" "$tr_title" >> "$LOG"
    {
        set +e
        ( set -e; IN_STEP=1; "$@" ) </dev/null
        echo $? > "$STAGE_ROOT/rc"
    } 2>&1 | tee -a "$LOG" | D --title " $tr_title " --progressbox "$TH" "$TW"
    [ "$(cat "$STAGE_ROOT/rc" 2>/dev/null)" = 0 ] && return 0
    tail -n 80 "$LOG" > "$STAGE_ROOT/tail"
    D --title " $tr_title failed " --exit-label 'Show summary' --textbox "$STAGE_ROOT/tail" "$TH" "$TW" || true
    clear
    tail -n 25 "$LOG" >&2
    printf '\n%s✗ %s failed. Full output: %s%s\n' "$R" "$tr_title" "$LOG" "$N" >&2
    say 'Fix the problem shown above, then run the installer again: finished parts are skipped.'
    exit 1
}

# -------------------------------------------------------------- pre-flight ---
step 'Pre-flight checks'
[ "$(id -u)" = 0 ] || die "Run as root from your admin account: doas sh $0"
[ -f /etc/alpine-release ] || die 'This installer only supports Alpine Linux.'

# Menus unless told otherwise, answering from a file, checking only, or not in a terminal.
if [ "$INTERACTIVE" = 1 ] && [ "$PLAIN" = 0 ] && [ "$CHECK_ONLY" = 0 ] && [ -t 1 ] && [ "${TERM:-dumb}" != dumb ]; then
    if ! command -v dialog >/dev/null 2>&1; then
        say "Adding Alpine's 'dialog' package for the installer menus…"
        apk add -q dialog >/dev/null 2>&1 || warn "Could not install 'dialog' (no network or repository?). Using plain questions instead."
    fi
    if command -v dialog >/dev/null 2>&1; then
        UI=tui; B=; G=; Y=; C=; N=
        BACKTITLE="Valkyrie installer - $(hostname) - Alpine $(cat /etc/alpine-release)"
        : >> "$LOG"; chmod 600 "$LOG"
    fi
fi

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

if [ "$UI" = tui ]; then
    tui_menu
    tui_answers
elif [ "$INTERACTIVE" = 1 ]; then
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
if [ "$UI" = tui ]; then
    tui_components
elif [ "$INTERACTIVE" = 1 ]; then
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
    if [ "$UI" = tui ]; then
        tui_repo
    elif [ "$INTERACTIVE" = 1 ]; then
        say
        say 'The dashboard pages update themselves from a GitHub repository:'
        say '  public  the public Valkyrie project (or another public repository), no key'
        say '  fork    your own private fork, with a read-only deploy key'
        ask V_SOURCE 'Updates from (public/fork)' "$V_SOURCE" valid_source 'Type public or fork.'
        [ -n "$V_REPO" ] || [ "$V_SOURCE" = fork ] || V_REPO=$UPSTREAM
        ask V_REPO 'GitHub repository as owner/name' "$V_REPO" valid_repo 'Use the form owner/name, e.g. alice/valkyrie-homelab.'
    fi
    valid_source "$V_SOURCE" || die "VALKYRIE_HOMEPAGE_SOURCE must be public or fork."
    valid_repo "$V_REPO" || die "Set VALKYRIE_REPO to a GitHub repository as owner/name (in the --config file), or run the installer in a terminal to be asked."
fi

problem=$(deps_problem)
[ -z "$problem" ] || die "$problem"
if selected core || selected console; then
    sh "$SRC/core/source-layout.sh" check "$SOURCE_ROOT" >/dev/null 2>&1 \
        || { sh "$SRC/core/source-layout.sh" check "$SOURCE_ROOT" || true; die 'Application source siblings are required. See alpine/README.md.'; }
fi

# Questions that the component scripts would otherwise ask halfway through.
LEGACY_OK=0
RUN_IOMMU=
if [ "$UI" = tui ]; then
    if selected core && legacy_present; then
        D --title ' Replace the old services? ' --yes-label Replace --no-label Quit --yesno \
"The old services (ports 9444-9447 and the old homepage launcher) are replaced.

Running VMs are shut down cleanly first. VM disks, files, Compose projects and homepage releases stay where they are.

If you are connected through the browser terminal, quit now and use SSH." 13 74 || quit_unchanged
        LEGACY_OK=1
    fi
    if selected vm && [ "$V_IOMMU" = ask ]; then
        if D --title ' IOMMU (PCI/GPU passthrough) ' --defaultno --yes-label 'Turn on' --no-label 'Leave off' --yesno \
"If IOMMU is off, the VM setup can add the kernel option to the boot USB (a backup of the changed files is kept). It takes effect after a reboot, and IOMMU must also be enabled in the BIOS/UEFI (VT-d or AMD-Vi).

Only needed to give a VM a whole PCI device such as a GPU. If unsure, leave it off: you can run the installer again later." 13 76
        then RUN_IOMMU=yes; else RUN_IOMMU=no; fi
    fi
fi

if [ "$UI" = tui ]; then
    tui_size
    text="$(plan_text)

Checks
$CHECKS"
    if [ -z "$V_COMPONENTS" ]; then D --title ' Nothing to do ' --no-collapse --msgbox "$text" 0 0 || true; clear; ok 'Nothing to do.'; exit 0; fi
    D --title ' Ready to install ' --no-collapse --yes-label Install --no-label Cancel --yesno "$text" 0 0 || quit_unchanged
else
    say
    say "${B}Plan${N}"
    plan_text | sed 's/^/  /'
    [ -n "$V_COMPONENTS" ] || { say; ok 'Nothing to do.'; exit 0; }
    if [ "$CHECK_ONLY" = 1 ]; then say; ok 'Checks passed. Nothing was changed (--check).'; exit 0; fi
    say
    confirm 'Continue?' y || die 'Cancelled. Nothing was changed.'
fi

# ---------------------------------------------------------------- staging ---
# Copy the component scripts and application sources to a private folder, so the
# source folder may change or disappear while installing.
STAGE_ROOT=$(mktemp -d /tmp/valkyrie-install.XXXXXX)
trap '[ -n "$STAGE_ROOT" ] && rm -rf "$STAGE_ROOT"' EXIT INT TERM
STAGE="$STAGE_ROOT/alpine"
mkdir "$STAGE"
cp -R "$SRC"/. "$STAGE"/
# Application sources stay siblings of alpine/ (the scripts find them at ../../).
sh "$STAGE/core/source-layout.sh" check "$SOURCE_ROOT" >/dev/null 2>&1 \
    && sh "$STAGE/core/source-layout.sh" stage "$SOURCE_ROOT" "$STAGE_ROOT"
find "$STAGE" -name 'test_*' -exec rm -f {} +
# The components read this server's values from the environment (below) and, when they
# run later, from the saved settings file. Nothing in the copied files is rewritten.
export VALKYRIE_HOSTNAME="$V_HOST" VALKYRIE_ADMIN="$V_ADMIN" VALKYRIE_IP="$V_IP" VALKYRIE_REPO="$V_REPO"
ok 'Prepared installation files for this server'

save_config() {
    mkdir -p /etc/valkyrie
    cat > "$SAVED_CONF" <<EOF
# Written by alpine/install.sh. Re-run the installer to change components.
VALKYRIE_HOSTNAME=$V_HOST
VALKYRIE_ADMIN=$V_ADMIN
VALKYRIE_IP=$V_IP
VALKYRIE_REPO=$V_REPO
VALKYRIE_HOMEPAGE_SOURCE=$V_SOURCE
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
        [ "$LEGACY_OK" = 1 ] || confirm 'Replace the old services?' y || die 'Cancelled before any change to the services.'
    fi
    sh "$STAGE/core/setup.sh"
    ok 'System agent and Backend API running (private sockets only).'
}

deploy_key_works() {
    GIT_SSH_COMMAND="ssh -F /dev/null -i /etc/valkyrie-host/deploy_key -o BatchMode=yes -o IdentitiesOnly=yes -o UserKnownHostsFile=/etc/valkyrie-host/known_hosts -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519 -o ConnectTimeout=10" \
        git ls-remote --exit-code "git@github.com:$V_REPO.git" refs/heads/deploy/homepage >/dev/null 2>&1
}

homepage_prepare() {
    step 'Homepage (dashboard pages from your private fork)'
    sh "$STAGE/homepage/setup.sh"
}
homepage_public() {
    step "Homepage (dashboard pages from https://github.com/$V_REPO)"
    sh "$STAGE/homepage/setup.sh" public
    homepage_wait
}
homepage_finish() {
    ok 'GitHub accepts the deploy key'
    sh "$STAGE/homepage/setup.sh" enable
    homepage_wait
}
homepage_wait() {
    say 'Waiting for the homepage (the first download can take a minute)…'
    i=0
    until wget -q -O /dev/null http://127.0.0.1/ 2>/dev/null; do
        i=$((i+1))
        [ "$i" -lt 60 ] || { warn 'No healthy release yet. Watch: doas tail -f /var/log/valkyrie-home.log'; return 0; }
        sleep 3
    done
    ok 'Homepage running (on the server only; open it through the console)'
}
key_steps() {
    say "  1. Open https://github.com/$V_REPO/settings/keys and choose 'Add deploy key'."
    say "  2. Title: $V_HOST-readonly. Paste the key below. Leave 'Allow write access' OFF."
    say "  3. Make sure the Homepage workflow has run once on master, so the deploy/homepage branch exists:"
    say "     https://github.com/$V_REPO/actions/workflows/homepage.yml  (Run workflow)"
}
install_homepage() {
    if [ "$V_SOURCE" = public ]; then homepage_public; return; fi
    homepage_prepare
    until deploy_key_works; do
        say
        say "${B}Connect this server to your fork (one time):${N}"
        key_steps
        if [ "$INTERACTIVE" = 0 ] || [ "$ASSUME_YES" = 1 ]; then
            die 'Deploy key not accepted yet. Finish the steps above, then run the same command again.'
        fi
        printf 'Press Enter when done (or type q to stop and continue later): '
        read -r reply || reply=q
        [ "$reply" = q ] && die 'Stopped. Run the installer again after adding the deploy key.'
        deploy_key_works || warn 'GitHub still refuses the key or deploy/homepage does not exist yet.'
    done
    homepage_finish
}
# Menu mode: the key is shown on the plain screen so it can be selected and copied whole.
tui_deploy_key() {
    D --infobox 'Checking whether GitHub accepts the deploy key of this server...' 3 70 || true
    deploy_key_works && return 0
    while :; do
        clear
        say "${B}Connect this server to your fork (one time)${N}"
        say
        key_steps
        say
        say 'Deploy key (one line; select and copy it):'
        say
        cat /etc/valkyrie-host/deploy_key.pub
        say
        printf 'Press Enter when done to check, or type q and Enter to stop and continue later: '
        read -r reply </dev/tty || reply=q
        [ "$reply" = q ] && { say; say 'Stopped. Run the installer again after adding the deploy key; finished parts are skipped.'; exit 1; }
        D --infobox 'Checking with GitHub...' 3 40 || true
        deploy_key_works && return 0
        D --title ' Not yet ' --msgbox 'GitHub still refuses the key, or the deploy/homepage branch does not exist yet. Check the three steps and try again.' 8 66 || true
    done
}

install_console() {
    step 'Console: HTTPS sign-in'
    sh "$STAGE/console/setup.sh"
    ok "Console ready: https://$V_HOST.local/"
}

install_vm() {
    step 'Virtual machines: host packages and checks'
    iommu=${RUN_IOMMU:-$V_IOMMU}
    { [ "$INTERACTIVE" = 0 ] || [ "$UI" = tui ]; } && [ "$iommu" = ask ] && iommu=no
    VALKYRIE_IOMMU=$iommu sh "$STAGE/vm/setup.sh"
    ok "Virtual machines ready: https://$V_HOST.local/#vms"
}

if [ "$UI" = tui ]; then
    total=$(echo $V_COMPONENTS | wc -w); n=0
    printf '\n===== %s  Valkyrie install: %s\n' "$(date '+%F %T')" "$V_COMPONENTS" >> "$LOG"
    for c in $ALL_COMPONENTS; do
        selected "$c" || continue
        n=$((n+1))
        if [ "$c" = homepage ] && [ "$V_SOURCE" = public ]; then
            tui_run "Installing homepage ($n of $total)" homepage_public
        elif [ "$c" = homepage ]; then
            tui_run "Installing homepage ($n of $total)" homepage_prepare
            tui_deploy_key
            tui_run "Starting homepage ($n of $total)" homepage_finish
        else
            tui_run "Installing $c ($n of $total)" "install_$c"
        fi
        save_config "$(installed_list)"
        persist >>"$LOG" 2>&1 || true
    done
else
    for c in $ALL_COMPONENTS; do
        if selected "$c"; then
            "install_$c"
            save_config "$(installed_list)"
            persist >/dev/null 2>&1 || true
        fi
    done
fi

# ---------------------------------------------------------------- summary ---
summary() {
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
    [ "$UI" = tui ] && say "Installation log: $LOG"
    say "Finally, test that everything comes back after a restart:  doas reboot"
}
if [ "$UI" = tui ]; then
    tui_size
    clear
    D --title ' Done ' --no-collapse --msgbox "$(summary)

(This summary stays on the screen after you press OK.)" 0 0 || true
    clear
    say 'Valkyrie installer: done'
    say
    summary
else
    step 'Done'
    summary
fi
