# 04 · Docker installer and project storage

[Home](../README.md) · [Previous: Homepage](03-homepage-cicd.md) · [Next: Operations](05-operations.md)

The Docker installer gives Valkyrie a dedicated web interface for Compose uploads, live Docker output, and progress for validation, image pulling and startup. The public HTTP homepage remains unprivileged. Every new installation asks for the current Alpine password of `bubun`; no manually generated installer API key is needed.

## 1. Install or update the service

Prerequisites: the Docker daemon and CLI plugin work, Python is installed by the homepage setup, the local admin `bubun` exists, and the LAN IP 192.168.1.100 is assigned to the server. The setup script binds HTTPS to that exact address. Keep the DHCP reservation stable.

For a fresh setup, use the reviewed files copied in guide 02. In the Alpine SSH session:

```sh
doas sh /tmp/valkyrie-setup/installer/setup.sh
```

For a later installer update, use your development computer to pull the latest master, review the changes and copy to a new temporary directory:

```sh
git switch master
git pull --ff-only origin master
scp -O -r alpine/installer bubun@valkyrie.local:/tmp/valkyrie-installer-update
```

Then on Valkyrie:

```sh
doas sh /tmp/valkyrie-installer-update/setup.sh
```

Use an unused destination path for each transfer. Do not update the service while a Compose deployment is running.

The script installs OpenSSL and Linux PAM, creates a dedicated authentication configuration, generates or retains a self-signed TLS certificate, registers its OpenRC service, removes the old installer token if present, and saves the configuration to the Alpine boot archive.

Verify:

```sh
doas rc-service valkyrie-install status
doas openssl x509 -in /etc/valkyrie-install/cert.pem -noout -fingerprint -sha256 -dates
```

Open [https://valkyrie.local:9444/](https://valkyrie.local:9444/) through the homepage sidebar. Compare the presented certificate fingerprint with the one printed in your trusted SSH session before trusting the server or entering the Alpine password. Trust the exact certificate according to your client's certificate-management procedure, or configure a trusted certificate. Do not enter a password after an unexpected certificate change.

This interface has privileged Docker access. Keep it on a trusted LAN, with no internet port forwarding. Uploaded Compose files can mount host directories or the Docker socket, so only approve files you understand and trust.

## 2. Choose a storage destination

| Choice | Project directory | Reboot behavior |
| --- | --- | --- |
| RAM | `/run/valkyrie-install/<project>` | Deleted when RAM is reset |
| USB | `/media/usb/valkyrie-stacks/<project>` | Compose and compatible relative bind-mounted files remain on USB |
| SSD | `/mnt/ssd/valkyrie-stacks/<project>` | Compose and relative bind-mounted files remain on the mounted SSD |

Select **Start after reboot** for USB or SSD projects that should be recreated when the installer service next starts.

> [!IMPORTANT]
> This choice controls the Compose project directory and its relative bind mounts, such as `./data:/data`. It does not relocate Docker's image store, container writable layers or conventional named volumes. Those use the Docker/containerd data root, normally RAM in this setup. Absolute bind paths remain exactly as written. Use persistent bind mounts for necessary data.

USB is writable FAT storage. It lacks normal Linux file ownership/permission semantics, and local users may be able to read Compose files stored there. Use SSD for passwords, databases and applications that require Linux permissions. The special Portainer installation uses an ext4 image file on USB and is independent of these project directories.

### Make an existing SSD available

The installer enables SSD only when an ext4, XFS or Btrfs filesystem from a block device is mounted read-write at `/mnt/ssd`, owned by root and not group/world writable. It never formats or partitions a drive.

Inspect the devices first:

```sh
lsblk -o NAME,SIZE,MODEL,FSTYPE,MOUNTPOINTS
doas blkid
```

If the drive is blank, use a separate disk-preparation procedure after backing up and identifying the target. Do not run a format command on an unidentified disk.

For an already prepared, unmounted **ext4** data partition, use its own UUID from blkid. Install e2fsprogs for checks, create the mountpoint, and edit fstab:

```sh
doas apk add e2fsprogs
doas mkdir -p /mnt/ssd
doas vi /etc/fstab
```

Add the following line with the actual UUID (keep all existing entries):

```fstab
UUID=YOUR_EXISTING_EXT4_UUID /mnt/ssd ext4 defaults,nofail 0 2
```

Then mount and inspect:

```sh
doas mount /mnt/ssd
mount | grep ' /mnt/ssd '
df -h /mnt/ssd
doas ls -ld /mnt/ssd
doas apk cache sync
doas lbu commit
```

The mount must be root-owned without group/world write access. Review ownership before changing permissions, especially if the drive contains existing data. Reboot and verify it is mounted before relying on automatic restore. Do not redirect data into the unmounted RAM mountpoint. Obtain a suitable filesystem and tools if using XFS or Btrfs instead.

## 3. Install your first Compose project

On your client, create a text file named `demo-web.yaml` with this self-contained sample. The example uses port 8088; choose another free port if necessary.

```yaml
services:
  web:
    image: nginx:alpine
    restart: unless-stopped
    ports:
      - "8088:80"
```

In the Docker install web interface:

1. Use a project name such as `demo-web`. Valid project names use lowercase letters, digits, underscores and hyphens, and begin with a letter or digit.
2. Choose RAM for this disposable example. Persistent projects can use USB or SSD with the optional reboot restore checkbox.
3. Upload the YAML file (up to 256 KiB) and preview it locally.
4. Confirm that you trust the file.
5. Click Install and enter your current bubun password in the HTTPS dialog.
6. Watch the output as the installer validates the Compose configuration, pulls required images and starts services. The progress bar tracks stage completion rather than precise image-download percentages.

When it reports Installed, visit [http://valkyrie.local:8088/](http://valkyrie.local:8088/) and check the homepage after its next discovery cycle. On Valkyrie:

```sh
doas docker compose -p demo-web -f /run/valkyrie-install/demo-web/compose.yaml ps
```

To stop and remove the disposable demo containers (without deleting volumes), run:

```sh
doas docker compose -p demo-web -f /run/valkyrie-install/demo-web/compose.yaml down
```

Only one installation can run at a time. If the page is closed, reopen it and select **View latest output**, authenticating again. Logs are temporary and may contain application secrets. Never share sensitive output.

## 4. Persistent example and reboot restore

For an app storing a database or config in a directory, specify a relative bind mount in Compose where suitable:

```yaml
services:
  app:
    image: example/image:tag # Replace with the actual trusted image.
    volumes:
      - ./data:/app/data # Replace with the actual image's documented data directory.
```

This is a pattern, not an executable sample. Choose SSD for files that require Linux filesystem permissions. The Compose file is saved as `compose.yaml` in the selected project directory. On a successful installation with reboot restore checked, the installer writes a `.restore` marker next to it. On startup, the service recreates marked projects on available mounted storage after Docker is ready. Missing images may need to be downloaded.

Named volumes and external storage definitions are left as authored. A database stored in a regular Docker named volume will still be lost on diskless reboot; use an appropriate durable bind mount or a separately backed-up persistent volume. Back up data before changing volume paths or applying new releases.

To check the saved project and restore marker for a USB project named myapp:

```sh
doas ls -la /media/usb/valkyrie-stacks/myapp
doas docker compose -p myapp -f /media/usb/valkyrie-stacks/myapp/compose.yaml ps
```

After reboot, check the mount, installer service, container status and application data. An unavailable drive is skipped rather than silently using a RAM directory. A Compose update can recreate services and may fail after partially starting them; there is no automatic rollback of application state.

## 5. Authentication and maintenance

The password is checked against the current Alpine account using a dedicated PAM service. It is not written into the repository, USB, or installer output. A temporary in-memory session credential allows the browser to read live output without repeating the password on each poll. Every new installation requires the password again. The server limits repeated failed authentication attempts.

The saved HTTPS certificate and private key remain on the host. These are separate from the former installer key that the operator was required to keep, and also separate from the GitHub deploy key used for CI/CD.

See [implementation notes](../alpine/installer/README.md) and the [operations guide](05-operations.md).
