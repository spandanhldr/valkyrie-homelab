#!/bin/sh
# Development test (CI): on a throwaway Alpine container, start libvirtd configured like
# vm/setup.sh and boot a UEFI + Secure Boot + TPM 2.0 VM (emulated) whose TPM state lives
# in its own folder, as the system agent sets it up. Never run this on the server.
#   docker run --rm --privileged -v "$PWD:/src:ro" alpine:3.25 sh /src/alpine/vm/test-libvirt.sh
set -eu
[ -f /.dockerenv ] || { echo 'Run inside a throwaway container only.'; exit 1; }
pkgs=$(sed -n 's/^VM_PACKAGES="\(.*\)"$/\1/p; s/^VM_OPTIONAL="\(.*\)"$/\1/p' /src/alpine/vm/setup.sh | tr '\n' ' ')
# shellcheck disable=SC2086
apk add --no-cache -q $pkgs
getent group kvm >/dev/null || addgroup -S kvm
getent group qemu >/dev/null || addgroup -S qemu
id qemu >/dev/null 2>&1 || adduser -S -D -H -h /var/lib/qemu -s /sbin/nologin -G qemu qemu
ls -ld /var/lib/swtpm-localca 2>/dev/null || echo 'no /var/lib/swtpm-localca'
id tss 2>/dev/null || echo 'no tss user'
# Same as vm/setup.sh and the agent (fixLocalCA in internal/vm/manager.go).
printf 'user = "qemu"\ngroup = "qemu"\nswtpm_user = "qemu"\nswtpm_group = "qemu"\n' >> /etc/libvirt/qemu.conf
# Container only: libvirt cannot create cgroups inside Docker.
echo 'cgroup_controllers = [ ]' >> /etc/libvirt/qemu.conf
mkdir -p /var/lib/swtpm-localca
chown -R qemu:qemu /var/lib/swtpm-localca
chmod 750 /var/lib/swtpm-localca
mkdir -p /run/libvirt
virtlogd -d
libvirtd -d
i=0
until virsh -q -c qemu:///system version >/dev/null 2>&1; do i=$((i+1)); [ "$i" -lt 30 ] || { echo 'libvirtd did not start'; exit 1; }; sleep 1; done
virsh -q -c qemu:///system version
code=/usr/share/OVMF/OVMF_CODE.secboot.fd vars=/usr/share/OVMF/OVMF_VARS.secboot.fd
[ -f "$code" ] || { code=/usr/share/OVMF/OVMF_CODE.fd; vars=/usr/share/OVMF/OVMF_VARS.fd; }
dir=/mnt/data/valkyrie-vms/t
mkdir -p "$dir/tpm"
chmod 711 /mnt/data /mnt/data/valkyrie-vms "$dir" "$dir/tpm"
qemu-img create -q -f qcow2 "$dir/disk.qcow2" 64M
cat > /tmp/t.xml <<EOF
<domain type='qemu'>
  <name>t</name>
  <memory unit='MiB'>256</memory>
  <vcpu>1</vcpu>
  <os><type arch='x86_64' machine='q35'>hvm</type>
    <loader readonly='yes' type='pflash' secure='yes'>$code</loader>
    <nvram template='$vars'>$dir/nvram.fd</nvram></os>
  <features><acpi/><apic/><smm state='on'/></features>
  <cpu mode='maximum'/>
  <devices>
    <disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='$dir/disk.qcow2'/><target dev='sda' bus='sata'/></disk>
    <tpm model='tpm-crb'><backend type='emulator' version='2.0'><source type='dir' path='$dir/tpm/tpm2'/></backend></tpm>
    <graphics type='vnc'><listen type='socket'/></graphics>
  </devices>
</domain>
EOF
virsh -q -c qemu:///system define /tmp/t.xml
supported=0
if virsh -q -c qemu:///system dumpxml t | grep -q "<source type='dir' path='$dir/tpm/tpm2'/>"; then
    echo "ok: libvirt keeps the TPM state folder (<source type='dir'>)"; supported=1
else
    echo "note: this libvirt ignores <source type='dir'>; the agent uses a link instead"
fi
virsh -q -c qemu:///system start t || { tail -5 /var/log/swtpm/libvirt/qemu/t-swtpm.log 2>/dev/null; tail -5 /var/log/libvirt/qemu/t.log; exit 1; }
sleep 3
virsh -q -c qemu:///system domstate t | grep -q running
ls -la "$dir/tpm/tpm2" 2>/dev/null || ls -la "/var/lib/libvirt/swtpm/"*/tpm2
if [ "$supported" = 1 ]; then
    test -n "$(ls "$dir/tpm/tpm2" 2>/dev/null)" || { echo 'FAILED: no TPM state in the VM folder'; exit 1; }
    echo "ok: TPM state written to the VM folder"
fi
virsh -q -c qemu:///system destroy t
echo 'ok: UEFI + Secure Boot + TPM VM started and stopped'
