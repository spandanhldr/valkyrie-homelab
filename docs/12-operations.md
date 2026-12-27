# 12 · Operations, troubleshooting and recovery

[Home](../README.md) · [All guides](README.md) · [← Watchdog](11-watchdog.md) · [Backend API and session gateway (developers) →](13-backend-api.md)

## How the services fit together

| Service | What it is | Check |
| --- | --- | --- |
| `valkyrie-agent` | System agent (root): homepage launcher, Docker, Compose, files, terminal, VMs, power | `doas rc-service valkyrie-agent status`, `/var/log/valkyrie-agent.log` |
| `valkyrie-api` | Backend API (`valapi`) | `doas rc-service valkyrie-api status`, `/var/log/valkyrie-api.log` |
| `valkyrie-portal` | Session gateway | `doas rc-service valkyrie-portal status`, `/var/log/valkyrie-portal.log` |
| `valkyrie-https` | nginx on 80/443 | `doas rc-service valkyrie-https status` |
| Django | Started by the agent as `valhome` | `/var/log/valkyrie-home.log` |

If the agent is down, nobody can sign in (passwords are checked by the agent) and the dashboard pages are missing. If the API is down, sign-in fails closed and the dashboard reports *Backend API unavailable*. Details: [core](03-core-services.md#troubleshooting), [console](05-console-and-docker-apps.md#12-troubleshooting).

## Daily health checks

All commands in this section run on Valkyrie in the SSH session as admin.

```sh
hostname
ip -4 addr show
df -h
free -h
doas rc-status
doas docker ps
doas rc-service valkyrie-agent status
doas rc-service valkyrie-api status
doas rc-service valkyrie-portal status
doas rc-service valkyrie-https status
```

A service can be intentionally absent if you skipped its installation guide. Check memory use and USB free space. Diskless services can run out of RAM even if the SSD has free space. Docker's data root and default containerd storage share RAM unless separately configured.

| Service | Verification |
| --- | --- |
| Network and SSH | Client can SSH to the IP; `sshd` is started |
| mDNS | Client can resolve and reach valkyrie.local; Avahi is started |
| Docker | `doas docker version` includes Server |
| Homepage | `wget -qO /dev/null http://127.0.0.1/ && echo ok` prints `ok` (on the server only) |
| Dashboard | `https://valkyrie.local/` signs in; Overview shows live metrics |
| Docker install | Storage destinations RAM/USB/SSD show as available |
| Terminal | The header terminal opens a shell as admin |
| Current release | `doas tail -n 30 /var/log/valkyrie-home.log` reports Healthy homepage and Saved on USB |

### Watchdog and network storage

See the [Watchdog guide](11-watchdog.md) for monitors, alerts, restarts, guarded apps, boot ordering and offline SMB recovery. Its root-only configuration is saved with `lbu`; protect boot USB backups because they contain SMB passwords and webhook addresses. History is kept on the boot USB under `/media/usb/valkyrie-agent/`. Check `/var/log/valkyrie-agent.log` for transitions.

### Homepage release

```sh
doas tail -n 60 /var/log/valkyrie-home.log
ls -l /media/usb/valkyrie-home/
```

`Healthy homepage <fingerprint>` and `Saved on USB <fingerprint>` name the running release; `current.zip` is it, `previous.zip` the one before. `Rejecting release` means a new release failed its health check and the previous one kept running.

## Persistence and backups

Alpine's local backup (lbu) saves system configuration changes, package selection and explicitly included files into `/media/usb/valkyrie.apkovl.tar.gz`. Its APK cache contains package files needed to reconstruct the installed software.

After installing packages or changing system configuration:

```sh
doas apk cache sync
doas lbu status
doas lbu commit
sync
```

Check the boot archive when adding custom startup services:

```sh
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep -E 'valkyrie-(agent|api|host|install|portal|https)'
```

Do not include large Docker state directories in lbu. Application data and container images need separate persistence and backups.

| What to back up | Location |
| --- | --- |
| Boot media, configuration and cached APKs | Entire boot USB |
| Homepage cached releases | `/media/usb/valkyrie-home/` |
| App card edits and discovery state | `/media/usb/valkyrie-api/` |
| VM disks, ISOs and TPM state | `/mnt/<folder>/valkyrie-vms/` on each data disk (shut the VM down first) |
| USB Compose stacks | `/media/usb/valkyrie-stacks/` |
| Compose stacks and durable app data on disks | `/mnt/<folder>/valkyrie-stacks/` and other explicit bind mounts |
| Git-managed source | Private GitHub repository and a trusted development checkout |

For a consistent boot USB backup, stop workloads gracefully and shut down Valkyrie. Remove the USB only after shutdown and copy or image it on another trusted machine. Store the backup securely; it contains the Alpine account configuration, Wi-Fi credentials, SSH host keys and the installer certificate/private key. Never put it in Git. Back up application databases using their recommended backup procedures before copying their storage, and consider a separate offline or encrypted copy.

To recover from boot USB failure, restore a verified backup or follow the fresh installation guides. Restore SSD/application data separately. Test recovery on spare hardware/media if possible.

## Updates and rollback

### Homepage

Get newer sources (run `get.sh` again, or copy your changed folders), then run the installer and tick the *update* line for **homepage**. A new release that fails its health check is rejected and the running one stays; the installer stops with the reason.

To go back to the release before the last update (both are on the boot USB), over SSH:

```sh
doas cp /media/usb/valkyrie-home/previous.zip /media/usb/valkyrie-home/incoming.zip
```

The agent checks it within a few seconds and makes it current (`doas tail -n 3 /var/log/valkyrie-home.log`).

Pause polling without stopping the current homepage:

```sh
doas touch /etc/valkyrie-host/paused
```

Resume polling:

```sh
doas rm /etc/valkyrie-host/paused
```

Include the pause file in lbu and commit if it must persist across reboot. When removing a persistent pause, remove its lbu inclusion before committing again.

### Core services and console

`alpine/`, `backend/` and `system-agent/` are trusted host code. Review the change, copy all three folders from the same revision and re-run the [installer](02-installer.md) over SSH, ticking the *update* line for `core` and/or `console` (with `--plain`: *Update its files*). If the new core fails its health check, the installer restarts the previous services and saves nothing. Restarting the agent shuts running VMs down cleanly and restores marked Compose projects.

### Alpine packages

Back up first, review Alpine release notes, and use the same stable repository branch for normal package upgrades. Update package caches and commit configuration changes before rebooting. Kernel/release upgrades for diskless Alpine also need the boot media updated according to Alpine's instructions; upgrading APKs alone is not a complete boot-media upgrade.

## Troubleshooting

### Cannot SSH or open hostname.local

On the local console, inspect:

```sh
ip -4 addr show
ip route
rc-service networking status
rc-service sshd status
rc-service avahi-daemon status
```

Try SSH to the current LAN IP instead of hostname.local. Ensure both clients are on the same LAN and multicast is not blocked by client isolation. A DHCP reservation is optional. For Wi-Fi problems, inspect `ip link`, `dmesg` and `logread`. A missing WLAN interface may require matching firmware or a supported adapter; consider Ethernet during setup. Ensure SSH works before disconnecting the monitor.

If the hostname resolves but the browser reports **connection refused**, check the live listener over SSH:

```sh
doas rc-service valkyrie-https status
doas rc-service valkyrie-portal status
doas cat /run/valkyrie-https/active
doas tail -n 30 /var/log/valkyrie-https.log
```

The marker should show the current IPv4 and subnet. The latest console automatically rebinds after address changes and after reboot. If upgrading from a saved-IP install, connect via SSH at the current IPv4 and follow [the installer upgrade instructions](02-installer.md); select **core** and **console**. Existing hostnames and certificates are preserved. mDNS is local-link discovery, so clients on an isolated guest network or different VLAN may need local DNS instead.

### Docker daemon is unavailable

```sh
doas rc-service cgroups status
doas rc-service containerd status
doas rc-service docker status
doas docker info
df -h
```

Start missing services in cgroups, containerd, Docker order. Check the logs and available RAM. If the client works but Docker reports that it cannot connect to the Unix socket, the daemon might not have started. Run `doas docker version` to distinguish daemon failure from permissions.

### Homepage does not start

```sh
doas rc-service valkyrie-agent status
doas tail -n 60 /var/log/valkyrie-home.log
doas netstat -lntp | grep ':80 '
ls -lh /media/usb/valkyrie-home/
wget -S -O /dev/null http://127.0.0.1/
```

The agent needs port `127.0.0.1:80` free, a writable `/media/usb`, a release in `/media/usb/valkyrie-home/` (`current.zip` or `previous.zip`) and `py3-django`. No release there means the homepage component is not installed: run the installer and tick `homepage`.

If the resource cards stay dimmed or show `—`, the API could not read that metric; check `/var/log/valkyrie-api.log`. A missing SSD in the Storage card usually means it is not mounted. If the GPU card is missing, check `ls /sys/class/drm/` shows a `card0` and `cat /sys/class/drm/card0/device/uevent` names a driver (`i915`, `xe` or `amdgpu`). Install firmware with `doas apk add linux-firmware-i915` or `linux-firmware-amdgpu`, then `doas lbu commit` and reboot. If an old page persists after an update, refresh with Ctrl+F5.

### Files

The Files view works on the whole server as the admin user, and as root after **Open as root** and a password check; see the [file manager guide](09-file-manager.md). Remember `/` and the home folder are RAM: files there do not survive a reboot unless they are on a disk (`/mnt/<disk>`), on `/media/usb`, or saved with `doas lbu commit` (for `/etc`). Root actions and errors: `/var/log/valkyrie-agent.log`.

### Virtual machines

See the [VM troubleshooting table](07-virtual-machines.md#troubleshooting). Quick checks: `doas tail /var/log/valkyrie-agent.log`, and for one VM `doas tail /run/valkyrie-vms/sock/<vm>/qemu.log`.

### Sign-in is refused

```sh
doas rc-service valkyrie-agent status
doas rc-service valkyrie-api status
doas ls -l /etc/valkyrie-install/auth.py /etc/pam.d/valkyrie-install
doas tail -n 30 /var/log/valkyrie-agent.log
```

The password is admin's Alpine password, not root's. After five failures, wait one minute. Never disable authentication or switch the console to plain HTTP.

### Terminal, reboot or power-off do not work

Check the agent and API (above). The terminal needs `tmux` (`apk info -e tmux`). Reboot and power-off refuse a wrong password or a running Docker install. Use SSH to check the state if the server disconnects after a confirmed reboot; do not submit a power action again if its outcome is unknown.

### USB or a disk is not usable for storage

```sh
mount | grep -E ' /media/usb | /mnt/'
df -h
doas ls -ld /media/usb /mnt/*
```

USB must be the writable boot volume with the valkyrie boot archive. A data disk must be mounted read-write directly under `/mnt` with ext4, XFS or Btrfs; the storage list shows the reason when it is not usable. Both mount roots and existing project directories must be owned by root and not writable by group or others. Do not make them world writable or use the unmounted directory for data. Check [disk mounting](05-console-and-docker-apps.md#63-make-an-existing-ssd-available).

### Everything disappeared after reboot

First check whether the correct boot USB/hostname was loaded and the apkovl archive and APK cache exist. Run `doas rc-status` and inspect storage mounts. Alpine system edits require lbu commit. Docker containers, writable layers and normal volumes in RAM naturally disappear after reboot. Compose projects are restored by the system agent when they are saved on the boot USB or a data disk with *Start this project again after a reboot* ticked (see the Saved projects list on the Docker install page). Check the exact project data paths before creating replacement containers.

## Safe shutdown

Use a normal shutdown to allow services to stop and flush persistent files:

```sh
doas poweroff
```

Wait for power-off before removing the boot USB or SSD. Never unplug the boot drive during an active service or package write.
