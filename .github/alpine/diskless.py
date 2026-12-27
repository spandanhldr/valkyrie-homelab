#!/usr/bin/env python3
"""Boot diskless Alpine from a (virtual) USB stick in QEMU and test Valkyrie on it.

Run by the "Alpine 3.25" workflow on a GitHub runner with KVM. Same steps as on a real
server (docs/01-alpine-install.md), typed on the serial console:

  boot 1  Alpine from the USB, no saved configuration: setup-alpine in diskless mode,
          configuration (lbu) and package cache on the USB, user admin.
  boot 2  The saved configuration comes back. get.sh downloads this commit and the
          installer installs every component; verify.py install signs in to the dashboard,
          formats the data disk, installs a Compose project with restore, a share and a VM.
  boot 3  verify.py reboot: services, mounts, the Compose project (pulled again into RAM),
          the share and the VM must all have come back.

    python3 diskless.py <isoroot> <usb.img> <data.img> <owner/repo> <commit>
"""
import os
import re
import sys
import time

import pexpect

ISO, USB, DATA, REPO, SHA = sys.argv[1:6]
DATA2 = os.path.join(os.path.dirname(DATA) or ".", "data2.img")  # second data disk (vdb): disk migration
PASSWORD = "Valkyrie-CI-" + SHA[:8]
PROMPT = "CI-READY> "


def kernel_args():
    """The ISO's own boot line (modloop, modules), with the serial console."""
    for cfg in ("boot/syslinux/syslinux.cfg", "boot/grub/grub.cfg"):
        path = os.path.join(ISO, cfg)
        if not os.path.exists(path):
            continue
        for line in open(path):
            m = re.match(r"\s*(?:APPEND|linux\s+\S+)\s+(.*)", line, re.I)
            if m and "modules=" in m.group(1):
                args = [a for a in m.group(1).split() if not a.startswith(("console=", "initrd=")) and a != "quiet"]
                return " ".join(args + ["console=ttyS0,115200"])
    sys.exit("No boot line found in the ISO")


def flavor():
    for name in sorted(os.listdir(os.path.join(ISO, "boot"))):
        if name.startswith("vmlinuz-"):
            return name[len("vmlinuz-"):]
    sys.exit("No kernel in the ISO")


fl = flavor()
qemu = ["qemu-system-x86_64", "-enable-kvm", "-cpu", "host", "-m", "6144", "-smp", "3", "-nographic",
        "-kernel", f"{ISO}/boot/vmlinuz-{fl}", "-initrd", f"{ISO}/boot/initramfs-{fl}", "-append", kernel_args(),
        "-device", "qemu-xhci",
        "-drive", f"if=none,id=usb,format=raw,file={USB}", "-device", "usb-storage,drive=usb,removable=on",
        "-drive", f"if=virtio,format=raw,file={DATA}",
        *(["-drive", f"if=virtio,format=raw,file={DATA2}"] if os.path.exists(DATA2) else []),
        "-netdev", "user,id=n0,ipv4=on,ipv6=on,ipv6-net=fd00:ca1::/64", "-device", "virtio-net-pci,netdev=n0"]
print("QEMU:", " ".join(qemu), flush=True)
vm = pexpect.spawn(qemu[0], qemu[1:], encoding="utf-8", codec_errors="replace", timeout=900, maxread=65536)
vm.logfile_read = sys.stdout


def login(boot):
    print(f"\n========== boot {boot}: waiting for the login prompt ==========", flush=True)
    vm.expect(r"login: ", timeout=600)
    time.sleep(2)
    vm.sendline("root")
    i = vm.expect([r"Password: ", r"[#$] "], timeout=60)
    if i == 0:
        vm.sendline("")
        vm.expect(r"[#$] ", timeout=60)
    vm.sendline(f"export PS1='{PROMPT}'; stty cols 250 rows 50")
    vm.expect_exact(PROMPT)


def run(cmd, timeout=900, check=True, answers=None):
    """Run a shell command; answer known questions; return its exit code."""
    vm.sendline(cmd + '\necho "CI-RC=$?"')  # own line: a heredoc's EOF must stand alone
    patterns = [r"CI-RC=(\d+)"] + [a[0] for a in (answers or [])]
    while True:
        i = vm.expect(patterns, timeout=timeout)
        if i == 0:
            rc = int(vm.match.group(1))
            vm.expect_exact(PROMPT, timeout=60)
            if check and rc != 0:
                fail(f"command failed ({rc}): {cmd}")
            return rc
        vm.sendline(answers[i - 1][1])


def fetch(url, dest):
    """Download from GitHub inside the VM, trying again: a brand-new commit can take a moment
    to reach raw.githubusercontent.com, and the VM's network sometimes drops a request."""
    run(f"for i in 1 2 3 4 5 6; do wget -qO {dest} {url} && break; echo \"download failed, trying again ($i)\"; sleep 10; done; test -s {dest}")


def fail(msg):
    print(f"\n\n✗ {msg}\n", flush=True)
    for cmd in ("tail -n 80 /root/install.log", "tail -n 80 /var/log/valkyrie-agent.log", "tail -n 40 /var/log/valkyrie-api.log",
                "rc-status", "mount", "dmesg | tail -n 30"):
        try:
            vm.sendline(cmd + '; echo "CI-RC=$?"')
            vm.expect(r"CI-RC=\d+", timeout=60)
        except (pexpect.TIMEOUT, pexpect.EOF):
            break
    vm.terminate(force=True)
    sys.exit(1)


# ------------------------------------------------------------------ boot 1 ---
login(1)
run("cat /etc/alpine-release; mount | grep -E ' /media/| / '; ls /media")
run("""cat > /tmp/answers <<'EOF'
KEYMAPOPTS=none
HOSTNAMEOPTS=valkyrie
INTERFACESOPTS="auto lo
iface lo inet loopback

auto eth0
iface eth0 inet dhcp
"
DNSOPTS=none
TIMEZONEOPTS="UTC"
PROXYOPTS=none
APKREPOSOPTS="-1 -c"
USEROPTS="-a -u -g audio,video,netdev admin"
USERSSHKEY=none
SSHDOPTS=openssh
NTPOPTS=busybox
DISKOPTS=none
LBUOPTS=usb
APKCACHEOPTS=/media/usb/cache
EOF""")
setup_answers = [
    (r"(New password|Retype password|Re-enter new password|Password for admin)[^:\n]*: ", PASSWORD),
    (r"Which disk\(s\) would you like to use\?[^\n]*\] ", "none"),
    (r"Enter where to store configs[^\n]*\] ", "usb"),
    (r"Enter apk cache directory[^\n]*\] ", "/media/usb/cache"),
    (r"\[y/n\] |\(y/n\) ", "y"),
]
run("setup-alpine -e -f /tmp/answers", timeout=900, answers=setup_answers)
run(f"echo 'admin:{PASSWORD}' | chpasswd && lbu commit && ls -l /media/usb/*.apkovl.tar.gz && ls /media/usb/cache | head")
vm.sendline("reboot")

# ------------------------------------------------------------------ boot 2 ---
login(2)
run("hostname; ip -4 addr show eth0 | grep inet; mount | grep /media/usb; id admin")
fetch(f"https://raw.githubusercontent.com/{REPO}/{SHA}/get.sh", "/tmp/get.sh")
run("""cat > /root/ci.conf <<'EOF'
VALKYRIE_HOSTNAME=valkyrie
VALKYRIE_ADMIN=admin
VALKYRIE_COMPONENTS="base docker core homepage console vm shares"
VALKYRIE_IOMMU=no
EOF""")
print("\n========== installing Valkyrie (output in /root/install.log) ==========", flush=True)
rc = run(f"VALKYRIE_SOURCE_REPO={REPO} VALKYRIE_REF={SHA} sh /tmp/get.sh --config /root/ci.conf --yes --plain "
         "> /root/install.log 2>&1", timeout=2400, check=False)
run("tail -n 40 /root/install.log", check=False)
if rc != 0:
    fail(f"the installer exited with {rc}")
run(f"python3 /tmp/valkyrie-source/.github/alpine/verify.py install '{PASSWORD}'", timeout=2400)
vm.sendline("reboot")

# ------------------------------------------------------------------ boot 3 ---
login(3)
fetch(f"https://raw.githubusercontent.com/{REPO}/{SHA}/.github/alpine/verify.py", "/tmp/verify.py")
run(f"python3 /tmp/verify.py reboot '{PASSWORD}'", timeout=2400)
print("\n✓ Diskless Alpine: install, use and reboot passed.", flush=True)
vm.sendline("poweroff")
try:
    vm.expect(pexpect.EOF, timeout=120)
except pexpect.TIMEOUT:
    vm.terminate(force=True)
