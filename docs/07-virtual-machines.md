# 07 · Virtual machines

[Home](../README.md) · [All guides](README.md) · [← Docker Engine](06-docker.md) · [Disk management →](08-disk-management.md)

Valkyrie runs full virtual machines next to Docker containers, like Proxmox or virt-manager. You create a VM from an installer ISO, install the OS through a console in your browser, and tune everything afterwards on the VM's **Manage** page.

- **Open:** dashboard sidebar → **Virtual machines** (`https://<hostname>.local/#vms`).
- **Engine:** libvirt with QEMU and KVM hardware acceleration (software emulation when VT-x/AMD-V is off). Each VM is a real libvirt domain: its full XML can be edited like in virt-manager.
- **Manage page per VM:** *Summary*, *Hardware* (CPU type and topology, memory, machine, firmware, several disks and CD/DVD drives with bus/cache/I-O/size, several network cards, PCI and USB passthrough, display, sound, USB, guest agent), *Firewall* (rules per VM and card), *Snapshots* (with memory, revert, delete), *XML*, plus **Clone** and **Delete**.
- **Storage:** VM disks (qcow2, thin-provisioned) on any data disk mounted under `/mnt` (persistent) or in RAM (throwaway test VMs). ISOs on any of those or on the boot USB, chosen separately from the VM, and movable between them.
- **Networking per card:** NAT with port forwards, an internal VM-only network, a bridge on Ethernet, or a routed LAN IP that also works over Wi-Fi.
- **Windows 10/11 ready:** UEFI, Secure Boot, TPM 2.0 (state kept with the VM) and devices whose drivers ship with Windows.

## Contents

- [Install](#install)
- [Upgrading from the earlier VM manager](#upgrading-from-the-earlier-vm-manager)
- [CPU virtualization (VT-x / AMD-V) and IOMMU](#cpu-virtualization-vt-x--amd-v-and-iommu)
- [Prepare a disk](#prepare-a-disk)
- [Create your first VM](#create-your-first-vm)
- [Windows 10 and 11](#windows-10-and-11)
- [The Manage page](#the-manage-page)
- [Hardware](#hardware)
- [Networking](#networking)
- [Firewall](#firewall)
- [PCI and USB passthrough](#pci-and-usb-passthrough)
- [Snapshots](#snapshots)
- [Clone](#clone)
- [XML editor](#xml-editor)
- [Everyday use](#everyday-use)
- [Security model](#security-model)
- [Files and services](#files-and-services)
- [Troubleshooting](#troubleshooting)

## Install

The installer component `vm` installs libvirt and prepares the host; the system agent (component `core`) manages the VMs. Run it on the server over SSH:

```sh
wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
```

Tick **vm** (or its *update* line), and also the *update* lines for **core** and **homepage** if they are installed from an older revision. The installer:

1. checks VT-x/AMD-V and loads KVM (saved for every boot);
2. offers to enable IOMMU on the boot USB (see below);
3. installs `libvirt-daemon` (with `libvirt-daemon-openrc`), `libvirt-qemu`, `libvirt-common-drivers` (networks and nwfilter firewall), `libvirt-client` (`virsh`), `qemu-system-x86_64`, `qemu-img`, `dnsmasq`, `iptables`, `ip6tables`, `ebtables`, and if available `ovmf` (UEFI/Secure Boot), `swtpm` (TPM 2.0), `novnc` (browser console), `pciutils` and `hwdata-pci` (device names);
4. makes libvirt run QEMU and the TPM emulator as the unprivileged `qemu` user (`/etc/libvirt/qemu.conf`, between `# valkyrie: begin` and `# valkyrie: end`);
5. starts `libvirtd` (and `virtlogd`) at boot, loads `vfio-pci` when IOMMU is on, restarts the agent and saves everything to the boot USB.

Check it worked:

```sh
doas rc-service libvirtd status              # started
doas virsh -c qemu:///system version         # library and QEMU versions
doas virsh -c qemu:///system net-list --all  # valkyrie and valkyrie-internal: active
```

The VM page's top row then shows **libvirt** and what else was found (KVM, IOMMU, disks, bridge).

Unattended: add `vm` to `VALKYRIE_COMPONENTS` in your config file and set `VALKYRIE_IOMMU=yes` or `no`.

## Upgrading from the earlier VM manager

Before libvirt, Valkyrie started QEMU itself and kept each VM's settings in `vm.json`. Those VMs are **not converted**: they no longer appear on the page, and the installer lists any it finds (`Old VM not used by libvirt: …`). Their disks are untouched. To remove one you no longer need, on the server:

```sh
ls /mnt/*/valkyrie-vms/                     # find it
doas rm -r /mnt/<folder>/valkyrie-vms/<old-vm>   # only a folder that has vm.json and no domain.xml
```

To keep its data, create a new VM and attach the old disk image in the XML editor (`<source file='…/disk.qcow2'/>`), or copy files out of it from a new VM.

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

## Prepare a disk

VMs on a disk survive reboots; VMs in RAM do not. Every disk mounted directly under `/mnt` with a Linux filesystem (`ext4`, `xfs` or `btrfs`) can hold VMs, the same rule as Docker install: mount one on the [Disks page](08-disk-management.md#example-prepare-a-new-ssd-for-docker-and-vms) with *Mount it again at every boot*. The storage lists then show it by device, model and free space. VM disks and ISOs go to `/mnt/<folder>/valkyrie-vms/`.

### Where ISOs and VMs go

ISOs and VMs are placed independently, like Docker projects: keep the installer ISOs on one storage and create each VM on another (*New VM → Storage*); the *Boot ISO* list shows ISOs from every storage.

| Storage | ISOs | VM disks |
| --- | --- | --- |
| Disk under `/mnt` (ext4, XFS, Btrfs) | Yes | Yes |
| Boot USB (`/media/usb`) | Yes; on FAT32 only files under 4 GiB, so a Windows ISO (about 6–8 GB) goes on a disk | No: FAT has no file owners, a file limit of 4 GiB, and USB sticks are slow and wear out. The list shows it greyed out as *ISOs only* |
| RAM | Yes, gone after a reboot | Yes, gone after a reboot |

Storage that cannot be used still appears in the lists, greyed out with the reason (for example an NTFS or exFAT disk: format it as ext4 on the Disks page). A disk that is not mounted under `/mnt` does not appear at all: mount it on the Disks page first. Hover over the *disks for VMs* chip at the top of the page to see every storage and its state.

Alpine normally keeps the boot USB read-only. Valkyrie remounts it writable only while it writes or moves an ISO, and read-only again afterwards (the same thing `lbu commit` does). ISOs on the USB are readable by all users (`0644`), because libvirt cannot hand a file on the USB to the `qemu` user by changing its owner. On disks they stay `0600`.

**Move an ISO:** *Move* next to it copies it to another storage, shows the progress in the list, then deletes the original. A VM that has the ISO in its CD/DVD drive must eject it first (Manage → Hardware → CD/DVD: none), because its configuration names the old path. You get a notification (the bell) when the move finishes or fails.

Check from the server where the ISOs are and that the USB is back to read-only:

```sh
ls -l /media/usb/valkyrie-vms/iso/ /mnt/*/valkyrie-vms/iso/
grep ' /media/usb ' /proc/mounts     # the 4th field starts with ro (or rw if you mounted it so)
```

Without a disk you can still create **RAM** VMs to try things out. RAM storage is a separate RAM disk capped at **half of the server's memory** (the rest stays with the host, which also runs from RAM); it only uses memory for what is actually stored. An ISO plus a VM disk must fit in that half, so RAM is fine for small Linux test VMs but not for Windows, which needs a 32–64 GB disk: use a disk for Windows.

## Create your first VM

**Updating an existing installation:** run the installer on the server and update **Core** and **Homepage** together for the unified creation form and its Autostart option. If UEFI or TPM support is missing, update the **VM** component as well. Existing VM definitions and disk files are not changed by this update.

1. **Open** **Virtual machines** in the signed-in dashboard (no extra password).
2. **Add an installer ISO:** under *Installation media*, pick where to keep it (a disk, or the boot USB for ISOs under 4 GiB) then click **Upload ISO** and choose an `.iso` file (Ubuntu Server, Debian, Windows…). A progress bar shows the upload. Very large files can also be copied over SSH:
   ```sh
   scp -O ubuntu-24.04-live-server-amd64.iso admin@192.168.1.100:/tmp/
   ssh admin@192.168.1.100 'doas mkdir -p /mnt/ssd/valkyrie-vms/iso && doas mv /tmp/ubuntu-24.04-live-server-amd64.iso /mnt/ssd/valkyrie-vms/iso/'   # your disk's folder instead of ssd
   ```
   `/tmp` is RAM on this server, so the file must fit in free memory while it waits there.
3. **New VM:** use the same form for every operating system. Give it a name (e.g. `ubuntu-server`), select storage, CPUs, memory, disk size and **Boot ISO**. Choose **BIOS** for legacy installers or **UEFI** for modern installers. Secure Boot is checked automatically when UEFI is selected and supported; uncheck it for installers that do not support it. Enable **TPM 2.0** if needed. Check **Autostart** if the VM should start automatically after the server boots. It is off by default and disabled for RAM storage (RAM VMs are lost on reboot). Choose your disk bus and network model independently (VirtIO is the default; SATA and Intel network models are available for guests without VirtIO drivers). **NAT** is a good starting network. Expand **Advanced hardware** for guest type (hints and timers only), clock, video, sound and Hyper-V enlightenments. There are no OS presets and changing the guest type does not change the selected hardware. Additional devices and settings are in **Manage**.
4. **Start**, then **Console**: the VM's screen opens full-window in the browser. Install the OS as usual. *Ctrl+Alt+Del* and full-screen buttons are at the top.
5. After installation: **Manage** → **Hardware** → CD/DVD *Disc: Empty* (or **Remove** the drive), tick *Start when the server boots* if wanted, **Save hardware**. For SSH, add a port forward under the network card: host `2222` → guest `22`.

From your PC: `ssh -p 2222 user@valkyrie.local` reaches the VM through the NAT forward.

Memory is checked before every start: the host runs in RAM, so a VM only starts if its memory plus 256 MiB is free. Memory you give VMs is not available to Docker containers.

## Windows 10 and 11

Use the same **New VM** form as for Linux and older Windows releases. For Windows 11, select these settings; the manager does not impose a Windows-specific minimum because the guest type can also describe older Windows versions.

| Setting | Windows 11 recommendation |
| --- | --- |
| CPUs, Memory, Disk | At least 2 CPUs, 4096 MiB memory, 64 GiB disk (4 CPUs if available). |
| Firmware | **UEFI**, with **Secure Boot** checked automatically if supported. |
| TPM 2.0 | Check it. The swtpm state is kept in the VM folder (`tpm/`), so BitLocker and Windows Hello survive restarts. |
| Disk bus | **SATA** (AHCI) for installation without a VirtIO driver ISO. |
| Network model | **Intel e1000e** (or another compatible model). |
| Advanced hardware | Guest type **Windows (any version)** for hints and timers, clock **Local time**, video **Standard VGA**, sound **Intel HDA (ich9)** if required, Hyper-V enlightenments on when KVM is available. Selecting a guest type does not override anything else. |

For Windows 10 or older Windows versions, adjust resources, firmware, Secure Boot and TPM to the guest's requirements. For example, Windows 7 generally uses BIOS with Secure Boot and TPM off; SATA or a VirtIO disk with the appropriate Windows 7 driver, and a compatible network model such as Intel e1000. Unsupported host firmware or TPM options are disabled and the dialog explains which VM installer component is missing.

**Install:**

1. Mount a disk ([Prepare a disk](#prepare-a-disk)). A Windows disk does not fit in RAM storage.
2. Download the Windows ISO from Microsoft and upload it under *Installation media* with your disk selected.
3. **New VM**, storage: your disk, Boot ISO = the Windows ISO, hardware as in the table above, network **NAT** (later add host `3389` → guest `3389` for Remote Desktop) or **Bridge**/**Routed LAN IP**. **Create**.
4. **Start.** The console opens by itself. When it shows *Press any key to boot from CD or DVD…*, click into the console and press a key within about 5 seconds. Missed it? Press **Reset** and try again.
5. Install Windows as usual. Afterwards: **Shut down**, **Manage → Hardware** → CD/DVD *Disc: Empty*, **Save hardware**, **Start**.

**If Windows 11 setup says "This PC can't run Windows 11"** (check that UEFI, Secure Boot, TPM and resources are configured and supported): at that screen press <kbd>Shift</kbd>+<kbd>F10</kbd>, type `regedit`, create the key `HKEY_LOCAL_MACHINE\SYSTEM\Setup\LabConfig` and inside it the DWORD values `BypassTPMCheck`, `BypassSecureBootCheck` and `BypassRAMCheck` set to `1`, close regedit and the window, then click back once and continue. Better: re-run the installer's `vm` component so `swtpm` and `ovmf` are installed.

**Optional, later:** for the best disk and network speed you can install the [virtio-win drivers](https://github.com/virtio-win/virtio-win-pkg-scripts/blob/master/README.md) inside Windows. They are not needed to install or run Windows here.

Switching the Windows disk from SATA to VirtIO later needs the virtio-win drivers installed inside Windows first.

**Memory shown for a VM.** Without help from the guest, Valkyrie can only show *Memory on host*: what the VM's QEMU process holds on the server. Windows writes to all of its memory while booting, so this stays at the full size (for example 8.0 GB of 8 GB) even when Windows itself uses much less. To show *Memory in use* inside the guest:

- **Windows:** run the *virtio-win-guest-tools* installer from the [virtio-win ISO](https://github.com/virtio-win/virtio-win-pkg-scripts/blob/master/README.md) (it installs the *VirtIO Balloon* driver and the *Balloon Service*; the QEMU guest agent alone does not report memory). In Windows, check: Device Manager → System devices → *VirtIO Balloon Driver*, and `Get-Service BalloonService` in PowerShell shows *Running*. The driver alone reports nothing: if the driver is there but the service is not (drivers installed from Device Manager or with the driver MSI only), attach the virtio-win ISO (Manage → Hardware → CD/DVD) and install the service from it in an **Administrator PowerShell inside Windows** — use the folder for your Windows version (`2k25`, `2k22`, `2k19`, `2k16`, `w11` or `w10`; `Get-ChildItem D:\Balloon` lists them, and the drive letter may differ):

  ```powershell
  New-Item -ItemType Directory -Force 'C:\Program Files\Balloon' | Out-Null
  Copy-Item 'D:\Balloon\2k22\amd64\*' 'C:\Program Files\Balloon\'
  & 'C:\Program Files\Balloon\blnsvr.exe' -i
  Get-Service BalloonService
  ```

  The service is copied off the ISO so it keeps running after the ISO is ejected. To remove it later: `& 'C:\Program Files\Balloon\blnsvr.exe' -u`.
- **Linux:** built in (`virtio_balloon` module).

Valkyrie switches the statistics on for running VMs by itself (new VMs have them in their definition); after installing the driver the card changes from *Memory on host* to *Memory in use* within about two minutes. Guest memory counts caches as free, like Task Manager's *In use*. Update **Core** and **Homepage** for this.

## The Manage page

**Manage** on a VM's card opens its page. Read the explanatory note above the Firewall, Snapshots and XML panels before making changes: it explains when rules take effect, whether the VM must be stopped, and why saving XML requires a password. The power buttons are at the top right: **Start**, **Console**, **Pause**/**Resume**, **Shut down** (ACPI power button), **Reboot**, **Force off** (pull the plug).

| Tab | What it does |
| --- | --- |
| **Summary** | State, storage, CPU and memory use, disks, addresses (from DHCP leases and, with the guest agent, from the guest: IPv4 first, then up to three global IPv6 addresses; link-local and loopback are left out), firewall, snapshots. **Clone** and **Delete** |
| **Hardware** | Everything about the virtual machine; see [Hardware](#hardware) |
| **Firewall** | Rules per VM, applied at once; see [Firewall](#firewall) |
| **Snapshots** | Take, revert and delete; see [Snapshots](#snapshots) |
| **XML** | The libvirt domain XML; see [XML editor](#xml-editor) |

**Changes while the VM runs:** saving the hardware (or XML) of a running VM stores the new configuration; it applies after the VM is **shut down and started again** (a reboot from inside the guest keeps the old one). The VM shows *Changes apply after a restart* until then. Exceptions that apply at once: a bigger disk, swapping or ejecting a CD/DVD (**Apply disc now**), and firewall rules.

## Hardware

| Section | Settings |
| --- | --- |
| General | Guest type (Linux/Windows: hints and defaults), description, *Start when the server boots* (not for RAM VMs) |
| Processor and memory | Sockets × cores × threads; CPU type: **Host (passthrough)** (fastest, needs KVM), **Host model**, **Maximum** (emulation), or a **named model** from the list libvirt reports as usable on this server; **Nested virtualization**; memory in MiB |
| Firmware and machine | Machine **q35** (PCIe, default) or **i440fx**; **BIOS** or **UEFI**, Secure Boot (q35 only), TPM 2.0, boot menu; clock UTC or local time (Windows); Hyper-V enlightenments (Windows) |
| Drives | Any number of disks and CD/DVD drives. Per drive: bus (VirtIO, SATA, SCSI via virtio-scsi, IDE on i440fx, USB), size (disks grow only; a running VM sees the new size at once), cache, I/O mode, discard (TRIM), read-only, serial, boot order, order (up/down). **Add disk** creates a new qcow2 file in the VM's folder; **Remove** asks whether to delete the image file too |
| Network cards | Any number. Per card: connection (see [Networking](#networking)), model (VirtIO, Intel e1000e/e1000, Realtek 8139, vmxnet3), firewall on/off, cable connected, PXE boot order, port forwards (NAT). The MAC address is chosen when a card is saved |
| Host devices | PCI and USB passthrough; see [below](#pci-and-usb-passthrough) |
| Display and devices | Video (VirtIO GPU, QXL, VGA, Bochs, ramfb, none), browser console on/off, sound (Intel HDA, AC97, USB audio), USB controller (USB 3/2/none), USB tablet (accurate mouse), QEMU guest agent channel (with the guest agent installed in the guest: its IP addresses, and the listening ports the dashboard uses to find web apps in the VM — see [Apps inside VMs](04-dashboard.md)) |

**Nested virtualization** lets the guest run its own VMs: Hyper-V, WSL 2 and Docker Desktop in Windows, or KVM/Proxmox inside a Linux VM. It passes the CPU's VT-x (Intel `vmx`) or AMD-V (`svm`) to the guest, so it needs KVM. The installer's **vm** component also turns nesting on in the server's KVM module (`/etc/modprobe.d/valkyrie-kvm.conf`, `options kvm_intel nested=1` or `kvm_amd`); if VMs were running it takes effect after the next reboot. The VM page's top row shows *Nested virtualization on/off*. Check on the server:

```sh
cat /sys/module/kvm_intel/parameters/nested 2>/dev/null || cat /sys/module/kvm_amd/parameters/nested   # Y or 1
```

The setting applies at the VM's next start. Nested VMs work but are slower than VMs on the server itself.

**Boot order:** every drive, card and PCI device has a number; lower boots first, `0` means never. Each number may be used once.

**Adding or moving drives:** drives can be added at the bottom of the list or moved up/down before saving. The agent rebuilds target names and lets libvirt allocate controller slots on affected drive buses (SATA, SCSI and IDE), so old slots cannot collide with a newly added CD/DVD. The selected ISO, disk file and boot-order number stay with the drive. Target names and controller slots may change when the layout changes; an ordinary edit with unchanged drive targets and explicit addresses keeps those addresses. Shut down the VM before rearranging boot or system disks.

**Notes:**

- Changing **Secure Boot** resets the UEFI variables (boot entries are rebuilt); Windows usually finds its boot loader again by itself.
- Changing the **machine type** re-numbers all devices. Linux usually copes; Windows may need repair.
- **Switching a Windows disk to VirtIO** needs the [virtio-win drivers](https://github.com/virtio-win/virtio-win-pkg-scripts/blob/master/README.md) installed inside Windows first, or Windows stops booting.
- Disks cannot be added, removed or resized while the VM has snapshots.
- Without KVM, VMs run as emulation: Valkyrie switches host CPU types to *Maximum* at start.

## Networking

Each network card picks its connection:

| Connection | VM address | Works on | Use when |
| --- | --- | --- | --- |
| **NAT** | `10.73.0.10`–`99`, fixed per card (DHCP reservation), shown on the card | Ethernet and Wi-Fi | Default. Services reached through the server's IP and the ports you forward. |
| **Internal** | `10.74.0.x` by DHCP | – | VMs talk to each other (and the server), never to your LAN or the Internet: lab networks, a database VM behind an app VM. |
| **Bridge (br0)** | Your router gives it an address, like any other device | **Ethernet only**, after creating `br0` once | The VM should be a separate machine on your LAN (Home Assistant OS, a NAS VM, Windows network discovery). |
| **Routed LAN IP** | A free LAN address you choose, handed out by DHCP from the server | Ethernet and **Wi-Fi** | A real LAN IP while the server is on Wi-Fi. |

A VM without network cards is offline.

**How NAT works here:** the libvirt network `valkyrie` (bridge `vkbr0`) runs DHCP/DNS in libvirt's *open* mode, so libvirt adds no firewall rules of its own; the agent adds masquerading and the port forwards in its own iptables chains (`VKVM-FWD`, `VKVM-PRE`, `VKVM-POST`), which also lets traffic pass Docker's `DROP` policy. Port forwards use host ports 1024–65535 except Valkyrie's own, each port once across all VMs. The agent retargets host-side forwards when the detected LAN IPv4 changes; guests keep their private NAT addresses. Use `valkyrie.local` to connect. See them with:

```sh
doas iptables -t nat -S VKVM-PRE
```

**Routed LAN IP:** Wi-Fi access points accept only one device address per client, so a Wi-Fi adapter cannot be bridged. The server answers ARP for the VM's address (proxy ARP) and routes its traffic, so other devices reach the VM at its own IP. Pick an address **outside your router's DHCP pool** (e.g. `.150`–`.199` if the router hands out `.100`–`.149`). Broadcast/multicast discovery (mDNS, DLNA, SSDP) does not cross into or out of a routed VM; use a bridge for those. If the host moves to a different subnet, explicitly reconfigure each routed VM's chosen LAN address and restart it; the agent does not silently assign a new guest IP.

**Create the Ethernet bridge (once):** this changes the server's network. It is safest from the server's own keyboard and screen, but works over SSH thanks to an automatic rollback.

```sh
ip -br link                                        # find the wired interface, e.g. eth0 or enp1s0
doas sh /tmp/valkyrie-source/alpine/vm/bridge.sh eth0      # SSH may freeze for a few seconds
# reconnect to the same address, then within 3 minutes:
doas sh /tmp/valkyrie-source/alpine/vm/bridge.sh confirm
```

If you do not confirm within 3 minutes, the previous configuration is restored automatically. The bridge keeps the Ethernet card's MAC address, so your DHCP reservation still applies. Undo later with `doas sh /tmp/valkyrie-source/alpine/vm/bridge.sh remove`.


## Firewall

Each VM has a firewall (libvirt *nwfilter*, filter `valkyrie-vm-<name>`) on the network cards where *Firewall* is ticked. On **Manage → Firewall**:

| Setting | Meaning |
| --- | --- |
| Firewall on | Off: everything passes (the filter is empty) |
| Inbound / Outbound default | **Accept** or **Drop** what no rule matches. *In* is traffic to the VM, *out* traffic from it |
| Block address spoofing | Adds libvirt's `clean-traffic` filter: the VM may only use its own MAC and IP address |
| Rules | Top to bottom, first match wins: direction, action (accept, drop, reject), protocol (TCP, UDP, ICMP, all), port or range (`22`, `8000-8100`), address (source for *in*, destination for *out*; `192.168.1.10` or `192.168.1.0/24`), comment |
| Filtered network cards | Which cards use the filter |

Accepted connections are stateful: replies always pass the other way. DHCP always passes, so the VM keeps its address. Rule changes apply at once to a running VM; turning a card's filter on or off applies at once when libvirt can update the card, otherwise after a restart.

Example, a web server reachable only on 80/443 and SSH from your LAN: *Inbound default* **Drop**, rules *in · accept · TCP · 80*, *in · accept · TCP · 443*, *in · accept · TCP · 22 · 192.168.1.0/24*.

See the rules libvirt applied (`vnet0` is the card's host device from the first command):

```sh
doas virsh -c qemu:///system domiflist <vm>
doas iptables -S FO-vnet0      # traffic to the VM
doas iptables -S FI-vnet0      # traffic from the VM
```

## PCI and USB passthrough

**Manage → Hardware → Host devices** lists the server's PCI functions with their class, name, driver and **IOMMU group**, and its USB devices.

- **PCI** (a GPU, a network card, a disk or USB controller) needs IOMMU ([above](#cpu-virtualization-vt-x--amd-v-and-iommu)). When the VM starts, libvirt detaches the device from the server and gives it to `vfio-pci`; when the VM stops, it is returned. **Every device in the same IOMMU group must go to the VM together**; the page warns which others are in the group. Devices the server uses itself (its disk controller, the network card it is reached through, its console GPU) are marked: giving those away can cut you off or stop the server.
- **ROM BAR** can be turned off for a GPU that fails to start with it.
- **USB** devices are matched by vendor and product ID, so they follow the device to any port. They need a USB controller on the VM.
- A VM with passed-through devices cannot save its memory in a snapshot: shut it down first.

Passthrough was tested here for the configuration it writes; a real device on your hardware still needs to be checked, as with any hypervisor.

## Snapshots

**Manage → Snapshots → Take snapshot.**

- A **running** VM saves its disks **and memory**: reverting resumes it exactly where it was.
- A **stopped** VM saves its disks; reverting to it needs the VM off.
- Snapshots are *external*: each one adds an overlay file next to the disk (`disk.<snapshot>.qcow2`, and `snapshots/<name>.mem` for memory). The tree shows which snapshot is current.
- **Revert** discards changes made since the snapshot (take another one first to keep them). **Delete** merges the snapshot's changes so the VM stays as it is now.
- libvirt's snapshot records live in RAM on this server; Valkyrie keeps a copy in the VM's `snapshots/` folder and restores them at boot.
- Long operations show a progress bar at the top of the page.

## Clone

**Summary → Clone** copies a **stopped** VM to a new name, on the same or another disk. Disks are copied in their current state (snapshots flattened, not copied), the UEFI variables and TPM state are copied, and every network card gets a new MAC address. Routed cards become NAT and port forwards are dropped, so the copy does not clash with the original. Autostart is off on the copy.

## XML editor

**Manage → XML** shows the full libvirt domain XML, like virt-manager's XML tab. Anything libvirt supports can be set here (`<qemu:commandline>`, extra devices, CPU pinning, hugepages…). Saving needs your password, because XML can give a VM any file or device of the server. libvirt checks the XML against its schema first and shows its error if something is wrong.

The editor highlights the syntax (tags, attributes, values, comments, the `valkyrie:` namespace) and checks as you type that the XML is well-formed: a missing quote or closing tag shows *Not well-formed near line N* under the editor before you save. **Tab** indents by two spaces (with a selection, every selected line; **Shift+Tab** removes it); press **Esc**, then **Tab**, to move on to the next field. Undo, copy and paste work as in any text box.

- The name and UUID cannot change here (Clone makes a copy under another name; the UUID identifies the TPM state).
- Valkyrie's own settings are under `<metadata><valkyrie:vm>`; if you delete that block, the previous settings are kept.
- The hardware editor changes only what it manages and keeps the rest, so hand-written XML survives later edits there.

## Everyday use

| Action | Effect |
| --- | --- |
| **Shut down** | ACPI power-button press, like a short press on a real PC. The guest must support ACPI. |
| **Reboot** | ACPI reboot request. |
| **Pause / Resume** | Freezes the VM in memory and continues it. |
| **Force off** | Ends the VM immediately, like pulling the plug. |
| **Delete** | Shut the VM down, then type its name. Everything the VM owns goes and its space is freed: the libvirt definition, UEFI variables, the VM folder (every disk image and snapshot overlay in it, saved snapshot memory, TPM state, the settings copy), its firewall filter, its fixed NAT addresses, its port forwards, routed-network taps, the TPM link of older libvirt and its QEMU logs. Shared ISOs stay. A disk you attached from outside the VM's folder (XML editor) is never deleted: the message after Delete names it. |
| **Autostart** | VMs on a disk marked **Autostart** in New VM or *Start when the server boots* in Manage → Hardware start after the agent has mounted the disks. RAM VMs cannot use Autostart. It does not start the VM immediately on creation; use **Start** for that. A VM with a **Routed LAN IP** needs the server's own LAN address: when Wi-Fi (or DHCP) is still connecting at boot, the card shows *Waiting for the network…* and the VM starts as soon as the address is there (it waits up to 3 minutes, then shows *Autostart failed* and sends a notification). |
| **Agent restart or update** | VMs keep running: they belong to libvirt. |
| **Server reboot / power-off** | Running VMs get an ACPI shutdown and up to 60 seconds before they are forced off. |

The dashboard **Overview** shows every VM with its state, CPU, memory, forwarded ports and uptime. Web services forwarded from a NAT VM also appear among the app cards, named after the VM.

## Security model

- VMs are managed by the **system agent** (root), installed only by you over SSH, never by a homepage release. The dashboard reaches it only through the signed-in session and the Backend API. The agent builds the domain XML from validated settings; only the XML editor passes raw XML, and only with your password.
- **libvirt runs QEMU and swtpm as the unprivileged `qemu` user**, with QEMU's seccomp sandbox and libvirt's per-VM file ownership: QEMU can open only the disks, ISOs and firmware files of its own VM. VM folders are `0711` (passable, not listable).
- **No TCP ports for consoles.** libvirt puts each VM's VNC screen on a Unix socket; the browser console is a websocket on the dashboard address that the gateway, the API and the agent pass to that socket.
- NAT port forwards are limited to ports 1024–65535, excluding Valkyrie's own. Keep everything on your LAN; do not forward these ports on your router.

## Files and services

| Path | Contents | Survives reboot |
| --- | --- | --- |
| `/mnt/<folder>/valkyrie-vms/<vm>/` | `domain.xml` (the VM's libvirt XML, defined again at every boot), `disk.qcow2`, `disk-2.qcow2`…, `nvram.fd` (UEFI variables), `tpm/` (TPM 2.0 state), `snapshots/` | Yes (disk) |
| `/mnt/<folder>/valkyrie-vms/iso/` | Installer ISOs | Yes (disk) |
| `/media/usb/valkyrie-vms/iso/` | Installer ISOs on the boot USB | Yes |
| `/run/valkyrie-vms/ramstore/` | RAM VMs and RAM ISOs, on their own RAM disk capped at half of the server memory | **No** |
| `/etc/libvirt/qemu.conf` | Valkyrie's lines between `# valkyrie: begin` and `# valkyrie: end` | Yes (boot USB) |
| `/var/lib/libvirt/` | libvirt's runtime state and VNC sockets (with libvirt older than 10.10 also links to each VM's `tpm/` folder) | No (rebuilt by the agent) |
| `/var/lib/swtpm-localca/` | swtpm's local certificate authority that signs each virtual TPM; owned by `qemu` | No (recreated at boot; TPM state itself is in the VM folders) |
| `/var/log/libvirt/qemu/<vm>.log` | QEMU's log for each VM | No (RAM) |
| `/var/log/valkyrie-agent.log` | Agent log, including VM events | No (RAM) |

Back up a VM by shutting it down and copying its folder from `/mnt/<folder>/valkyrie-vms/`.

Development checks: `cd system-agent && go test ./internal/vm/`. The libvirt engine was tested end to end against a real libvirtd (QEMU in emulation, no KVM): create, start, console, hardware edits, firewall rules, port forwards, snapshots with and without memory, clone, XML editing, delete (checked to leave no definition, filter, address reservation, port forward, folder, TPM link or log behind, with the disk space returned), and restoring VMs, TPM links and snapshots after libvirt lost its state. KVM speed, Windows setup itself and real passthrough still need a check on real hardware.

## Troubleshooting

| Problem | Check |
| --- | --- |
| Top row says *libvirt is not running* | `doas rc-service libvirtd start`; `doas tail /var/log/libvirt/libvirtd.log`. Not installed: run the installer with **vm**. |
| Page shows an error | `doas rc-service valkyrie-agent status`, `doas rc-service valkyrie-api status`, `doas tail /var/log/valkyrie-agent.log`. |
| VM fails to start | The message shows libvirt's reason; more in `/var/log/libvirt/qemu/<vm>.log`. Typical: a missing ISO (Hardware → Disc: Empty), a PCI device of the same IOMMU group not passed through, too little free RAM. |
| "Not enough free RAM" | Stop another VM, lower this VM's memory, or stop containers. The host OS lives in RAM too. |
| VM is very slow / *Emulated* | VT-x/AMD-V is off; see [above](#cpu-virtualization-vt-x--amd-v-and-iommu). |
| Port forward does not answer | `doas iptables -t nat -S VKVM-PRE` lists the rule; the service inside the VM must listen on the guest port; the VM's own firewall must allow it. |
| NAT VM has no Internet | `doas virsh -c qemu:///system net-list` shows `valkyrie` active; `cat /proc/sys/net/ipv4/ip_forward` is `1`; `doas iptables -t nat -S VKVM-POST` has the MASQUERADE line. Restarting the agent rebuilds the rules. |
| *Autostart failed: No active LAN IPv4 address … after waiting 3m0s* | The server had no LAN address for 3 minutes after boot. Check that Wi-Fi connects (`ip -4 addr show wlan0`, run on the server) and start the VM by hand. Update **Core** if the message has no *after waiting* part: older agents tried only once, before Wi-Fi was up. |
| Routed VM unreachable | The IP must be free and outside the router's DHCP pool. Some routers' "client isolation" blocks proxy ARP; disable it for the server. |
| Bridge option greyed out | `br0` does not exist; create it on Ethernet with `bridge.sh`. |
| Guest ignores **Shut down** | Its OS has no ACPI support or is still in the installer/firmware. Use **Force off**. |
| UEFI option greyed out / Windows refuses to create | `ovmf` was unavailable; `doas apk add ovmf`, then re-run the installer with **vm**. |
| TPM errors when starting | The start error includes the last lines of `/var/log/swtpm/libvirt/qemu/<vm>-swtpm.log`. *Need read/write rights on statedir /var/lib/swtpm-localca*: update **core** (the agent hands that folder to the `qemu` user before each TPM VM starts). swtpm missing: `doas apk add swtpm`, re-run the installer with **vm**. |
| Saving a new CD/DVD fails with `Found duplicate drive address` | Update the [core component](03-core-services.md#install-or-update) from the latest source (shut down running VMs first). Then reload **Manage → Hardware**, add the CD/DVD at the end and save again. There is no need to move it above the existing CD/DVD or change boot order. |
| Windows setup cannot find a disk | The disk uses VirtIO. Hardware → disk bus **SATA**, or select SATA directly in **New VM**. For VirtIO, attach the compatible driver ISO and load its storage driver during Windows setup. |
| Snapshot revert refused | A disk-only snapshot needs the VM off: Force off or shut down first. |
| Console closes at once in Firefox, although the VM runs (*Console disconnected. The VM may have stopped.*) | Fixed on 29 December 2026: run the [update command](02-installer.md), then reload the dashboard with **Ctrl + Shift + R**. |
| Console option fails to load | `novnc` was unavailable; `doas apk add novnc`, then `doas lbu commit`. |
