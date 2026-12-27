# 06 · Docker Engine

[Home](../README.md) · [All guides](README.md) · [← Sign-in, Docker apps, terminal and power](05-console-and-docker-apps.md) · [Virtual machines →](07-virtual-machines.md)

> **Using the installer?** Its `docker` component does everything in this guide; see [The Valkyrie installer](02-installer.md). Keep reading for details, manual installation and storage behaviour. Commands below use the reference values (`valkyrie`, `admin`); substitute your own.

## 1. Install Docker

On Valkyrie using SSH as admin:

```sh
doas apk update
doas apk add docker docker-cli-compose
doas rc-update add cgroups boot
doas rc-update add containerd default
doas rc-update add docker default
doas rc-service cgroups start
doas rc-service containerd start
doas rc-service docker start
doas docker version
doas docker compose version
doas docker info --format '{{.DockerRootDir}}'
doas apk cache sync
doas lbu commit
```

The Docker version command must show both Client and Server. Compose should print a version. Docker's default data directory is normally `/var/lib/docker`, backed by RAM on this diskless host. Containerd may also store images or snapshots under `/var/lib/containerd`. Do not change the global data root as part of this setup.

Run a test image if internet access is available (optional):

```sh
doas docker run --rm hello-world
```

Only administrators should use `doas docker`. Membership in the Docker group or direct access to the Docker socket effectively permits full host control. Keep the dashboard account out of that group.

## 2. What survives reboot?

| Item | Location | Reboot behavior |
| --- | --- | --- |
| Docker engine and CLI packages | APK world/cache and Alpine boot archive | Reinstalled/restored at boot |
| Other Docker images, containers and normal named volumes | Default Docker/containerd storage | Lost with RAM on reboot unless separately restored or stored persistently |
| Application bind-mounted data | Storage path specified in Compose | Persists only if the backing filesystem persists |

Docker's own storage is in RAM. Projects installed from the dashboard's **Docker install** page keep their folder on the boot USB or a data disk, and are pulled and started again at boot when *Start this project again after a reboot* is ticked ([guide 04](05-console-and-docker-apps.md)).

## 3. Reboot checklist

Stop any important workloads cleanly and reboot:

```sh
doas reboot
```

Reconnect over SSH and verify:

```sh
doas rc-service docker status
doas docker info --format '{{.ServerVersion}}'
doas docker ps
```

Docker should be started and print its version. Containers of projects marked for restore come back once their images are pulled again.

## 4. Removing Portainer from an older installation

Earlier versions of Valkyrie offered a `portainer` component. It is no longer part of Valkyrie, and the installer ignores it. Containers, Compose projects and logs are managed on the dashboard (**Containers** and **Docker install**). If your server still has it (`doas rc-service portainer-usb status` answers), remove it over SSH on the server:

```sh
doas rc-service portainer-usb stop          # stops the container and unmounts its database image
doas rc-update del portainer-usb default
doas docker rm portainer
doas docker image rm portainer/portainer-ce:lts
doas lbu include -r /etc/init.d/portainer-usb
doas lbu include -r /etc/runlevels/default/portainer-usb
doas rm -f /etc/init.d/portainer-usb
doas rmdir /mnt/portainer-usb
doas lbu commit
```

Check: `doas rc-status | grep -c portainer` prints `0`, `mount | grep portainer` prints nothing, and `doas tar -tzf /media/usb/$(hostname).apkovl.tar.gz | grep -c portainer` prints `0`.

Its database and saved image stay on the boot USB in `/media/usb/portainer-usb/` (about 0.6 GB: `data.ext4`, `portainer.tar`, `portainer.sha256`). Only when you are sure you no longer need Portainer's settings, delete that folder. This cannot be undone:

```sh
ls -la /media/usb/portainer-usb             # check it is the folder above, and that the service is stopped
doas mount -o remount,rw /media/usb
doas rm -r /media/usb/portainer-usb
```

Continue to [07 · Virtual machines](07-virtual-machines.md) or back to [all guides](README.md).
