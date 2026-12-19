# 05 · Operations, troubleshooting and recovery

[Home](../README.md) · [Previous: Docker installer](04-docker-installer.md)

## Backend API and System Agent

If installation stops with an APK dependency error, use the [API package troubleshooting steps](../alpine/services/README.md#apk-dependency-not-found). The Uvicorn package is named `uvicorn` on Alpine.

If you selected the optional `api` component, check `doas rc-service valkyrie-api status` and `doas rc-service valkyrie-agent status`. The [component guide](../alpine/services/README.md) includes private-socket health checks, exact SSH recovery commands, and USB persistence verification. An unavailable enabled backend intentionally blocks new browser logins until repaired or explicitly disabled over SSH; the existing Linux-password login remains available in legacy mode. After both console and API are updated, the power action is delegated to the root-only agent; an agent outage fails the action rather than falling back. Follow the component guide for explicit rollback.

## Daily health checks

All commands in this section run on Valkyrie in the SSH session as bubun.

```sh
hostname
ip -4 addr show
df -h
free -h
doas rc-status
doas docker ps
doas rc-service valkyrie-home status
doas rc-service portainer-usb status
doas rc-service valkyrie-install status
doas rc-service valkyrie-terminal status
```

A service can be intentionally absent if you skipped its installation guide. Check memory use and USB free space. Diskless services can run out of RAM even if the SSD has free space. Docker's data root and default containerd storage share RAM unless separately configured.

| Service | Verification |
| --- | --- |
| Network and SSH | Client can SSH to the IP; `sshd` is started |
| mDNS | Client can resolve and reach valkyrie.local; Avahi is started |
| Docker | `doas docker version` includes Server |
| Homepage | `wget -qO- http://127.0.0.1/api/services/` returns JSON with scan time and live `system` metrics |
| Portainer | Container is running and the administration page opens on 9443 |
| Installer | HTTPS on 9444 opens, password prompt works, mounted destinations are available |
| Terminal | HTTPS on 9445 opens, SSH login prompts for bubun password |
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
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep -E 'valkyrie-host|valkyrie-home|valkyrie-install|valkyrie-terminal|portainer-usb'
```

Do not include large Docker state directories in lbu. Application data and container images need separate persistence and backups.

| What to back up | Location |
| --- | --- |
| Boot media, configuration and cached APKs | Entire boot USB |
| Homepage cached releases and discovery metadata | `/media/usb/valkyrie-home/` |
| Portainer saved image and database image | `/media/usb/portainer-usb/` |
| USB Compose stacks | `/media/usb/valkyrie-stacks/` |
| SSD Compose stacks and durable app data | `/mnt/ssd/valkyrie-stacks/` and other explicit bind mounts |
| Git-managed source | Private GitHub repository and a trusted development checkout |

For a consistent boot USB backup, stop workloads gracefully and shut down Valkyrie. Remove the USB only after shutdown and copy or image it on another trusted machine. Store the backup securely; it contains the Alpine account configuration, Wi-Fi credentials, SSH/deploy private keys and installer certificate/private key. Never put it in Git. Back up application databases using their recommended backup procedures before copying their storage, and consider a separate offline or encrypted copy.

To recover from boot USB failure, restore a verified backup or follow the fresh installation guides. Revoke a lost or compromised GitHub deploy key and register a replacement. Restore SSD/application data separately. Test recovery on spare hardware/media if possible.

## Updates and rollback

### Homepage

Update the source in Git and wait for CI/CD. If a new published release fails health checks, the launcher tries the previous cached release and suppresses retries of that SHA until a new commit or service restart.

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

### Host scripts and Compose installer

Host-level changes under alpine are reviewed and installed manually. The fresh homepage setup script should not be rerun blindly on an existing host, especially after customizing the OpenRC service. Back up its installed files, retain the existing deploy key, and plan a service restart for reviewed host-code changes. Update the Docker installer using [guide 04](04-docker-installer.md#1-install-or-update-the-service). A service restart can trigger restore of marked projects.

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
doas rc-service valkyrie-home status
doas tail -n 60 /var/log/valkyrie-home.log
doas netstat -lntp | grep ':80 '
ls -lh /media/usb/valkyrie-home/
wget -S -O /dev/null http://127.0.0.1/
```

The launcher needs port 80 free, a writable `/media/usb`, a valid archive or accessible GitHub release, and the configured Alpine dependencies. Check the GitHub Actions run and deploy/homepage branch if the first release never arrived. Confirm the read-only deploy key is still attached. If GitHub host verification changes, verify the published SSH host fingerprint before updating known_hosts; never disable verification to make the fetch work.

A cached release should allow startup without GitHub. A local config override can affect health checks if malformed or if it specifies an IP not assigned to the server. Check that configuration before attempting recovery.

If the resource cards on the Overview stay dimmed or show `—`, the homepage could not read that metric; check `wget -qO- http://127.0.0.1/api/services/` for a `null` section and the launcher log for errors. A missing SSD in the Storage card usually means it is not mounted. If the GPU card is missing, check `ls /sys/class/drm/` shows a `card0` and `cat /sys/class/drm/card0/device/uevent` names a driver (`i915`, `xe` or `amdgpu`); without a loaded GPU driver there is nothing to monitor. Install firmware with `doas apk add linux-firmware-i915` or `linux-firmware-amdgpu`, then `doas lbu commit` and reboot. See [Live host resources](03-homepage-cicd.md#live-host-resources).

If the deployment tab reports an unavailable launcher log, follow [the permission fix](03-homepage-cicd.md#3-enable-readable-deployment-history). If an old favicon or page persists after a verified deployment, refresh with Ctrl+F5.

### File manager

For the desktop-style file manager, install or update the trusted `files` component over SSH once using the [file manager installation steps](../alpine/files/README.md#install-or-update). After migration, visual changes under `homepage/files-ui.html` deploy automatically; backend/authentication changes still require a manual service update. See the [file manager troubleshooting table](../alpine/files/README.md#troubleshooting). Quick checks: `doas rc-service valkyrie-files status`, `doas tail /var/log/valkyrie-files.log`. Remember the home folder is RAM: its files do not survive a reboot.

### Virtual machines

See the [VM troubleshooting table](../alpine/vm/README.md#troubleshooting). Quick checks: `doas rc-service valkyrie-vm status`, `doas tail /var/log/valkyrie-vm.log`, and for one VM `doas tail /run/valkyrie-vms/sock/<vm>/qemu.log`.

### Installer is unavailable or rejects the password

```sh
doas rc-service valkyrie-install status
doas tail -n 50 /var/log/valkyrie-install.log
ip -4 addr show
doas ls -l /etc/pam.d/valkyrie-install
doas cat /etc/pam.d/valkyrie-install
```

The setup requires 192.168.1.100 and the bubun account. Verify the client URL and certificate. The password is the Alpine account password, distinct from Portainer's admin password or the root password. After five failures, wait one minute before trying again. If needed, inspect the PAM and Linux-PAM package configuration using the local console. Never disable authentication or switch the page to plain HTTP.

If opening via IP, use `https://192.168.1.100:9444/`. Requests enforce the configured host and origin.

### Terminal button or power controls do not work

The new top bar can deploy before the trusted host services are installed. Follow [the manual host update](../alpine/installer/README.md#12-host-controls-terminal-reboot-and-power-off). Check:

```sh
doas rc-service valkyrie-install status
doas rc-service valkyrie-terminal status
doas rc-service sshd status
doas tail -n 50 /var/log/valkyrie-terminal.log
doas tail -n 50 /var/log/valkyrie-install.log
doas netstat -lntp | grep -E ':(9444|9445) '
```

Check the respective certificate fingerprints from SSH before entering passwords. The terminal accepts the SSH login for bubun; password authentication must be enabled for that account on local SSH. Power controls reject an incorrect password or a running Compose operation. Use SSH to check state if the server disconnects after confirming a requested reboot. Do not repeatedly submit a power action if its outcome is unknown.

### USB or SSD storage is disabled

```sh
mount | grep -E ' /media/usb | /mnt/ssd '
df -h
doas ls -ld /media/usb /mnt/ssd
```

USB must be the writable boot volume with the valkyrie boot archive. SSD must be a mounted supported Linux filesystem. Both mount roots and existing project directories must meet the installer's root-ownership/write-permission checks. Do not make them world writable or use the unmounted directory for data. Check [SSD mounting](04-docker-installer.md#make-an-existing-ssd-available).

### Everything disappeared after reboot

First check whether the correct boot USB/hostname was loaded and the apkovl archive and APK cache exist. Run `doas rc-status` and inspect storage mounts. Alpine system edits require lbu commit. Docker containers, writable layers and normal volumes in RAM naturally disappear after reboot. Portainer restores via its separate OpenRC service; Compose projects restore via the installer only if successfully saved to persistent storage with the marker enabled. Check the exact project data paths before creating replacement containers.

## Safe shutdown

Use a normal shutdown to allow services to stop and flush persistent files:

```sh
doas poweroff
```

Wait for power-off before removing the boot USB or SSD. Never unplug the boot drive during an active service or package write.


