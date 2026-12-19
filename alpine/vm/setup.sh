#!/bin/sh
# Install the Valkyrie VM manager (QEMU/KVM, port 9446). Run by install.sh (component "vm")
# from its prepared copy, as root over SSH. Requires the secure console (component "console").
#
#   VALKYRIE_IOMMU=ask|yes|no   enable IOMMU kernel options on the boot USB (default: ask)
set -eu
cd "$(dirname "$0")"
SOURCES="$(pwd)/../../backend/virtualization"
for f in vmd.py index.html; do test -f "$SOURCES/$f" || { echo "Missing $SOURCES/$f; copy the matching backend/ beside alpine/."; exit 1; }; done
umask 022
dir=/etc/valkyrie-vm
svc=/etc/init.d/valkyrie-vm
usb=/media/usb
archive=$usb/valkyrie.apkovl.tar.gz
iommu_mode=${VALKYRIE_IOMMU:-ask}

say()  { printf '%s\n' "$*"; }
warn() { printf '  ! %s\n' "$*" >&2; }
die()  { printf '✗ %s\n' "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die 'Run with doas.'
[ -s "$archive" ] || die "Boot archive $archive missing."
for f in /etc/valkyrie-install/cert.pem /etc/valkyrie-install/key.pem /etc/valkyrie-install/ip /etc/valkyrie-install/auth.py; do
    [ -s "$f" ] || die "Secure console not installed ($f missing). Install the console component first."
done

# ------------------------------------------------------------ virtualization ---
say '--- Checking CPU virtualization (VT-x / AMD-V)'
vendor=$(awk -F': ' '/^vendor_id/{print $2; exit}' /proc/cpuinfo)
case "$vendor" in
    GenuineIntel) kmod=kvm_intel; feature='Intel Virtualization Technology (VT-x)'; iommu_opt='intel_iommu=on iommu=pt'; iommu_bios='VT-d' ;;
    AuthenticAMD) kmod=kvm_amd;   feature='SVM Mode (AMD-V)';                       iommu_opt='amd_iommu=on iommu=pt';   iommu_bios='IOMMU / AMD-Vi' ;;
    *) kmod=; feature='hardware virtualization'; iommu_opt=; iommu_bios='IOMMU' ;;
esac
kvm_ok=0
if grep -Eqw 'vmx|svm' /proc/cpuinfo && [ -n "$kmod" ]; then
    if modprobe "$kmod" 2>/dev/null && [ -c /dev/kvm ]; then
        kvm_ok=1
        grep -qx "$kmod" /etc/modules 2>/dev/null || echo "$kmod" >> /etc/modules
        grep -qx vhost_net /etc/modules 2>/dev/null || { modprobe vhost_net 2>/dev/null && echo vhost_net >> /etc/modules; } || true
        grep -qx tun /etc/modules 2>/dev/null || { modprobe tun 2>/dev/null && echo tun >> /etc/modules; } || true
        say "  ✓ KVM ready ($kmod loaded and set to load at boot)"
    elif dmesg 2>/dev/null | grep -qi 'disabled by bios'; then
        warn "The CPU supports virtualization but the BIOS/UEFI has it switched off."
    else
        warn "$kmod could not be loaded: $(dmesg 2>/dev/null | grep -i kvm | tail -n 1)"
    fi
else
    warn 'The CPU does not report hardware virtualization. It is either unsupported or disabled in the BIOS/UEFI.'
fi
if [ "$kvm_ok" = 0 ]; then
    say "  VMs will still work using software emulation, but 10-50x slower. To enable KVM:"
    say "    1. Reboot and open the firmware setup (usually Del, F2 or F10 at power-on)."
    say "    2. Enable '$feature' (often under Advanced > CPU Configuration)."
    say "    3. Save, boot Valkyrie and run the installer again."
    say "  This switch lives in the firmware and cannot be changed safely from Linux."
fi

# --------------------------------------------------------------------- IOMMU ---
iommu_active() { [ -d /sys/class/iommu ] && [ -n "$(ls -A /sys/class/iommu 2>/dev/null)" ]; }
boot_configs() {
    for f in "$usb/boot/syslinux/syslinux.cfg" "$usb/boot/extlinux/extlinux.conf" "$usb/syslinux.cfg" \
             "$usb/boot/grub/grub.cfg" "$usb/efi/boot/grub.cfg" "$usb/EFI/BOOT/grub.cfg"; do
        [ -f "$f" ] && echo "$f"
    done
    return 0
}
enable_iommu() {
    configs=$(boot_configs)
    [ -n "$configs" ] || { warn 'No syslinux/grub configuration found on the boot USB; IOMMU not changed.'; return 0; }
    mount -o remount,rw "$usb"
    stamp=$(date +%Y%m%d-%H%M%S)
    changed=0
    for f in $configs; do
        if grep -Eqi '^[[:space:]]*(append|linux)[[:space:]]' "$f" && ! grep -q "${iommu_opt%% *}" "$f"; then
            cp -p "$f" "$f.valkyrie-backup-$stamp"
            # Append only to kernel lines: syslinux "APPEND ..." and grub "linux /boot/vmlinuz ...".
            awk -v opt="$iommu_opt" '
                tolower($1)=="append" || $1=="linux" { sub(/[[:space:]]*$/, ""); print $0 " " opt; next }
                { print }' "$f.valkyrie-backup-$stamp" > "$f.new"
            [ "$(wc -l < "$f.new")" = "$(wc -l < "$f")" ] || { rm -f "$f.new"; die "Unexpected result editing $f; nothing changed."; }
            say "--- Changes to $f:"
            diff "$f.valkyrie-backup-$stamp" "$f.new" || true
            mv "$f.new" "$f"
            changed=1
            say "  Backup: $f.valkyrie-backup-$stamp"
        fi
    done
    sync
    if [ "$changed" = 1 ]; then
        say "  ✓ IOMMU options added. They take effect after the next reboot."
        say "    Also enable '$iommu_bios' in the BIOS/UEFI. If the server ever fails to boot, put the USB in"
        say "    another computer and copy the .valkyrie-backup-$stamp file(s) back over the edited file(s)."
    else
        say '  IOMMU options are already present in the boot configuration.'
    fi
}
say '--- Checking IOMMU (needed later for PCI/GPU passthrough)'
if iommu_active; then
    say '  ✓ IOMMU is active'
elif [ -z "$iommu_opt" ]; then
    warn 'Unknown CPU vendor; IOMMU not configured.'
elif grep -q "${iommu_opt%% *}" /proc/cmdline; then
    warn "Kernel option ${iommu_opt%% *} is set but no IOMMU appeared: enable '$iommu_bios' in the BIOS/UEFI."
else
    say "  IOMMU is off. Enabling it adds '$iommu_opt' to the kernel command line on the boot USB."
    case "$iommu_mode" in
        yes) enable_iommu ;;
        no)  say '  Skipped (VALKYRIE_IOMMU=no).' ;;
        *)   if [ -t 0 ]; then
                 printf '  Enable IOMMU at next boot (a backup of the boot files is kept)? [y/N] '
                 read -r reply || reply=
                 case "$reply" in [Yy]*) enable_iommu ;; *) say '  Skipped. Re-run the installer to enable it later.' ;; esac
             else
                 say '  Skipped (no terminal). Set VALKYRIE_IOMMU=yes in the config to enable it.'
             fi ;;
    esac
fi

# ----------------------------------------------------------------- packages ---
say '--- Installing QEMU and helpers'
apk add qemu-system-x86_64 qemu-img dnsmasq iproute2 iptables python3
apk add ovmf   || warn 'Package ovmf unavailable: UEFI and Windows VMs are disabled.'
apk add swtpm  || warn 'Package swtpm unavailable: VMs get no TPM 2.0 (Windows 11 setup then needs the bypass in vm/README.md).'
apk add novnc  || warn 'Package novnc unavailable: the browser console is disabled.'
# dnsmasq is only started per VM by the manager; keep the system service off.
rc-update del dnsmasq default 2>/dev/null || true
if ! id valvm >/dev/null 2>&1; then
    adduser -S -D -H -h /nonexistent -s /sbin/nologin valvm
fi

# ---------------------------------------------------------------- service ---
say '--- Installing the VM manager service'
if [ -e "$svc" ]; then rc-service valkyrie-vm stop || true; fi
mkdir -p "$dir"
chmod 700 "$dir"
for f in vmd.py index.html; do
    cp "$SOURCES/$f" "$dir/$f"
    chmod 600 "$dir/$f"
done
cp openrc "$svc"
chmod 755 "$svc"
rc-update add valkyrie-vm default
rc-service valkyrie-vm start
sleep 2
rc-service valkyrie-vm status
for path in "$dir/vmd.py" "$dir/index.html" "$svc" /etc/runlevels/default/valkyrie-vm /etc/modules /etc/passwd /etc/group /etc/shadow; do
    [ -e "$path" ] && lbu include "$path"
done
apk cache sync || warn 'apk cache sync failed'
lbu commit
sync
saved=$(tar -tzf "$archive")
for path in "$dir/vmd.py" "$svc" /etc/runlevels/default/valkyrie-vm; do
    echo "$saved" | grep -Fq "${path#/}" || die "Boot archive missing $path. Check lbu before reboot."
done
say "  ✓ VM manager running: https://valkyrie.local:9446/ (also in the dashboard sidebar)"

