# 01 · Install Alpine Linux in diskless mode

[Home](../README.md) · [All guides](README.md) · [The Valkyrie installer →](02-installer.md)

## Before you begin

- A 64-bit Intel or AMD mini PC, a monitor and keyboard for the initial setup.
- A reliable 16 GB or larger USB drive. USB preparation erases the selected USB and its existing files. Back it up and verify the drive before writing.
- An Ethernet connection or a Wi-Fi network supported by the Linux kernel and firmware.
- A computer on the same network for SSH and browser access.
- A router providing DHCP. A fixed LAN IP (DHCP reservation) is optional.

This procedure leaves the internal SSD untouched. If there is an SSD with important data, consider disconnecting it during initial setup.

## 1. Prepare and boot the USB

On your desktop/laptop:

1. Download **Extended x86_64** Alpine Linux from [the official downloads page](https://alpinelinux.org/downloads/). The reference host uses 3.25.1. Prefer a supported stable Extended release and use its matching repositories. Compare the downloaded file hash to the published SHA256 checksum.
2. On Windows, open [Rufus](https://rufus.ie/), select the USB drive and Alpine ISO. Use a writable FAT filesystem and ISO/extraction mode when offered (the boot files must be on a writable filesystem for this diskless setup). Choose a partition scheme compatible with your mini PC firmware. Do not use a raw, read-only ISO filesystem for the final persistent USB.
3. Insert the USB into the mini PC and select it from the firmware boot menu. If boot is blocked by Secure Boot, consult the firmware and Alpine documentation before changing that setting.
4. At the Alpine login prompt, enter `root`. On initial live boot, the default root account has no password. Set a password during setup before using the server remotely.

See Alpine's [installation media guide](https://docs.alpinelinux.org/user-handbook/0.1a/Installing/medium.html) for alternative media preparation methods.

## 2. Run the initial setup

On the mini PC's local Alpine terminal:

```sh
setup-alpine
```

Use these answers. The exact prompt order can vary by Alpine release.

| Prompt | Recommended answer |
| --- | --- |
| Keymap | Your actual keyboard, e.g. `us` for US layout |
| Hostname | `valkyrie` |
| Interface | `eth0` for wired, `wlan0` for Wi-Fi if those are the detected names |
| Wi-Fi network | Select your own SSID and enter its Wi-Fi password |
| IPv4 address | `dhcp` |
| IPv6 | `auto` if supported by your network, otherwise `none` |
| Additional interfaces | `done` once the intended interface is configured |
| Root password | A strong unique password |
| Timezone | `UTC` |
| Proxy | `none` unless required |
| NTP client | `chrony` |
| APK mirror | A reachable HTTPS mirror from the same Alpine release |
| Create user | `admin`, then set a separate strong login password |
| Public SSH key | Optional; use `none` if starting with password login |
| SSH server | `openssh` |
| Disk(s) to use | **`none`** (leave SSD untouched) |
| Configuration storage | `usb` |
| APK cache | `/media/usb/cache` |

Do not choose a disk or a system/data installation mode. The goal is the diskless USB layout described in [What you need](../README.md#what-you-need).

Check network access before proceeding:

```sh
ip -4 addr show
ip route
ping -c 3 192.168.1.1
```

Use the actual gateway from `ip route` if it differs. The router should provide an IP, gateway and DNS. If you want a fixed IP, optionally reserve one for this server's active network interface in the router's DHCP settings. Valkyrie otherwise follows the current LAN IPv4 automatically. A wired and a Wi-Fi adapter have different MAC addresses. Avoid giving both the same address or reserving an address in use by another device.

## 3. Check admin and SSH access

Still on the local console as root:

```sh
id admin
command -v doas
rc-service sshd status
rc-update show default
```

The user created by setup should have admin privileges through `doas`. If it does not, as root configure only this account (do not overwrite unrelated rules):

```sh
apk add doas
mkdir -p /etc/doas.d
printf '%s\n' 'permit admin as root' > /etc/doas.d/admin.conf
chmod 600 /etc/doas.d/admin.conf
```

Test with a separate login as admin before closing the root console. Ensure SSH is enabled:

```sh
rc-update add sshd default
rc-service sshd start
```

From your desktop/laptop terminal (PowerShell on Windows or a Linux terminal):

```sh
ssh admin@192.168.1.100
```

Verify the server host fingerprint on the local console with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` before accepting the SSH prompt. After login, run:

```sh
doas id
```

The result must show UID 0. Use the admin password when prompted. Keep direct root SSH login disabled. Do not expose port 22 through the router's WAN.

## 4. Enable packages and mDNS

> The [installer](02-installer.md)'s `base` component performs this step for you, and also installs the SFTP add-on for WinSCP/FileZilla (`openssh-sftp-server`). Do it by hand only if you are not using the installer.

In the Alpine SSH session:

```sh
cat /etc/apk/repositories
doas sed -i '/\/community$/s/^#//' /etc/apk/repositories
doas apk update
```

Check that the file lists active `main` and `community` URLs for the same stable release. If community is missing entirely, run `doas setup-apkrepos` or edit the file to add the matching community URL. Do not mix edge and stable repositories.

Install Avahi so other devices can reach the hostname on the local network.

```sh
doas apk add avahi avahi-openrc dbus dbus-openrc
doas rc-update add dbus default
doas rc-update add avahi-daemon default
doas rc-service dbus start
doas rc-service avahi-daemon start
```

From the client, test:

```sh
ssh admin@valkyrie.local
```

If the name does not resolve on a Windows or Android client, try the current IP shown in the router, check that both devices use the same LAN, and check router multicast/client-isolation settings. Some clients require mDNS support. Avahi publishes the server name; it does not make remote clients reachable or publish it through different networks.

## 5. Save and verify diskless persistence

The system boot files must be on writable FAT storage, and the root filesystem should be in RAM. In the Alpine SSH session:

```sh
doas apk add lsblk util-linux-misc
lsblk -o NAME,SIZE,MODEL,FSTYPE,MOUNTPOINTS
df -h
free -h
mount | grep '/media/usb'
doas apk cache sync
doas lbu commit
ls -lh /media/usb/
```

Check the following before rebooting:

- `/` is on tmpfs, and `/media/usb` is the 16 GB boot USB.
- `/media/usb/valkyrie.apkovl.tar.gz` exists and is non-empty.
- `/media/usb/cache` exists and contains cached packages.
- The internal SSD has not been used as the OS disk.

If the configuration archive is missing, use `doas setup-lbu` and `doas setup-apkcache` to select the boot USB and APK cache, then repeat the save. Resolve any mount or cache errors before rebooting.

```sh
doas reboot
```

Wait for the server to boot from the USB, reconnect via SSH, and confirm hostname, Wi-Fi/Ethernet, doas and Avahi all work. This reboot is important because changes to a diskless system normally disappear unless saved to the USB.

## Upstream documentation

- [Alpine setup-alpine](https://docs.alpinelinux.org/user-handbook/0.1a/Installing/setup_alpine.html)
- [Alpine local backup](https://wiki.alpinelinux.org/wiki/Alpine_local_backup)
- [Alpine networking](https://wiki.alpinelinux.org/wiki/Configure_Networking)

## Next

- **Recommended:** run the [Valkyrie installer](02-installer.md). It sets up Avahi and SSH, Docker, the core services, the homepage, the secure console, virtual machines and file sharing in one guided run using the hostname and user you chose here (the active LAN IPv4 is detected automatically).
- **Manual alternative:** continue with [06 · Docker Engine](06-docker.md), then [03 · Core services](03-core-services.md) and [05 · Sign-in, Docker apps, terminal and power](05-console-and-docker-apps.md).
