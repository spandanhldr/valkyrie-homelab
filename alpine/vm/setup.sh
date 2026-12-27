#!/bin/sh
# Prepare the host for virtual machines: libvirt with QEMU, UEFI firmware, TPM, noVNC, KVM
# and optional IOMMU. libvirtd runs the VMs; the system agent (component "core") manages
# them, their networks and firewall. Run by install.sh (component "vm") as root.
#
#   VALKYRIE_IOMMU=ask|yes|no   enable IOMMU kernel options on the boot USB (default: ask)
set -eu
cd "$(dirname "$0")"
umask 022
usb=/media/usb
. ../settings.sh
need_settings host
archive=$ARCHIVE
iommu_mode=${VALKYRIE_IOMMU:-ask}
# Checked against Alpine by the backend workflow (alpine-dependencies job).
# Alpine splits QEMU devices into packages: the display cards the hardware editor offers
# (virtio, virtio-vga, QXL) and USB passthrough/redirection are not in qemu-system-x86_64.
VM_PACKAGES="libvirt-daemon libvirt-daemon-openrc libvirt-qemu libvirt-common-drivers libvirt-client qemu-system-x86_64 qemu-img qemu-hw-display-virtio-gpu qemu-hw-display-virtio-gpu-pci qemu-hw-display-virtio-vga qemu-hw-display-qxl qemu-hw-usb-host qemu-hw-usb-redirect dnsmasq iproute2 iptables ip6tables ebtables"
VM_OPTIONAL="ovmf swtpm novnc pciutils hwdata-pci"

say()  { printf '%s\n' "$*"; }
warn() { printf '  ! %s\n' "$*" >&2; }
die()  { printf '✗ %s\n' "$*" >&2; exit 1; }

[ "$(id -u)" = 0 ] || die 'Run with doas.'
[ -s "$archive" ] || die "Boot archive $archive missing."
[ -x /etc/valkyrie-agent/agent ] || die 'Install the core component first.'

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
        # Nested virtualization: guests may run their own VMs (Hyper-V, WSL 2, nested KVM).
        mkdir -p /etc/modprobe.d
        echo "options $kmod nested=1" > /etc/modprobe.d/valkyrie-kvm.conf
        case "$(cat "/sys/module/$kmod/parameters/nested" 2>/dev/null)" in
            Y|1) say '  ✓ Nested virtualization on' ;;
            *)   if [ -z "$(virsh -q -c qemu:///system list --name 2>/dev/null)" ] && modprobe -r "$kmod" 2>/dev/null && modprobe "$kmod"; then
                     say '  ✓ Nested virtualization on'
                 else
                     say '  Nested virtualization turns on after the next reboot (VMs are running now).'
                 fi ;;
        esac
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
say '--- Installing libvirt, QEMU and helpers'
# shellcheck disable=SC2086
apk add $VM_PACKAGES
for p in $VM_OPTIONAL; do
    apk add "$p" || case "$p" in
        ovmf)  warn 'Package ovmf unavailable: UEFI and Windows VMs are disabled.' ;;
        swtpm) warn 'Package swtpm unavailable: VMs get no TPM 2.0 (Windows 11 setup then needs the bypass in docs/07-virtual-machines.md).' ;;
        novnc) warn 'Package novnc unavailable: the browser console is disabled.' ;;
        *)     warn "Package $p unavailable: device names on the passthrough list are shown as IDs." ;;
    esac
done
# dnsmasq is started by libvirt (NAT and internal networks) and the agent (routed VMs).
rc-update del dnsmasq default 2>/dev/null || true

# QEMU runs as the unprivileged qemu user (group kvm for /dev/kvm); so does the TPM emulator.
getent group kvm >/dev/null || addgroup -S kvm
getent group qemu >/dev/null || addgroup -S qemu
id qemu >/dev/null 2>&1 || adduser -S -D -H -h /var/lib/qemu -s /sbin/nologin -G qemu qemu
addgroup qemu kvm 2>/dev/null || true
conf=/etc/libvirt/qemu.conf
[ -f "$conf" ] || die "$conf is missing: the libvirt-qemu package did not install correctly."
# The TPM emulator runs as qemu too. It must write swtpm's certificate authority folder
# /var/lib/swtpm-localca (root's on Alpine and in RAM): the agent hands it over before
# every TPM VM starts; this does it once now.
tpm_user=qemu
tpm_group=qemu
mkdir -p /var/lib/swtpm-localca
chown -R "$tpm_user:$tpm_group" /var/lib/swtpm-localca
chmod 750 /var/lib/swtpm-localca
awk '/^# valkyrie: begin/{skip=1} !skip{print} /^# valkyrie: end/{skip=0}' "$conf" > "$conf.new"
cat >> "$conf.new" <<CONF
# valkyrie: begin (vm/setup.sh; replaced on every run)
user = "qemu"
group = "qemu"
swtpm_user = "$tpm_user"
swtpm_group = "$tpm_group"
# valkyrie: end
CONF
mv "$conf.new" "$conf"
for svc in virtlogd libvirtd; do
    [ -x "/etc/init.d/$svc" ] && rc-update add "$svc" default
done
# QEMU modules may have been added: let libvirt probe QEMU again (running VMs keep running).
rm -rf /var/cache/libvirt/qemu/capabilities
rc-service libvirtd restart >/dev/null 2>&1 || rc-service libvirtd start
i=0
until virsh -q -c qemu:///system version >/dev/null 2>&1; do
    i=$((i+1)); [ "$i" -lt 30 ] || die 'libvirtd did not start. Check: doas tail /var/log/libvirt/libvirtd.log'
    sleep 1
done
say "  ✓ libvirt $(virsh -q -c qemu:///system version 2>/dev/null | awk '/library: libvirt/{print $NF; exit}') running"

# PCI passthrough: libvirt hands devices to vfio-pci when a VM starts.
if iommu_active; then
    for mod in vfio vfio_pci vfio_iommu_type1; do
        modprobe "$mod" 2>/dev/null && { grep -qx "$mod" /etc/modules 2>/dev/null || echo "$mod" >> /etc/modules; }
    done
fi

# VMs from the earlier QEMU-only manager (vm.json) are not converted.
for old in /mnt/*/valkyrie-vms/*/vm.json; do
    [ -f "$old" ] || continue
    [ -f "$(dirname "$old")/domain.xml" ] && continue
    warn "Old VM not used by libvirt: $(dirname "$old") (see docs/07-virtual-machines.md, Upgrading)"
done

# -------------------------------------------------------------------- save ---
for path in /etc/modules /etc/modprobe.d /etc/passwd /etc/group /etc/shadow /etc/libvirt; do
    [ -e "$path" ] && lbu include "$path"
done
apk cache sync || warn 'apk cache sync failed'
lbu commit
sync
# The agent notices libvirt on its next request; restarting it now also creates the VM
# networks (it leaves running VMs alone).
rc-service valkyrie-agent restart >/dev/null 2>&1 || true
say "  ✓ Virtual machines ready: https://$FQDN/#vms"
