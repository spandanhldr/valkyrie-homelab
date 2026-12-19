# Virtual machines (QEMU/KVM)

[Home](../../README.md) · [Installer](../README.md) · [Operations](../../docs/05-operations.md)

Valkyrie runs full virtual machines next to Docker containers, like Unraid's VM tab or Proxmox. You create a VM from an installer ISO, install the OS through a console in your browser, and the dashboard shows running VMs on its overview page.

- **Open:** dashboard sidebar → **Virtual machines** (`https://<hostname>.local/#vms`), or directly at `https://<hostname>.local:9446/`.
- **Engine:** QEMU with KVM hardware acceleration, falling back to (slow) software emulation when VT-x/AMD-V is off.
- **Storage:** VM disks (qcow2, thin-provisioned) and ISOs on the SSD (persistent) or in RAM (throwaway test VMs).
- **Networking, chosen per VM:** NAT with port forwards, a bridge on Ethernet, or a routed LAN IP that also works over Wi-Fi.
- **Windows 10/11 ready:** a Windows profile with UEFI, Secure Boot, TPM 2.0 and devices whose drivers ship with Windows.

## Contents

- [Install](#install)
- [CPU virtualization (VT-x / AMD-V) and IOMMU](#cpu-virtualization-vt-x--amd-v-and-iommu)
- [Prepare the SSD](#prepare-the-ssd)
- [Create your first VM](#create-your-first-vm)
- [Windows 10 and 11](#windows-10-and-11)
- [Networking modes](#networking-modes)
- [Everyday use](#everyday-use)
- [Security model](#security-model)
- [Files and services](#files-and-services)
- [Troubleshooting](#troubleshooting)

## Install

VMs are the installer component `vm`. It needs the secure console (`console`) first, because it reuses its certificate and password check.

**On your PC**, copy the current `alpine/` folder to the server, then **on the server over SSH**:

```sh
ssh bubun@192.168.1.100 "mkdir /tmp/valkyrie-source"
scp -O -r valkyrie-homelab/alpine valkyrie-homelab/backend valkyrie-homelab/system-agent bubun@192.168.1.100:/tmp/valkyrie-source/
ssh bubun@192.168.1.100
doas sh /tmp/valkyrie-source/alpine/install.sh
```

Answer `y` for **vm** (or *Update its files* if it is already installed). The installer:

1. checks VT-x/AMD-V and loads KVM (saved for every boot);
2. offers to enable IOMMU on the boot USB (see below);
3. installs `qemu-system-x86_64`, `qemu-img`, `ovmf` (UEFI and Secure Boot firmware), `swtpm` (virtual TPM 2.0), `novnc` (browser console), `dnsmasq`, `iproute2` and `iptables`;
4. creates the unprivileged `valvm` account that QEMU runs as;
5. installs and starts the `valkyrie-vm` service on port 9446 and saves everything to the boot USB.

Unattended: add `vm` to `VALKYRIE_COMPONENTS` in your config file and set `VALKYRIE_IOMMU=yes` or `no`.

Expected result: `doas rc-service valkyrie-vm status` shows *started*, and the sidebar's **Virtual machines** page asks for your password.

## CPU virtualization (VT-x / AMD-V) and IOMMU

The VM page's top row shows what was detected.

| Shown | Meaning | What to do |
| --- | --- | --- |
| **KVM hardware acceleration** | VT-x/AMD-V works | Nothing |
| **No VT-x/AMD-V: enable it in the BIOS** | The CPU reports no virtualization: unsupported, or switched off in firmware | Reboot into the BIOS/UEFI setup (usually <kbd>Del</kbd>, <kbd>F2</kbd> or <kbd>F10</kbd>), enable **Intel Virtualization Technology (VT-x)** or **SVM Mode (AMD-V)**, usually under *Advanced → CPU Configuration*. Save, boot, re-run the installer. |
| **KVM unavailable: load kvm module** | Supported, but the module did not load | Re-run the installer; check `dmesg \| grep -i kvm`. |
| **IOMMU off** | Fine for normal VMs; only needed later for PCI/GPU passthrough | See below |

VT-x/AMD-V is a firmware switch. Linux cannot change it, so the installer only detects it and tells you what to change. VMs still run without it, but 10–50× slower; their cards show **Emulated (slow)**.

**IOMMU** (Intel VT-d, AMD-Vi) is enabled in two places:

1. **Firmware:** enable **VT-d** (Intel) or **IOMMU / AMD-Vi** (AMD) in the BIOS/UEFI.
2. **Kernel:** answer `y` when the installer offers to enable IOMMU. It adds `intel_iommu=on iommu=pt` (or `amd_iommu=on iommu=pt`) only to the kernel lines of `/media/usb/boot/syslinux/syslinux.cfg` and `/media/usb/boot/grub/grub.cfg`, shows the exact change, and keeps a backup named `….valkyrie-backup-<date>` next to each file. Then reboot.

If the server ever fails to boot after this, put the USB stick in another computer and copy the backup file over the edited one. FAT is readable everywhere.

## Prepare the SSD

VMs on the SSD survive reboots; VMs in RAM do not. The VM manager uses `/mnt/ssd` when a Linux filesystem (`ext4`, `xfs` or `btrfs`) is mounted there, the same rule as the Docker installer. Follow [Make an existing SSD available](../installer/README.md#63-make-an-existing-ssd-available). Disks and ISOs then go to `/mnt/ssd/valkyrie-vms/`.

Without an SSD you can still create **RAM** VMs to try things out. RAM storage is a separate RAM disk capped at **half of the server's memory** (the rest stays with the host, which also runs from RAM); it only uses memory for what is actually stored. An ISO plus a VM disk must fit in that half, so RAM is fine for small Linux test VMs but not for Windows, which needs a 32–64 GB disk: use the SSD for Windows.

## Create your first VM

1. **Unlock:** open **Virtual machines** and enter the Alpine administrator password. The page stays unlocked in that browser tab for 30 minutes.
2. **Add an installer ISO:** under *Installation media*, pick **SSD** and choose an `.iso` file (e.g. Ubuntu Server, Debian, Windows). A progress bar shows the upload. For very large files you can instead copy them over SSH:
   ```sh
   scp -O ubuntu-24.04-live-server-amd64.iso bubun@192.168.1.100:/tmp/
   ssh bubun@192.168.1.100 'doas mkdir -p /mnt/ssd/valkyrie-vms/iso && doas mv /tmp/ubuntu-24.04-live-server-amd64.iso /mnt/ssd/valkyrie-vms/iso/'
   ```
   Note that `/tmp` is RAM on this server, so the file must fit in free memory while it waits there.
3. **New VM:** name (`ubuntu-server`), storage **SSD**, CPUs, memory, disk size (e.g. 2 CPUs, 4096 MiB, 32 GiB), **Boot ISO**, firmware (**BIOS** for most Linux; **UEFI** for Windows 11 and modern installers), network (start with **NAT** and add host `2222` → guest `22` for SSH).
4. **Start**, then **Console**: the VM's screen opens full-window in the browser. Install the OS as usual. *Ctrl+Alt+Del* and full-screen buttons are at the top.
5. After installation: **Shut down**, **Edit** → *Boot ISO: None*, tick *Start automatically when the server boots* if wanted, **Save**, **Start**.

From your PC: `ssh -p 2222 user@192.168.1.100` reaches the VM's SSH through the NAT forward.

Memory is checked before every start: the host itself runs in RAM, so a VM only starts if its memory plus 256 MiB is free. Memory you give VMs is not available to Docker containers.

## Windows 10 and 11

Choose **Windows 10 / 11** at the top of the *New VM* dialog. The VM then gets:

| | Why |
| --- | --- |
| SATA disk (AHCI) and Intel e1000e network card | Windows has drivers for both built in, so setup sees the disk and the network without a driver disk. |
| UEFI firmware with Secure Boot | Required by Windows 11. Uses the `ovmf` Secure Boot firmware. |
| TPM 2.0 (swtpm) | Required by Windows 11. Its state is kept in the VM folder (`tpm/`), so BitLocker and Windows Hello survive restarts. |
| Hyper-V enlightenments, local-time clock | Standard KVM tuning for Windows guests: lower CPU use, stable timers, correct clock. |
| Defaults 4 CPUs, 4096 MiB, 64 GiB | Windows 11 minimums: 4 GiB memory, 64 GB disk. The manager refuses less than 2048 MiB or 32 GiB. |

The dialog shows ✓/✗ for UEFI, Secure Boot and TPM 2.0 on your server before you create the VM.

**Install:**

1. Mount the SSD ([Prepare the SSD](#prepare-the-ssd)). A Windows disk does not fit in RAM storage.
2. Download the Windows ISO from Microsoft and upload it under *Installation media* with **SSD** selected.
3. **New VM** → **Windows 10 / 11**, storage **SSD**, Boot ISO = the Windows ISO, network **NAT** (add host `3389` → guest `3389` for Remote Desktop) or **Bridge**/**Routed LAN IP**. **Create**.
4. **Start.** The console opens by itself. When it shows *Press any key to boot from CD or DVD…*, click into the console and press a key within about 5 seconds. Missed it? Press **Reset** and try again.
5. Install Windows as usual. Afterwards: **Shut down**, **Edit** → Boot ISO *None*, **Save**, **Start**.

**If Windows 11 setup says "This PC can't run Windows 11"** (shown when TPM or Secure Boot is ✗ on your server): at that screen press <kbd>Shift</kbd>+<kbd>F10</kbd>, type `regedit`, create the key `HKEY_LOCAL_MACHINE\SYSTEM\Setup\LabConfig` and inside it the DWORD values `BypassTPMCheck`, `BypassSecureBootCheck` and `BypassRAMCheck` set to `1`, close regedit and the window, then click back once and continue. Better: re-run the installer's `vm` component so `swtpm` and `ovmf` are installed.

**Optional, later:** for the best disk and network speed you can install the [virtio-win drivers](https://github.com/virtio-win/virtio-win-pkg-scripts/blob/master/README.md) inside Windows. They are not needed to install or run Windows here.

Changing the operating system type after creation is not possible: Windows would no longer find its disk.

## Networking modes

| Mode | VM address | Works on | Use when |
| --- | --- | --- | --- |
| **NAT + port forwards** | Private (10.0.2.15), reached through the server's IP and the ports you forward | Ethernet and Wi-Fi | Default. Servers you reach on a few ports (SSH, a web app). No host network changes. |
| **Bridge (own LAN IP)** | Your router gives it an address, like any other device | **Ethernet only**, after creating `br0` once | The VM should look like a separate machine on your LAN (Home Assistant OS, a NAS VM, Windows with network discovery). |
| **Routed LAN IP (Wi-Fi)** | A free LAN address you choose, handed to the VM by DHCP from the server | Ethernet and **Wi-Fi** | You need a real LAN IP but the server is on Wi-Fi. |
| **No network** | None | – | Isolated testing. |

**Why bridge needs Ethernet:** Wi-Fi access points accept only one device address per client, so a Wi-Fi adapter cannot be bridged. *Routed LAN IP* is the standard workaround. The server answers ARP for the VM's address (proxy ARP) and routes its traffic, so other devices reach the VM at its own IP. Pick an address **outside your router's DHCP pool** (e.g. `.150`–`.199` if the router hands out `.100`–`.149`). Limitation: broadcast/multicast discovery (mDNS, DLNA, SSDP) does not cross into or out of a routed VM; use NAT or a bridge for those.

**Create the Ethernet bridge (once):** this changes the server's network. It is safest from the server's own keyboard and screen, but works over SSH thanks to an automatic rollback.

```sh
ip -br link                                        # find the wired interface, e.g. eth0 or enp1s0
doas sh /tmp/valkyrie-source/alpine/vm/bridge.sh eth0      # SSH may freeze for a few seconds
# reconnect to the same address, then within 3 minutes:
doas sh /tmp/valkyrie-source/alpine/vm/bridge.sh confirm
```

If you do not confirm within 3 minutes, the previous configuration is restored automatically. The bridge keeps the Ethernet card's MAC address, so your DHCP reservation still applies. Undo later with `doas sh /tmp/valkyrie-source/alpine/vm/bridge.sh remove`.

Docker's firewall normally blocks forwarded traffic; the VM manager adds narrow `ACCEPT` rules for each VM's bridge or tap device while it runs and removes them when it stops.

## Everyday use

| Action | Effect |
| --- | --- |
| **Shut down** | Sends an ACPI power-button press, like a short press on a real PC. The guest OS must support ACPI (all mainstream OSes do once installed). |
| **Force off** | Ends the VM immediately, like pulling the plug. |
| **Reset** | Hard reset. |
| **Edit** | Change CPUs, memory, boot ISO, network and autostart while stopped. Disk size, storage and firmware are fixed. |
| **Delete** | Removes the VM and its disk permanently after you type its name. |
| **Autostart** | SSD VMs marked *Start automatically* start when the server boots. |
| **Server reboot / power-off** | Running VMs get an ACPI shutdown and up to 60 seconds to stop cleanly before they are forced off. |

The dashboard **Overview** shows every VM with its state, CPU, memory, forwarded ports and uptime. Click a VM card to open the manager. Web services you forward from a NAT VM also appear among the service cards, named after the VM.

## Security model

- The VM manager is a **trusted root service** installed only by the installer, never by the homepage's CI/CD. Every change requires the Alpine administrator password (PAM). A correct password unlocks a random 30-minute token held only in memory; five wrong passwords lock unlocking for a minute.
- **QEMU runs as the unprivileged `valvm` user** inside QEMU's seccomp sandbox (no spawning of programs, no privilege changes).
- The VM control (QMP) and screen (VNC) sockets are Unix sockets in a root-only folder; **no TCP ports are opened** for consoles. The browser console is a websocket that the manager relays only after a single-use, 30-second ticket and an `Origin` check.
- Port 9446 uses the installer's existing certificate (compare its fingerprint before typing a password) and only accepts the server's own address as `Host`/`Origin`.
- The dashboard gets a read-only summary (`/run/valkyrie-vms/status.json`) with names, state, sizes and forwarded ports. No MAC addresses, file paths or ISO names.
- NAT port forwards are limited to ports 1024–65535, excluding Valkyrie's own ports. Keep everything on your LAN; do not forward these ports on your router.

## Files and services

| Path | Contents | Survives reboot |
| --- | --- | --- |
| `/etc/valkyrie-vm/` | `vmd.py` (manager), `index.html` (UI) | Yes (boot USB) |
| `/etc/init.d/valkyrie-vm` | OpenRC service | Yes |
| `/mnt/ssd/valkyrie-vms/<vm>/` | `vm.json`, `disk.qcow2`, `efivars.fd` (UEFI), `tpm/` (TPM 2.0 state) | Yes (SSD) |
| `/mnt/ssd/valkyrie-vms/iso/` | Installer ISOs | Yes (SSD) |
| `/run/valkyrie-vms/ramstore/` | RAM VMs and RAM ISOs, on their own RAM disk capped at half of the server memory | **No** |
| `/run/valkyrie-vms/sock/<vm>/` | QMP/VNC sockets, `qemu.log`, routed-mode `dhcp.log` | No |
| `/var/log/valkyrie-vm.log` | Manager log | No (RAM) |

Back up a VM by shutting it down and copying its folder from `/mnt/ssd/valkyrie-vms/`.

Unit tests (development machine): `cd backend/virtualization && python3 -m unittest test_vmd`.

## Troubleshooting

| Problem | Check |
| --- | --- |
| Sidebar page empty | `doas rc-service valkyrie-vm status`, `doas tail /var/log/valkyrie-vm.log`. If you installed the console before the VM manager existed, re-run the installer with `vm`; it refreshes the console so the dashboard may embed port 9446. |
| Certificate warning on 9446 | Same certificate as port 9444. Open `https://<hostname>.local:9446/` once and compare the fingerprint the installer printed. |
| "Not enough free RAM" | Stop another VM, lower this VM's memory, or stop containers. The host OS lives in RAM too. |
| "Not enough space in RAM storage" when uploading an ISO | RAM storage holds at most half of the server memory, shared by RAM ISOs and RAM VM disks. Delete RAM ISOs/VMs you no longer need, or mount the SSD and upload there. |
| VM is very slow / card says *Emulated* | VT-x/AMD-V is off. See [above](#cpu-virtualization-vt-x--amd-v-and-iommu). |
| "QEMU stopped: …" | The last lines of `/run/valkyrie-vms/sock/<vm>/qemu.log` are shown. A missing ISO: Edit → Boot ISO: None. A taken host port: change the forward. |
| Console says disconnected | The VM stopped, or the 30-second console ticket expired; press **Console** again. Only one console per click. |
| Routed VM unreachable | The IP must be free and outside the router's DHCP pool. Check `/run/valkyrie-vms/sock/<vm>/dhcp.log` for `DHCPACK` and that the guest uses DHCP. Some routers' "client isolation" blocks proxy ARP; disable it for the server. |
| Bridge option greyed out | `br0` does not exist; create it on Ethernet with `bridge.sh`. |
| Guest ignores **Shut down** | Its OS has no ACPI support or is still in the installer/firmware. Use **Force off**. |
| UEFI option greyed out / Windows refuses to create | `ovmf` was unavailable; `doas apk add ovmf`, then re-run the installer with `vm`. |
| "The virtual TPM (swtpm) did not start" | `doas apk add swtpm`, then re-run the installer with `vm`; details in `/run/valkyrie-vms/sock/<vm>/tpm/swtpm.log`. |
| Windows setup cannot find a disk | The VM was created as *Linux / other* (virtio disk). Delete it and create it again as **Windows 10 / 11**. |
| Console option fails to load | `novnc` was unavailable; `doas apk add novnc`, then `doas lbu commit`. |


