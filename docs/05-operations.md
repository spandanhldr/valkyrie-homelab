# 05 · Operations, troubleshooting and recovery

[Home](../README.md) · [Previous: Console and Docker install](04-docker-installer.md) · [Next: Disk management](06-disk-management.md)

## How the services fit together

| Service | What it is | Check |
| --- | --- | --- |
| `valkyrie-agent` | System agent (root): homepage launcher, Docker, Compose, files, terminal, VMs, power | `doas rc-service valkyrie-agent status`, `/var/log/valkyrie-agent.log` |
| `valkyrie-api` | Backend API (`valapi`) | `doas rc-service valkyrie-api status`, `/var/log/valkyrie-api.log` |
| `valkyrie-portal` | Session gateway | `doas rc-service valkyrie-portal status`, `/var/log/valkyrie-portal.log` |
| `valkyrie-https` | nginx on 80/443 | `doas rc-service valkyrie-https status` |
| Django | Started by the agent as `valhome` | `/var/log/valkyrie-home.log` |

If the agent is down, nobody can sign in (passwords are checked by the agent) and the dashboard pages are missing. If the API is down, sign-in fails closed and the dashboard reports *Backend API unavailable*. Details: [core](../alpine/core/README.md#troubleshooting), [console](../alpine/console/README.md#12-troubleshooting).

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
doas rc-service portainer-usb status
```

A service can be intentionally absent if you skipped its installation guide. Check memory use and USB free space. Diskless services can run out of RAM even if the SSD has free space. Docker's data root and default containerd storage share RAM unless separately configured.

| Service | Verification |
| --- | --- |
| Network and SSH | Client can SSH to the IP; `sshd` is started |
| mDNS | Client can resolve and reach valkyrie.local; Avahi is started |
| Docker | `doas docker version` includes Server |
| Homepage | `wget -qO /dev/null http://127.0.0.1/ && echo ok` prints `ok` (on the server only) |
| Dashboard | `https://valkyrie.local/` signs in; Overview shows live metrics |
| Portainer | Container is running and the administration page opens on 9443 |
| Docker install | Storage destinations RAM/USB/SSD show as available |
| Terminal | The header terminal opens a shell as admin |
| Current release | `doas tail -n 30 /var/log/valkyrie-home.log` reports Healthy homepage and Saved on USB |

### Deployment history

After a push, check the [Homepage workflow](https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/homepage.yml) and the local [Deployment logs](http://valkyrie.local/#deployments). Allow approximately two minutes plus application startup and any discovery delay for the server to receive a published release.

```sh
doas tail -n 60 /var/log/valkyrie-home.log
doas cat /run/valkyrie-home/app/release.json
```

The release metadata is available for newer releases. The source SHA is the master commit used by the workflow, whereas the launcher reports the separate publication commit SHA from deploy/homepage. These identifiers differ intentionally. The USB archive's current release is the most recent saved working version.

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
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep -E 'valkyrie-(agent|api|host|install|portal|https)|portainer-usb'
```

Do not include large Docker state directories in lbu. Application data and container images need separate persistence and backups.

| What to back up | Location |
| --- | --- |
| Boot media, configuration and cached APKs | Entire boot USB |
| Homepage cached releases | `/media/usb/valkyrie-home/` |
| App card edits and discovery state | `/media/usb/valkyrie-api/` |
| VM disks, ISOs and TPM state | `/mnt/<folder>/valkyrie-vms/` on each data disk (shut the VM down first) |
| Portainer saved image and database image | `/media/usb/portainer-usb/` |
| USB Compose stacks | `/media/usb/valkyrie-stacks/` |
| Compose stacks and durable app data on disks | `/mnt/<folder>/valkyrie-stacks/` and other explicit bind mounts |
| Git-managed source | Private GitHub repository and a trusted development checkout |

For a consistent boot USB backup, stop workloads gracefully and shut down Valkyrie. Remove the USB only after shutdown and copy or image it on another trusted machine. Store the backup securely; it contains the Alpine account configuration, Wi-Fi credentials, SSH/deploy private keys and installer certificate/private key. Never put it in Git. Back up application databases using their recommended backup procedures before copying their storage, and consider a separate offline or encrypted copy.

To recover from boot USB failure, restore a verified backup or follow the fresh installation guides. Revoke a lost or compromised GitHub deploy key and register a replacement. Restore SSD/application data separately. Test recovery on spare hardware/media if possible.

## Updates and rollback

### Homepage

Update the source in Git and wait for CI/CD. If a new published release fails health checks, the agent tries the previous cached release and suppresses retries of that SHA until a new commit or service restart.

For a healthy but unwanted release, use `git revert <source-commit-sha>` in your development checkout and push to master. Review the revert before pushing.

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

`alpine/`, `backend/` and `system-agent/` are trusted host code. Review the change, copy all three folders from the same revision and re-run the [installer](../alpine/README.md) over SSH, ticking the *update* line for `core` and/or `console` (with `--plain`: *Update its files*). If the new core fails its health check, the installer restarts the previous services and saves nothing. Restarting the agent shuts running VMs down cleanly and restores marked Compose projects.

### Alpine packages and Portainer

Back up first, review Alpine release notes, and use the same stable repository branch for normal package upgrades. Update package caches and commit configuration changes before rebooting. Kernel/release upgrades for diskless Alpine also need the boot media updated according to Alpine's instructions; upgrading APKs alone is not a complete boot-media upgrade.

The Portainer USB installation stores a copy of a particular pulled LTS container image. Pulling a new tag alone does not replace that saved tar archive. Plan a backed-up Portainer update using the [official upgrade instructions](https://docs.portainer.io/start/upgrade/docker) and explicitly update the USB image archive and checksum. Preserve the ext4 data image and service configuration. Do not rerun the fresh installer as an upgrade.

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

Try the current LAN IP instead of hostname.local. Ensure the router's DHCP reservation is correct and both clients are on the same network. For Wi-Fi problems, inspect `ip link`, `dmesg` and `logread`. A missing WLAN interface may require matching firmware or a supported adapter; consider Ethernet during setup. Ensure SSH works before disconnecting the monitor.

### Docker daemon is unavailable

```sh
doas rc-service cgroups status
doas rc-service containerd status
doas rc-service docker status
doas docker info
df -h
```

Start missing services in cgroups, containerd, Docker order. Check the logs and available RAM. If the client works but Docker reports that it cannot connect to the Unix socket, the daemon might not have started. Run `doas docker version` to distinguish daemon failure from permissions.

### Portainer does not start

```sh
doas rc-service portainer-usb status
doas docker ps -a --filter name=portainer
doas docker logs --tail 40 portainer
mount | grep portainer-usb
ls -lh /media/usb/portainer-usb/
```

If the boot archive did not capture the service or the runlevel link, but their installed files exist, explicitly include them and save:

```sh
doas lbu include /etc/init.d/portainer-usb
doas lbu include /etc/runlevels/default/portainer-usb
doas apk cache sync
doas lbu commit
doas rc-service portainer-usb start
```

If setup failed earlier, inspect the existing data image and image archive before retrying. Do not delete or reformat them to fix a startup issue. If Portainer's first-time initialization times out before configuration, check its logs and restart the service, then complete setup promptly. Keep the setup token private.

### Homepage does not start

```sh
doas rc-service valkyrie-agent status
doas tail -n 60 /var/log/valkyrie-home.log
doas netstat -lntp | grep ':80 '
ls -lh /media/usb/valkyrie-home/
wget -S -O /dev/null http://127.0.0.1/
```

The agent needs port `127.0.0.1:80` free, a writable `/media/usb`, a cached release or a reachable GitHub release, and `py3-django`. `no deploy key` in the agent log means the homepage component is not installed. Check the GitHub Actions run and the `deploy/homepage` branch if the first release never arrived, and that the read-only deploy key is still attached. If GitHub host verification changes, verify the published SSH host fingerprint before updating `/etc/valkyrie-host/known_hosts`; never disable verification.

If the resource cards stay dimmed or show `—`, the API could not read that metric; check `/var/log/valkyrie-api.log`. A missing SSD in the Storage card usually means it is not mounted. If the GPU card is missing, check `ls /sys/class/drm/` shows a `card0` and `cat /sys/class/drm/card0/device/uevent` names a driver (`i915`, `xe` or `amdgpu`). Install firmware with `doas apk add linux-firmware-i915` or `linux-firmware-amdgpu`, then `doas lbu commit` and reboot. If an old page persists after a verified deployment, refresh with Ctrl+F5.

### Files

The Files view works on the whole server as the admin user, and as root after **Open as root** and a password check; see the [file manager guide](07-file-manager.md). Remember `/` and the home folder are RAM: files there do not survive a reboot unless they are on a disk (`/mnt/<disk>`), on `/media/usb`, or saved with `doas lbu commit` (for `/etc`). Root actions and errors: `/var/log/valkyrie-agent.log`.

### Virtual machines

See the [VM troubleshooting table](../alpine/vm/README.md#troubleshooting). Quick checks: `doas tail /var/log/valkyrie-agent.log`, and for one VM `doas tail /run/valkyrie-vms/sock/<vm>/qemu.log`.

### Sign-in is refused

```sh
doas rc-service valkyrie-agent status
doas rc-service valkyrie-api status
doas ls -l /etc/valkyrie-install/auth.py /etc/pam.d/valkyrie-install
doas tail -n 30 /var/log/valkyrie-agent.log
```

The password is admin's Alpine password, not Portainer's or root's. After five failures, wait one minute. Never disable authentication or switch the console to plain HTTP.

### Terminal, reboot or power-off do not work

Check the agent and API (above). The terminal needs `tmux` (`apk info -e tmux`). Reboot and power-off refuse a wrong password or a running Docker install. Use SSH to check the state if the server disconnects after a confirmed reboot; do not submit a power action again if its outcome is unknown.

### USB or a disk is not usable for storage

```sh
mount | grep -E ' /media/usb | /mnt/'
df -h
doas ls -ld /media/usb /mnt/*
```

USB must be the writable boot volume with the valkyrie boot archive. A data disk must be mounted read-write directly under `/mnt` with ext4, XFS or Btrfs; the storage list shows the reason when it is not usable. Both mount roots and existing project directories must be owned by root and not writable by group or others. Do not make them world writable or use the unmounted directory for data. Check [disk mounting](../alpine/console/README.md#63-make-an-existing-ssd-available).

### Everything disappeared after reboot

First check whether the correct boot USB/hostname was loaded and the apkovl archive and APK cache exist. Run `doas rc-status` and inspect storage mounts. Alpine system edits require lbu commit. Docker containers, writable layers and normal volumes in RAM naturally disappear after reboot. Portainer restores via its separate OpenRC service; Compose projects are restored by the system agent only if successfully saved to persistent storage with the marker enabled. Check the exact project data paths before creating replacement containers.

## Safe shutdown

Use a normal shutdown to allow services to stop and flush persistent files:

```sh
doas poweroff
```

Wait for power-off before removing the boot USB or SSD. Never unplug the boot drive during an active service or package write.


