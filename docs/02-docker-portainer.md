# 02 · Docker Engine and USB-backed Portainer

[Home](../README.md) · [Previous: Alpine](01-alpine-install.md) · [Next: Homepage](03-homepage-cicd.md)

> **Using the installer?** Its `docker` and `portainer` components do everything in this guide; see [alpine/README.md](../alpine/README.md). Keep reading for details, manual installation and storage behaviour. Commands below use the reference values (`valkyrie`, `bubun`); substitute your own.

## 1. Install Docker

On Valkyrie using SSH as bubun:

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

## 2. Obtain the reviewed installation files

The repository is private. On a desktop/laptop that has access to it, install [Git](https://git-scm.com/downloads) and [GitHub CLI](https://cli.github.com/), then authenticate with your own account.

```sh
gh auth login
gh auth setup-git
gh repo clone spandanhldr/valkyrie-homelab
cd valkyrie-homelab
git switch master
git pull --ff-only origin master
```

Review the `alpine/` files, then copy the directory to Valkyrie from that same client terminal:

```sh
scp -O -r alpine bubun@valkyrie.local:/tmp/valkyrie-setup
```

Use a new destination directory if that path already exists. The `-O` option uses legacy SCP when the server has no SFTP subsystem. Use the reserved IP if mDNS fails. Keep this checkout for the next guide.

## 3. Install Portainer on the boot USB

The [Portainer installer](../alpine/portainer-usb.sh) is for a fresh diskless host. It creates a dedicated 512 MiB ext4 **image file** on the FAT boot USB for Portainer's database, along with a saved Portainer container image. This gives Portainer Linux filesystem permissions and avoids needing to re-download the image at every boot. It does not create partitions or format your SSD.

The script requires at least 2 GiB free on the mounted boot USB, a running Docker daemon, port 9443 free, and no existing Portainer installation. If you already use Portainer, stop and preserve its existing data before considering migration.

On Valkyrie using SSH:

```sh
df -h /media/usb
doas sh /tmp/valkyrie-setup/portainer-usb.sh
```

The script pulls the `portainer/portainer-ce:lts` image, creates the data image, registers an OpenRC service, saves the package cache and boot configuration, and starts Portainer.

Check the result:

```sh
doas rc-service portainer-usb status
doas docker ps --filter name=portainer
doas df -h /mnt/portainer-usb
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep portainer-usb
```

The service should be started, port 9443 should be published, the ext4 image should be mounted, and both the service and default runlevel registration should be in the boot archive.

Open [https://valkyrie.local:9443/](https://valkyrie.local:9443/) from your client. Portainer generates its own HTTPS certificate by default. Check that you are connecting to your own server before accepting or trusting the certificate. Complete first-time setup, create a strong Portainer-specific admin password, and choose the local Docker environment. Skip Edge Compute if you only manage the local Docker host. If Portainer asks for a first-time setup token, retrieve it privately:

```sh
doas docker logs portainer
```

Do not share the setup token or other credentials. See [Portainer's official CE installation guide](https://docs.portainer.io/start/install-ce/server/docker/linux) for first-time configuration.

## 4. What survives reboot?

| Item | Location | Reboot behavior |
| --- | --- | --- |
| Docker engine and CLI packages | APK world/cache and Alpine boot archive | Reinstalled/restored at boot |
| Portainer saved image | `/media/usb/portainer-usb/portainer.tar` | Loaded by the service if needed |
| Portainer database | `/media/usb/portainer-usb/data.ext4`, mounted at `/mnt/portainer-usb` | Preserved |
| Other Docker images, containers and normal named volumes | Default Docker/containerd storage | Lost with RAM on reboot unless separately restored or stored persistently |
| Application bind-mounted data | Storage path specified in Compose | Persists only if the backing filesystem persists |

Portainer's configuration persists; its retained stack definitions do not guarantee that ordinary Docker containers or volumes are restored automatically after a diskless reboot. Use the Compose installer restore feature in [guide 04](04-docker-installer.md) for projects which need that behavior.

## 5. Reboot checklist

After completing Portainer setup, stop any important workloads cleanly and reboot.

```sh
doas reboot
```

Reconnect over SSH and verify:

```sh
doas rc-service docker status
doas rc-service portainer-usb status
doas docker ps
```

Open Portainer again and confirm the admin login and local environment survived.

If the Portainer setup stopped before saving the service, do not rerun over an existing data image. Review [troubleshooting](05-operations.md#portainer-does-not-start).

Continue to [03 · Homepage and CI/CD](03-homepage-cicd.md).
