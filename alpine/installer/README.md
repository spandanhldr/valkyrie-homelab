# Valkyrie Docker Installer

Install Docker Compose applications from a browser, choose where the project is stored, see live Docker output, and optionally recreate the project after reboot. Installation uses the existing Alpine Linux administrator password. No separate installer API key is required.

**Web interface:** [https://valkyrie.local:9444/](https://valkyrie.local:9444/)

If hostname resolution is unavailable, use [https://192.168.1.100:9444/](https://192.168.1.100:9444/).

> [!IMPORTANT]
> This installer targets the project's diskless Alpine Linux host with OpenRC. It runs with Docker administration privileges. Use only trusted Compose files and a trusted local network. Verify the HTTPS certificate before entering your password. Never forward port 9444 to the Internet.

## Table of contents

- [Prerequisites](#1-prerequisites)
- [Install or update from the existing server](#2-install-or-update-from-the-existing-server)
- [Alternative installation from your computer](#3-alternative-installation-from-your-computer)
- [Verify and open the interface](#4-verify-and-open-the-interface)
- [Install your first Docker application](#5-install-your-first-docker-application)
- [Choose and prepare storage](#6-choose-and-prepare-storage)
- [Create a persistent application and test reboot restore](#7-create-a-persistent-application-and-test-reboot-restore)
- [Update, stop or restore projects](#8-update-stop-or-restore-projects)
- [Understand progress and authentication](#9-understand-progress-and-authentication)
- [Troubleshooting](#10-troubleshooting)
- [File layout and maintenance](#11-file-layout-and-maintenance)
- [Host controls: terminal, reboot and power-off](#12-host-controls-terminal-reboot-and-power-off)
- [Secure integrated dashboard](#13-secure-integrated-dashboard)

## 1. Prerequisites

This README starts with an Alpine Linux host. If you have not installed Alpine yet, use the [Alpine installation guide](../../docs/01-alpine-install.md), then the [Docker and Portainer guide](../../docs/02-docker-portainer.md). Portainer is optional for this installer.

| Requirement | Reference setting |
| --- | --- |
| Operating system | Alpine Linux Extended, diskless installation, OpenRC |
| Server name | `valkyrie` |
| LAN IP | `192.168.1.100` (reserve it in the router's DHCP settings) |
| Local admin | `bubun`, with a working password and `doas` |
| Boot media | Writable FAT USB at `/media/usb`, with `valkyrie.apkovl.tar.gz` |
| Docker | Running Docker Engine and Compose CLI plugin |
| Python | Python 3 |
| Optional SSD | Mounted Linux filesystem at `/mnt/ssd` |
| Ports | TCP 443, 9444 and 9445 free (or occupied by the existing Valkyrie services on update) |
| Local SSH | sshd running on TCP 22, with bubun password login permitted on loopback |

Throughout this guide, **server terminal** means an SSH session on Valkyrie. **Client terminal** means PowerShell, Git Bash or a Linux/macOS terminal on your laptop or desktop. **Browser** means a browser on that client. Copy commands without the surrounding Markdown code fences.

### 1.1 Connect to Valkyrie

Run this on your client:

```sh
ssh bubun@valkyrie.local
```

If that name fails:

```sh
ssh bubun@192.168.1.100
```

Confirm the SSH host fingerprint from your trusted server console. When prompted, use the existing Alpine login password.

### 1.2 Check prerequisites on the server

```sh
hostname
ip -4 addr show
doas id
doas docker version
doas docker compose version
python3 --version
mount | grep ' /media/usb '
ls -lh /media/usb/valkyrie.apkovl.tar.gz
doas netstat -lntp | grep -E ':(443|9444|9445) ' || true
```

Check that:

- The hostname is valkyrie and the active interface has 192.168.1.100. If the IP differs, fix the DHCP reservation before proceeding. The current script is configured for this exact IP and hostname.
- The doas command reports UID 0.
- Docker reports both Client and Server, and Compose prints its version.
- Python is installed and the USB boot archive exists.
- Ports 443, 9444 and 9445 are unused on a fresh install. On an upgrade they may already belong to valkyrie-https, valkyrie-install and valkyrie-terminal.

If Python is absent, install it on the server:

```sh
doas apk add python3
```

If Docker is absent, complete the [Docker installation steps](../../docs/02-docker-portainer.md#1-install-docker). If packages cannot be found, verify that the main and community repositories for your Alpine release are active.

## 2. Install or update from the existing server

**Use this route if you already have Valkyrie's GitHub-connected homepage.** It reuses the existing read-only GitHub deploy key to download a reviewed copy of the installer from master. You will still use your usual Alpine password in the installer.

> [!NOTE]
> If you have a completely fresh server without the homepage deploy key, skip this section and use [section 3](#3-alternative-installation-from-your-computer).

Before an upgrade, make a boot USB backup and let any ongoing Compose installation finish. Restarting the installer can recreate projects marked for automatic restore.

### 2.1 Check the deploy key exists

In your server terminal:

```sh
doas ls -l /etc/valkyrie-host/deploy_key /etc/valkyrie-host/known_hosts
git --version
```

Do not print or copy the private key. If either file is missing, use section 3. These credentials are for GitHub source retrieval and are separate from web installer authentication.

### 2.2 Download the current master branch

Copy the entire following block into the **server terminal**. It creates an unused temporary directory, uses the trusted GitHub host key and read-only deploy key, and checks out the latest master. Nothing is installed yet.

```sh
work=$(doas mktemp -d /tmp/valkyrie-installer.XXXXXX)
doas sh -ec '
    cd "$1"
    export GIT_SSH_COMMAND="ssh -F /dev/null -i /etc/valkyrie-host/deploy_key -o BatchMode=yes -o IdentitiesOnly=yes -o UserKnownHostsFile=/etc/valkyrie-host/known_hosts -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519"
    git init -q
    git fetch --depth=1 git@github.com:spandanhldr/valkyrie-homelab.git refs/heads/master
    git checkout --detach FETCH_HEAD
    git log -1 --oneline
' sh "$work"
printf 'Installer source directory: %s\n' "$work"
```

Expected result: a commit SHA and message, followed by a temporary directory path. Keep the same SSH session open so the variable `work` is still available. If fetching fails, do not bypass SSH host-key verification; use section 3 or check the [homepage GitHub setup](../../docs/03-homepage-cicd.md).

### 2.3 Review and run the setup script

Review the source in the private GitHub repository at the commit printed above. The following commands can also display the downloaded installer files locally. They are trusted root-level source, so only run the installation if you trust the reviewed revision.

```sh
doas cat "$work/alpine/installer/setup.sh"
doas cat "$work/alpine/installer/openrc"
doas cat "$work/alpine/installer/auth.py"
doas cat "$work/alpine/installer/server.py"
doas cat "$work/alpine/installer/index.html"
doas cat "$work/alpine/installer/https-setup.sh" "$work/alpine/installer/https-openrc" "$work/alpine/installer/https-nginx.conf"
```

Install or update:

```sh
doas sh "$work/alpine/installer/setup.sh"
```

The setup installs OpenSSL and Linux PAM, copies the installer to `/etc/valkyrie-install`, creates a PAM service for bubun, generates a self-signed TLS certificate if one does not exist, registers the OpenRC service, saves the package cache/configuration to USB and restarts the service. An existing certificate is retained, and the former installer token (if present) is removed. Existing Docker project directories are left in place.

Setup also installs ttyd and tmux and provisions the separate browser SSH terminal service using its own certificate. The first authenticated terminal connection creates the named tmux session valkyrie-web; later authenticated connections attach to it. It also installs Nginx with a dedicated read-only HTTPS dashboard gateway on port 443. Expected output includes three started service statuses and two distinct SHA256 certificate fingerprints (the gateway reuses the installer certificate). See sections 12 and 13 for usage. Continue to [section 4](#4-verify-and-open-the-interface). You do not need section 3 if this route succeeded.

## 3. Alternative installation from your computer

Use this route on a new server that does not have the homepage deploy key, or whenever you prefer to download and review source on your computer. Do not execute the commands that begin with gh or scp on Valkyrie.

### 3.1 Download the private repository

On the **client terminal**, install [Git](https://git-scm.com/downloads) and [GitHub CLI](https://cli.github.com/) if missing. Authenticate using a GitHub account with access to the private repository.

```sh
gh auth login
gh auth setup-git
gh repo clone spandanhldr/valkyrie-homelab
cd valkyrie-homelab
git switch master
git pull --ff-only origin master
git log -1 --oneline
```

If you already have a local clone, open that folder and start at git switch master. Review the files under alpine/installer before transferring them. The repo is private, so an unauthenticated public download URL will not work.

### 3.2 Copy the installer to the server

Still on your computer, ensure the planned destination is unused:

```sh
ssh bubun@valkyrie.local "test ! -e /tmp/valkyrie-installer-src"
```

If the destination already exists, choose a new unused name and change it in both commands below. Copy the entire installer directory:

```sh
scp -O -r alpine/installer bubun@valkyrie.local:/tmp/valkyrie-installer-src
ssh bubun@valkyrie.local
```

The -O option uses classic SCP if SFTP is unavailable. Use the IP address instead if mDNS does not work.

### 3.3 Install on Valkyrie

You are now in the **server terminal**:

```sh
ls -l /tmp/valkyrie-installer-src
doas sh /tmp/valkyrie-installer-src/setup.sh
```

The directory listing should show setup.sh, server.py, auth.py, index.html, power.html, openrc and the terminal setup/service scripts. Expect the same service status and certificate fingerprint described in section 2. Continue to verification.

## 4. Verify and open the interface

### 4.1 Verify the service and boot archive

In the server terminal:

```sh
doas rc-service valkyrie-install status
doas rc-update show default | grep valkyrie-install
doas netstat -lntp | grep ':9444 '
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep -E 'valkyrie-install|valkyrie-terminal|pam.d/valkyrie-install'
doas openssl x509 -in /etc/valkyrie-install/cert.pem -noout -subject -fingerprint -sha256 -dates
```

Expected results:

- Service status is started and default runlevel contains valkyrie-install.
- TCP 192.168.1.100:9444 is listening.
- The archive contains the installer files, the OpenRC service and runlevel registration, PAM configuration, and terminal service files.
- The certificate subject identifies valkyrie.local; note the SHA256 fingerprint and expiration.

Test HTTPS from the server using its public certificate as the trust anchor:

```sh
doas apk add curl
doas curl --cacert /etc/valkyrie-install/cert.pem https://192.168.1.100:9444/storage
doas apk cache sync
doas lbu commit
```

Expected response resembles the following, with booleans depending on the mounted drives:

```json
{"ram": true, "usb": true, "ssd": false}
```

The request checks the actual HTTPS endpoint without sending your password.

### 4.2 Open the webpage on your computer or phone

Open [the secure dashboard](https://valkyrie.local/#docker) and choose **Docker install** in the left sidebar, or open [Docker install directly](https://valkyrie.local:9444/). See section 13 before using embedded administration.

The generated certificate is self-signed, so the browser may report an untrusted certificate. Open the certificate information, locate its SHA256 fingerprint and compare it with the value shown by the trusted SSH session in section 4.1. Use your client OS/browser's certificate trust procedure for the verified certificate, or configure a trusted certificate. Do not enter the server password if the certificate differs, cannot be verified, or has unexpectedly changed. Do not disable certificate checking across the browser.

**Windows certificate verification option:** If you cannot locate the fingerprint in your browser, securely copy the public certificate from the server over your existing verified SSH connection. This is a public certificate, not the private key.

On Valkyrie:

```sh
certfile=$(mktemp /tmp/valkyrie-installer-cert.XXXXXX)
doas openssl x509 -in /etc/valkyrie-install/cert.pem -outform DER > "$certfile"
printf 'Public certificate path: %s\n' "$certfile"
```

On Windows PowerShell, replace the example suffix below with the exact path printed in your SSH session:

```powershell
scp -O bubun@valkyrie.local:/tmp/valkyrie-installer-cert.XXXXXX .\valkyrie-installer.cer
certutil -hashfile .\valkyrie-installer.cer SHA256
```

Compare the SHA256 hash to the SSH fingerprint (ignore colons and case). Open the verified certificate file in Windows to inspect its subject and validity. If you choose to trust this self-signed certificate in Windows for Chrome/Edge, use the certificate import wizard, select Current User, and explicitly choose Trusted Root Certification Authorities. This adds a trust anchor to your Windows account; only do so for the exact verified certificate from your own trusted server, and remove it if the server is retired or the key compromised. It is also fine to use a certificate issued by a trusted local CA instead.

You should now see a form with **Project name**, **Project storage**, **Compose file**, a trust checkbox, and **Install project**. The output pane shows the current stage, progress bar and live Docker output. There is no persistent installer login key to copy or remember.

## 5. Install your first Docker application

The first example uses RAM so you can safely learn the interface before storing anything on USB or SSD.

### 5.1 Create a Compose file on your computer

Open a text editor (for example Notepad), paste the following, and save it as **demo-web.yaml**. On Windows, choose All files as the file type so Notepad does not append .txt. YAML indentation must use spaces.

```yaml
services:
  web:
    image: nginx:alpine
    restart: unless-stopped
    ports:
      - "8088:80"
```

This downloads a lightweight Nginx container and maps server TCP 8088 to container TCP 80. Before installing, ensure port 8088 is unused on Valkyrie with `doas netstat -lntp | grep ':8088 ' || true`. If it is occupied, use a different free port in the Compose file.

### 5.2 Upload and install in the browser

| Form field | Value |
| --- | --- |
| Project name | `demo-web` |
| Project storage | RAM · temporary |
| Start after reboot | Not available for RAM |
| Compose file | Select demo-web.yaml |
| Trust checkbox | Check after reviewing the YAML |

1. Expand Preview file locally if you want to inspect the contents.
2. Click **Install project**.
3. The confirmation dialog shows your project name, storage and file. Enter the current password of Alpine user **bubun**. Click **Install** in that dialog.
4. Watch the live output through Validate, Pull images and Start services.
5. Wait for **Installed**, with 3 / 3 stages complete.

Open [http://valkyrie.local:8088/](http://valkyrie.local:8088/). You should see the Nginx welcome page. The homepage may discover port 8088 after its next scan.

In the server terminal, inspect the app without exposing passwords:

```sh
doas docker compose -p demo-web -f /run/valkyrie-install/demo-web/compose.yaml ps
```

Expected result: a running web container with port 8088 published.

To remove just this disposable demo's containers and network, run:

```sh
doas docker compose -p demo-web -f /run/valkyrie-install/demo-web/compose.yaml down
```

The Compose file remains in RAM until reboot or manual cleanup. No volume-removal option is used. RAM projects are deliberately temporary.

## 6. Choose and prepare storage

### 6.1 What RAM, USB and SSD mean

| Selection | The installer creates | Typical use | Reboot restore |
| --- | --- | --- | --- |
| RAM | `/run/valkyrie-install/<project>/compose.yaml` | Quick tests | Unavailable |
| USB | `/media/usb/valkyrie-stacks/<project>/compose.yaml` | Small, non-sensitive projects or simple static files | Optional |
| SSD | `/mnt/ssd/valkyrie-stacks/<project>/compose.yaml` | Databases and persistent application files | Optional |

The selection controls the project directory, including relative bind mounts such as ./data. It does **not** move Docker's global image store, container writable layers or default named volumes. In this diskless configuration they normally reside in RAM. Absolute bind paths and external volume definitions remain as authored. For persistent data, use a bind mount on suitable persistent storage. See [Docker bind mounts](https://docs.docker.com/engine/storage/bind-mounts/).

For example:

```yaml
volumes:
  - ./data:/application/data
```

For project myapp on SSD, this maps the server directory /mnt/ssd/valkyrie-stacks/myapp/data into the container path /application/data. Choose the actual path documented by your application's image. The same relative mapping uses the USB project directory if USB is selected. Standard Docker named volumes do not automatically become persistent through this storage selector.

### 6.2 Enable USB storage

On the server:

```sh
mount | grep ' /media/usb '
df -h /media/usb
ls -ld /media/usb
ls -lh /media/usb/valkyrie.apkovl.tar.gz
```

The boot volume must actually be mounted from a block device, read-write, using vfat or ext4; its root must be owned by root and not group/world writable. If it is mounted read-only and is confirmed to be the correct healthy boot USB, remount it:

```sh
doas mount -o remount,rw /media/usb
mount | grep ' /media/usb '
```

Refresh the browser. USB should now be available. Do not use a fallback directory when the drive is absent or remount fails. Check for filesystem errors first.

The boot USB is normally FAT and cannot preserve Linux ownership/permissions per file. Local users may read stored Compose configuration. Use SSD for databases or sensitive configuration, and leave space for boot packages and backups. Portainer's special ext4 image-file storage is a separate setup; this installer does not automatically create an ext4 image for every USB project.

### 6.3 Make an existing SSD available

The installer supports a mounted block device with ext4, XFS or Btrfs. The expected mount path is /mnt/ssd. It will not partition or format a disk for you.

On the server, identify the actual SSD and its filesystem:

```sh
lsblk -o NAME,SIZE,MODEL,FSTYPE,MOUNTPOINTS
doas blkid
```

If those commands are unavailable, install the tools with `doas apk add lsblk util-linux-misc`. If the SSD is blank or has no prepared filesystem, stop before mounting; prepare it in a separate disk-management procedure after backing up and identifying the exact target. This guide will never format a device by guessing a disk name.

For an existing, compatible **ext4** data partition that is not mounted elsewhere, copy its UUID from blkid. Then:

```sh
doas apk add e2fsprogs
doas mkdir -p /mnt/ssd
doas cp /etc/fstab /etc/fstab.before-ssd
doas vi /etc/fstab
```

In vi, press i to insert text. Add a new line with the actual partition UUID and keep the existing entries. Replace the uppercase placeholder below.

```fstab
UUID=YOUR_EXISTING_EXT4_UUID /mnt/ssd ext4 defaults,nofail 0 2
```

Press Esc, type :wq and press Enter to save. Then run:

```sh
doas mount /mnt/ssd
mount | grep ' /mnt/ssd '
df -h /mnt/ssd
doas ls -ld /mnt/ssd
```

Do not continue if mount fails or the mount check returns nothing. The mounted filesystem must be root-owned and not group/world writable. If ownership is different, inspect and understand existing data and permissions before making changes; do not recursively chmod/chown existing application data.

Once the mount is correct, save configuration across reboot:

```sh
doas apk cache sync
doas lbu commit
```

Refresh the installer page; SSD should now be selectable. Verify the mount again after the next reboot before trusting it with durable application data. For XFS/Btrfs, use the correct filesystem-specific tools and fstab options instead of copying the ext4 example.

## 7. Create a persistent application and test reboot restore

This example intentionally stores a small static website in a bind mount on USB. If your SSD is mounted, you may substitute SSD in the UI and /mnt/ssd/valkyrie-stacks in the server commands. Do not proceed until the selected drive is verified as mounted read-write.

### 7.1 Create the project

On your computer, create **demo-persistent.yaml**:

```yaml
services:
  web:
    image: nginx:alpine
    restart: unless-stopped
    ports:
      - "8089:80"
    volumes:
      - ./site:/usr/share/nginx/html:ro
```

Check port 8089 is free. On the server, create the website directory and file on the verified USB:

```sh
doas sh -ec '
    grep -Eq "^/dev/[^ ]+ /media/usb (vfat|ext4) rw(,| )" /proc/mounts
    mkdir -p /media/usb/valkyrie-stacks/demo-persistent/site
    printf "%s\n" "<h1>Valkyrie persistent storage test</h1>" > /media/usb/valkyrie-stacks/demo-persistent/site/index.html
'
```

In your browser choose project name **demo-persistent**, select **USB · persistent**, check **Start after reboot**, upload demo-persistent.yaml, approve the trusted file, and confirm using the bubun password. Wait for Installed.

Open [http://valkyrie.local:8089/](http://valkyrie.local:8089/). It should display the custom heading instead of the Nginx welcome page.

### 7.2 Verify what was saved

On the server:

```sh
doas ls -la /media/usb/valkyrie-stacks/demo-persistent
doas cat /media/usb/valkyrie-stacks/demo-persistent/site/index.html
doas docker compose -p demo-persistent -f /media/usb/valkyrie-stacks/demo-persistent/compose.yaml ps
```

Expect to see compose.yaml, a hidden .restore marker and the site/ directory. The marker is created only on a successful persistent install when Start after reboot is selected.

### 7.3 Reboot and verify recovery

When no other important jobs are running:

```sh
sync
doas reboot
```

Reconnect after the server boots. Confirm:

```sh
doas rc-service docker status
doas rc-service valkyrie-install status
mount | grep ' /media/usb '
doas docker compose -p demo-persistent -f /media/usb/valkyrie-stacks/demo-persistent/compose.yaml ps
```

Allow time for images to download if Docker lost its in-RAM images. Open port 8089 again, and confirm the custom heading remains. Use **View latest output** in the installer, with your password, to check restore output if needed.

The installer recreates marked projects when its service starts. A project on a missing drive is skipped. It does not silently write to an unmounted SSD directory. Data in a plain Docker named volume is still not recovered by this mechanism.

## 8. Update, stop or restore projects

### 8.1 Update an existing app using the browser

Back up important application data first. Edit your Compose YAML on the client, upload it again using the **same project name and storage**, and select the desired Start after reboot setting. Review the file and enter the password. Compose may recreate containers. A failed validation keeps the previous saved configuration. Once a valid file replaces the previous YAML, subsequent pull/start failure may leave a partial update; there is no automated rollback. Keep previous YAML files and backups separately.

If you use the same project name on another mounted destination and the original Compose file is found, the installer refuses the operation. Choose a unique name or plan a proper data migration. It does not copy data from USB to SSD.

### 8.2 Stop the persistent demo and prevent autostart

To stop the example and keep its data, in the server terminal:

```sh
doas sh -ec '
    grep -Eq "^/dev/[^ ]+ /media/usb (vfat|ext4) rw(,| )" /proc/mounts
    rm -f /media/usb/valkyrie-stacks/demo-persistent/.restore
    docker compose -p demo-persistent -f /media/usb/valkyrie-stacks/demo-persistent/compose.yaml down
'
```

Confirm the USB is mounted before touching the marker. This removes only the auto-restore marker and the demo containers/network, keeping compose.yaml and the site files. For another app, use its exact name/path.

To start the demo manually without enabling future automatic restore:

```sh
doas docker compose -p demo-persistent -f /media/usb/valkyrie-stacks/demo-persistent/compose.yaml up -d
```

Enable restore again by uploading the same project with Start after reboot checked. There is currently no separate stop/delete/migrate control in this installer. Use Portainer or trusted SSH commands for advanced management. Never remove volumes or bind-mounted directories unless you intend to delete that application data.

## 9. Understand progress and authentication

| Stage | What the server runs |
| --- | --- |
| Validate | `docker compose config --quiet` against uploaded YAML |
| Pull images | `docker compose pull --ignore-buildable` |
| Start services | `docker compose up -d --wait --wait-timeout 120` |

The service adds the project name, file path, and plain progress output options to those Compose commands. The bar represents the number of completed stages, not the exact percentage of image bytes. Each command can run up to 30 minutes before termination; startup waits up to 120 seconds for the Compose readiness condition. At restore, it validates the saved file, uses local images when available and starts the project, pulling missing images as needed. Only one job runs at a time.

One self-contained .yaml or .yml file up to 256 KiB can be uploaded. Additional .env files, build directories, configs or included Compose files are not uploaded by this UI. If a Compose file requires them, arrange them securely on the server or use another deployment workflow. The latest live output is kept in RAM (up to 65,536 characters), rather than a durable per-job history.

The password dialog checks the current Alpine password for bubun through PAM. This is different from the Portainer admin password or the root password. There is no password stored in project files by the installer. The temporary credential for reading live status is held by the running page, expires after one hour, and is replaced when another authorized watcher signs in; it cannot install another app. Each new install requires the password.

If you close the page, installation continues on the server. Return to Docker install, click **View latest output**, and enter your password again. A service restart or machine reboot interrupts current in-memory work, so wait until a deployment completes before restarting.

## 10. Troubleshooting

All commands below run in the server terminal unless specified otherwise.

### Page does not open, or SSH connection works but the sidebar link fails

```sh
ip -4 addr show
doas rc-service valkyrie-install status
doas netstat -lntp | grep ':9444 '
doas tail -n 60 /var/log/valkyrie-install.log
```

If the setup reported Check LAN address first, correct the router's reservation so the host has 192.168.1.100. If the service is absent, follow sections 1–3. If hostname resolution is the only problem, use the IP URL. Ensure the client is on the same LAN. If port 9444 is occupied by another service, identify that process before changing or stopping anything.

### Certificate error

Use the fingerprint check in section 4. Do not enter the password on an unverified certificate. If the certificate is expired or the server address changed, arrange a reviewed certificate renewal/reconfiguration and update client trust. The setup retains an existing certificate, so rerunning it alone does not renew an expired certificate.

### Password rejected

Make sure you are using bubun's current Alpine password. Test an SSH login and `doas id` locally. After five failed password attempts allow one minute before trying again.

```sh
id bubun
doas cat /etc/pam.d/valkyrie-install
doas apk info -e linux-pam
doas tail -n 60 /var/log/valkyrie-install.log
```

The dedicated PAM file should contain auth and account rules for pam_unix.so. Verify the account and installed PAM libraries before investigating further. Do not print the password, hash, shadow file or any secrets. Do not remove authentication to fix the problem.

### USB or SSD is unavailable

```sh
mount | grep -E ' /media/usb | /mnt/ssd '
df -h
doas ls -ld /media/usb /mnt/ssd
```

Review section 6. The storage check requires a real writable mounted device with supported filesystem and safe directory ownership. A folder alone is not a mounted drive. Refresh the web page after correcting storage.

### Validation, pull or startup fails

Read the live output and identify the failing stage. Common causes include malformed YAML, a missing environment/config file, an unavailable image registry, an incorrect architecture, exhausted RAM, a conflicting host port or a failed service health check. Verify Docker:

```sh
doas docker info
doas docker compose version
free -h
df -h
doas docker ps -a
```

For the RAM demo, inspect the saved project if validation succeeded and it exists:

```sh
doas docker compose -p demo-web -f /run/valkyrie-install/demo-web/compose.yaml config --quiet
doas docker compose -p demo-web -f /run/valkyrie-install/demo-web/compose.yaml ps -a
doas docker compose -p demo-web -f /run/valkyrie-install/demo-web/compose.yaml logs --tail 50
```

Use the actual project's name and path for other installations. Check app logs privately, as they may contain credentials. Do not assume a failed deploy removed every partially created container.

### Installer or application disappears after reboot

```sh
doas rc-update show default | grep valkyrie-install
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep valkyrie-install
mount | grep -E ' /media/usb | /mnt/ssd '
doas rc-service valkyrie-install status
doas docker ps -a
```

If the system installation was not saved, restore the boot USB configuration or reinstall using the guide. If a specific persistent app is missing, verify the Compose file, .restore marker, mount, and image registry accessibility. RAM apps and conventional RAM-backed Docker volumes disappear by design. Re-uploading an app will not recover data that was never saved.

## 11. File layout and maintenance

| Path | Purpose |
| --- | --- |
| [setup.sh](setup.sh) | Installs and saves the host service |
| [server.py](server.py) | HTTPS interface, storage validation, deployment and boot restore |
| [auth.py](auth.py) | Password authentication via PAM |
| [index.html](index.html) | Form, preview, password prompt and live output |
| [openrc](openrc) | Installer OpenRC service definition |
| [power.html](power.html) | Password confirmation for power actions |
| [terminal-setup.sh](terminal-setup.sh), [terminal-openrc](terminal-openrc), [terminal-connect.sh](terminal-connect.sh) | Separate ttyd service and fixed local SSH login |
| [https-setup.sh](https-setup.sh), [https-openrc](https-openrc), [https-nginx.conf](https-nginx.conf) | Dedicated read-only HTTPS dashboard gateway |
| [test_controls.py](test_controls.py) | Simulated password and host-power tests; never executes actual shutdown |
| `/etc/valkyrie-install/` | Installed source, IP and TLS certificate/key |
| `/etc/pam.d/valkyrie-install` | Dedicated PAM configuration |
| `/etc/init.d/valkyrie-install` | Installed OpenRC service |
| `/etc/valkyrie-terminal/` | Terminal certificate, private key, fixed SSH host pin and connector |
| `/etc/valkyrie-https/nginx.conf` | HTTPS gateway configuration (boot archive) |
| `/etc/init.d/valkyrie-https` | Gateway OpenRC service |
| `/var/log/valkyrie-https.log` | Gateway diagnostics in RAM |
| `/etc/init.d/valkyrie-terminal` | Browser terminal OpenRC service |
| `/var/log/valkyrie-terminal.log` | Terminal service diagnostics |
| `/var/log/valkyrie-install.log` | Temporary service errors |
| `/media/usb/valkyrie.apkovl.tar.gz` | Saved Alpine boot configuration |

After changing the host setup, save pending system changes using doas apk cache sync and doas lbu commit. Back up the boot USB and application data regularly. Keep certificates' private keys, GitHub deploy keys, account data and project secrets out of Git.

Changes to alpine/installer are intentionally installed manually with section 2 or 3. They are not applied by the homepage's GitHub Actions deployment. Update this README and the appropriate wiki references in the same commit when installer behavior changes. See [repository instructions](../../AGENTS.md).

Related docs: [Home](../../README.md) · [Operations and recovery](../../docs/05-operations.md) · [Docker Compose trust model](https://docs.docker.com/compose/trust-model/).

## 12. Host controls: terminal, reboot and power-off

The homepage's fixed 40 CSS-pixel top bar displays the actual Linux hostname in uppercase, with terminal, reboot and power-off icons on the right. The Compose installer uses the same compact navigation, and the power confirmation page uses the same header height. Existing installations receive these two HTTPS page updates when the installer setup is rerun from the reviewed source in section 2; the homepage updates automatically through CI/CD. The homepage itself never receives passwords, executes commands or controls power. On the secure dashboard, the terminal opens in a docked bottom panel and Docker install opens within the main content area. Power confirmations still open trusted standalone HTTPS pages in separate tabs.

### 12.1 Enable the host buttons on an existing server

A homepage update from GitHub will show the buttons automatically. It does not provision the privileged backend. Follow **[section 2](#2-install-or-update-from-the-existing-server)** (or section 3 for a fresh server) to download the reviewed master source and run setup.sh. That setup installs the updated power confirmation page, ttyd and its separate OpenRC service, and saves both services to the USB boot archive.

If the installer update succeeded but the terminal setup failed, inspect the error and rerun just the terminal setup from the same reviewed checkout:

```sh
doas sh "$work/alpine/installer/terminal-setup.sh"
```

For the alternate SCP installation route, use `doas sh /tmp/valkyrie-installer-src/terminal-setup.sh`. The first command assumes the work variable from section 2 is still set. The terminal setup installs ttyd and tmux, requires the host's ED25519 SSH public key and a running sshd service, and persists the installed packages and connector on USB. Finish or save commands running in a pre-upgrade plain SSH terminal before rerunning the terminal setup, because the service restart disconnects its current clients. It creates the dedicated system account valterm with no admin groups.

### 12.2 Verify the two HTTPS endpoints before password entry

In the server SSH terminal:

```sh
doas rc-service valkyrie-install status
doas rc-service valkyrie-terminal status
doas netstat -lntp | grep -E ':(9444|9445) '
doas openssl x509 -in /etc/valkyrie-install/cert.pem -noout -fingerprint -sha256 -dates
doas openssl x509 -in /etc/valkyrie-terminal/cert.pem -noout -fingerprint -sha256 -dates
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep -E 'valkyrie-install|valkyrie-terminal'
```

Both services should be started and listening on the configured LAN address. The two certificates have different keys and fingerprints. Verify each certificate against the matching fingerprint using the procedure in section 4 before entering the password. For the terminal, substitute /etc/valkyrie-terminal/cert.pem in that procedure. If a certificate unexpectedly changes, do not enter credentials.

**If the terminal shows permission denied for stderr and then crashes**

This happens when an old service definition tries to redirect stderr as valterm before the log file exists or when the file is owned by root. The corrected OpenRC service creates the log with ownership valterm:valterm and mode 0640 on each start. This is needed on diskless Alpine because /var/log is in RAM.

For an existing installation, apply the updated terminal setup from a fresh reviewed master checkout using section 12.1. For an immediate repair without downloading or reinstalling packages, use the server SSH terminal:


```sh
if ! grep -Fq 'checkpath --file --mode 0640 --owner valterm:valterm "$error_log"' /etc/init.d/valkyrie-terminal; then
    doas sed -i '/^start_pre() {/a\    checkpath --file --mode 0640 --owner valterm:valterm "$error_log" || return 1' /etc/init.d/valkyrie-terminal
fi
doas rc-service valkyrie-terminal restart
doas rc-service valkyrie-terminal status
doas ls -l /var/log/valkyrie-terminal.log
doas lbu include /etc/init.d/valkyrie-terminal
doas lbu commit
```

Expect `status: started` and a log owned by `valterm:valterm` with permissions `-rw-r-----`. If the status is still crashed, run `doas tail -n 50 /var/log/valkyrie-terminal.log` and investigate the new error. The service script, not the temporary log, is saved to USB. No certificate regeneration or administrator privilege for ttyd is needed.

### 12.3 Open the terminal

1. Open the verified [secure dashboard](https://valkyrie.local/) and click the rectangular terminal icon in the top bar. The SSH terminal opens along the bottom; use its minimize, maximize or close controls. The direct terminal address [https://valkyrie.local:9445/](https://valkyrie.local:9445/) remains available for certificate verification or troubleshooting. The IP version is https://192.168.1.100:9445/.
2. Verify the terminal certificate. A real browser terminal prompts for the SSH password of bubun. Authenticate with your existing server login password.
3. Run `whoami` and `hostname`. Expect bubun and valkyrie.
4. Use normal Alpine commands. For a command that requires elevated privileges, run it with doas and enter your password as usual.
5. You are automatically attached to the named tmux session **valkyrie-web** after password authentication. To keep it running, press Ctrl+B, release, then D, or simply close the panel. Reopen the terminal and authenticate again to resume. Do not type exit in the last shell if you intend to keep the session.

The terminal is ttyd running as the unprivileged valterm account, connecting to a pinned local SSH host on 127.0.0.1 using the fixed bubun username. SSH performs login authentication before executing the fixed remote command `exec /usr/bin/tmux new-session -A -s valkyrie-web` as bubun. The tmux server is owned by bubun, not the web-terminal service; every new browser connection still authenticates. SSH escape commands, agent forwarding and port forwarding are disabled for this connection. Browser terminal write access is enabled for the SSH session, cross-origin WebSockets are checked, and the terminal is limited to two concurrent clients. There is no separate terminal password or browser-side SSH private key. Keep port 9445 private to your trusted LAN. Password login must be allowed by sshd for bubun on loopback; if you configured key-only SSH, the terminal will not authenticate until you deliberately configure an appropriate local authentication policy.


#### Reconnectable shell sessions with tmux

The named tmux session keeps its shell, working directory, windows, panes, bounded scrollback and running commands alive when the browser refreshes, the web terminal disconnects, the network is briefly lost or the panel is closed. Assuming the tmux server and OS are still running, even restarting ttyd does not deliberately end the tmux session. Multiple authenticated terminal connections share the same session, so avoid typing simultaneously.

| Task | Default tmux keys or command |
| --- | --- |
| Detach and leave programs running | Ctrl+B, then D |
| Create another shell window | Ctrl+B, then C |
| Switch windows | Ctrl+B, then N (next) or P (previous) |
| Split vertically / horizontally | Ctrl+B, then % / " |
| View scrollback | Ctrl+B, then [; press Q to leave copy mode |
| Resume from regular SSH as bubun | `tmux attach-session -t valkyrie-web` |
| List sessions | `tmux list-sessions` |
| End the current shell/window | `exit` (exiting the last pane ends the session) |

For a safe live test, open the web terminal, authenticate and run:

```sh
pwd
echo "Valkyrie tmux reconnect test"
sleep 300
```

While sleep is running, close the terminal panel, reopen it and sign in again. Expect the same tmux session, output and running command (if fewer than 300 seconds have elapsed). Press Ctrl+C to stop the test. From a separate SSH login as bubun, use `tmux list-sessions` to confirm valkyrie-web.

To upgrade only the browser terminal on an existing installation, obtain a fresh reviewed checkout as in section 2.2, then run:

```sh
doas sh "$work/alpine/installer/terminal-setup.sh"
```

Expect the ttyd service to be started and `tmux -V` to print its installed version. No Docker restart is required. Reconnect to the browser terminal. The script caches the APK and commits the connector configuration to USB, so tmux is available after reboot.

**Session lifetime:** tmux sessions and running processes are in RAM. A host reboot, power-off, or termination of the tmux server ends them; the next connection starts a new session. The setup does not save shell output or process memory to the USB. Store important files on persistent storage and use OpenRC or Docker restart/restore policies for services that must recover after a reboot. Do not leave sensitive commands or privileged shells running unattended in the shared session.

### 12.4 Reboot or power off the server

1. Save important work and commit any intended Alpine system configuration using `doas apk cache sync` and `doas lbu commit` in SSH as appropriate. The power controller does not automatically save all pending system changes.
2. Click the circular arrow for Reboot or the standard power icon for Power off in the fixed top bar. The corresponding confirmation page opens at https://valkyrie.local:9444/power/reboot or https://valkyrie.local:9444/power/poweroff.
3. Verify the installer HTTPS certificate. Review the warning, confirm you want running services to stop, and enter the current bubun administrator password.
4. Click the confirmation button. The server verifies the password using the existing dedicated PAM service, then requests a normal reboot or poweroff. It rejects a power request during a Compose installation or restore and rejects duplicate requests after a power action is accepted.

Restarting can lose unsaved RAM data; power-off may require physical access to turn the server back on. A request accepted message means the OS command was issued, and the browser may disconnect before receiving confirmation. Do not resubmit until you know the host state. There is no forced shutdown or arbitrary command field.

To test safely, open the both confirmation pages and cancel. An incorrect password must not perform the action. Do not submit a valid password with final confirmation unless you actually want the operation. Automated tests mock the power commands so they never shut down a test host.

On a development workstation with Python, run the mocked tests from the component directory:

```sh
cd alpine/installer
python -m unittest -v test_controls
```

For live verification, use the service and certificate checks above and confirm the browser SSH login on Valkyrie. The terminal setup uses Alpine-specific packages and requires verification on the target host.

## 13. Secure integrated dashboard

The regular HTTP overview remains available at http://valkyrie.local/. When you choose Docker install or Terminal from HTTP, the browser navigates in the same tab to https://valkyrie.local/ (standard HTTPS port 443). Once there, both tools open inside the dashboard: Docker install occupies the main view and the independent terminal can remain docked below any view. Prefer bookmarking the HTTPS address.

### 13.1 One-time setup or upgrade

The automatic homepage release deliberately cannot install root infrastructure. From the server SSH terminal, obtain a fresh reviewed checkout using [section 2](#2-install-or-update-from-the-existing-server), then rerun the installer setup:

```sh
doas sh "$work/alpine/installer/setup.sh"
```

For the alternative SCP route use the setup command in section 3. This updates the trusted installer and installs the new gateway. Wait for any ongoing Compose job to finish before running setup. Existing installer and terminal certificates are retained. The gateway uses the existing installer certificate, installs the Alpine nginx package, does not enable the distribution's default nginx service, and creates its own valkyrie-https OpenRC service. If port 443 already has a service, resolve that conflict deliberately; do not stop unrelated services automatically.

### 13.2 Verify the HTTPS entry point

In the server SSH terminal:

```sh
doas rc-service valkyrie-https status
doas netstat -lntp | grep -E ':(443|9444|9445) '
doas /usr/sbin/nginx -t -c /etc/valkyrie-https/nginx.conf
doas openssl x509 -in /etc/valkyrie-install/cert.pem -noout -fingerprint -sha256
doas openssl x509 -in /etc/valkyrie-terminal/cert.pem -noout -fingerprint -sha256
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep valkyrie-https
```

Expect status started, three listeners and successful nginx configuration validation. The archive must include the HTTPS gateway configuration, init script and runlevel entry. The gateway and installer have the same certificate; ttyd uses its separate certificate.

On your client, verify the two SHA256 fingerprints using section 4.2 and section 12.2 and establish browser trust for both certificates before entering your password. Self-signed certificates may block an iframe until trust is established. Do not ignore a certificate mismatch or disable TLS verification. Use the direct URLs in sections 4 and 12 for verification; they also remain available when an embedded panel fails. After trusting the verified certificates, open https://valkyrie.local/ (or https://192.168.1.100/), click Docker install, select a file and storage, then click Install. The existing server-side password prompt and live output remain unchanged. Choose Terminal to open a real SSH session. Switch between Overview and Deployment logs while the terminal remains open; use minimize or maximize without disconnecting. Closing disconnects the SSH client, while the tmux session continues running. Sign in again to reattach.

### 13.3 Design and troubleshooting

- The gateway listens on 192.168.1.100:443 and permits clients from 192.168.1.0/24. It forwards only read-only homepage routes to 127.0.0.1:80. It does not proxy installer or terminal credentials or Docker commands. The installer and terminal retain independent HTTPS origins on ports 9444 and 9445.
- The installer has an explicit /embedded route. Its frame policy permits only the two local HTTPS dashboard origins. Standalone installer and power confirmation responses continue to disallow framing; POST authentication and origin checks are unchanged. Normal dashboard code never reads the frame's password.
- The original ttyd service continues to enforce SSH login and WebSocket origin checks. If the embedded SSH panel is blocked by the browser or ttyd build, verify direct HTTPS access, then inspect the browser console and terminal service log.
- If the HTTPS gateway fails to start, run `doas tail -n 50 /var/log/valkyrie-https.log` and the nginx configuration check above. The HTTP dashboard and direct admin services are still available. The three services are persisted on the boot USB; reboot only after confirming the archive and configuration.
- Reserve port 443 for the gateway. Do not forward 443, 9444, or 9445 to the Internet. New homepage code still deploys automatically through CI/CD; changes to the trusted gateway or installer require a reviewed manual setup.
