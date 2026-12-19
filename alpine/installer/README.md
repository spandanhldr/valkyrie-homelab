# Valkyrie Docker Installer

Install Docker Compose applications from a browser, choose where the project is stored, see live Docker output, and optionally recreate the project after reboot. Installation uses the existing Alpine Linux administrator password. No separate installer API key is required.

**Web interface:** [https://valkyrie.local:9444/](https://valkyrie.local:9444/)

If hostname resolution is unavailable, use [https://192.168.1.100:9444/](https://192.168.1.100:9444/).

> [!TIP]
> **New server?** Install this together with everything else using the guided [Valkyrie installer](../README.md) (`doas sh install.sh`, component `console`); it applies your own hostname, admin user and IP. This page remains the reference for using the Compose installer, storage, restore, the terminal and power controls. Addresses and commands here use the reference values `valkyrie.local`, `bubun` and `192.168.1.100`; substitute your own.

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
- [Secure integrated dashboard: login and sign-out](#13-secure-integrated-dashboard)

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
- Ports 443, 9444 and 9445 are unused on a fresh install. On an upgrade they may already belong to valkyrie-https and valkyrie-install (older versions use valkyrie-terminal directly).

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
doas cat "$work/backend/authentication/auth.py"
doas cat "$work/backend/docker/server.py"
doas cat "$work/backend/docker/index.html"
doas cat "$work/alpine/installer/portal-setup.sh" "$work/backend/gateway/portal.py" "$work/alpine/installer/portal-openrc"
doas cat "$work/backend/gateway/portal-login.html" "$work/backend/gateway/portal-terminal.html" "$work/backend/gateway/portal-bridge.html" "$work/backend/gateway/portal-terminal-shim.js"
doas cat "$work/alpine/installer/terminal-setup.sh" "$work/alpine/installer/terminal-openrc" "$work/backend/terminal/terminal-connect.sh"
doas cat "$work/alpine/installer/https-setup.sh" "$work/alpine/installer/https-openrc" "$work/alpine/installer/https-nginx.conf"
```

Install or update:

```sh
doas sh "$work/alpine/installer/setup.sh"
```

The setup installs OpenSSL and Linux PAM, copies the installer to `/etc/valkyrie-install`, creates a PAM service for bubun, generates a self-signed TLS certificate if one does not exist, registers the OpenRC service, saves the package cache/configuration to USB and restarts the service. An existing certificate is retained, and the former installer token (if present) is removed. Existing Docker project directories are left in place.

Setup also installs the private console session gateway, ttyd and tmux, preserves the existing hostname and restricts Django to loopback. The terminal shares the PAM-authenticated web session instead of asking for the password again. The gateway serves HTTPS on 443 and 9445. The installer stays on 9444 with fresh password confirmation. The dashboard and terminal reuse the existing installer certificate. See sections 12–13 for verification and usage. Continue to [section 4](#4-verify-and-open-the-interface). You do not need section 3 if the setup succeeded.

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

If you already have a local clone, open that folder and start at git switch master. Review alpine/installer and the corresponding backend sources before transferring them. The repo is private, so an unauthenticated public download URL will not work.

### 3.2 Copy the installer to the server

Still on your computer, ensure the planned destination is unused:

```sh
ssh bubun@valkyrie.local "test ! -e /tmp/valkyrie-installer-src"
```

If the destination already exists, choose a new unused name and change it in both commands below. Create the destination and copy the three matching source directories:

```sh
ssh bubun@valkyrie.local "mkdir /tmp/valkyrie-installer-src"
scp -O -r alpine backend system-agent bubun@valkyrie.local:/tmp/valkyrie-installer-src/
ssh bubun@valkyrie.local
```

The -O option uses classic SCP if SFTP is unavailable. Use the IP address instead if mDNS does not work.

### 3.3 Install on Valkyrie

You are now in the **server terminal**:

```sh
ls -l /tmp/valkyrie-installer-src
doas sh /tmp/valkyrie-installer-src/alpine/install.sh
```

The directory listing should show alpine, backend and system-agent as siblings. Keep the existing hostname and select the console component (and its prerequisites if missing). Answer yes to Update its files on existing installations. Expect the same service status and certificate fingerprint described in section 2. Continue to verification.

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
| [server.py](../../backend/docker/server.py) | HTTPS interface, storage validation, deployment and boot restore |
| [auth.py](../../backend/authentication/auth.py) | Password authentication via PAM |
| [index.html](../../backend/docker/index.html) | Form, preview, password prompt and live output |
| [openrc](openrc) | Installer OpenRC service definition |
| [power.html](../../backend/docker/power.html) | Password confirmation for power actions |
| [terminal-setup.sh](terminal-setup.sh), [terminal-openrc](terminal-openrc), [terminal-connect.sh](../../backend/terminal/terminal-connect.sh) | Private Unix-socket ttyd service running as bubun; attaches to tmux |
| [portal-setup.sh](portal-setup.sh), [portal.py](../../backend/gateway/portal.py), [portal-openrc](portal-openrc) | Trusted PAM verification and RAM-only browser sessions; revocable terminal WebSockets |
| [https-setup.sh](https-setup.sh), [https-openrc](https-openrc), [https-nginx.conf](https-nginx.conf) | Dedicated TLS reverse proxy and HTTP redirect |
| [test_controls.py](../../backend/docker/test_controls.py) | Simulated password and host-power tests; never executes actual shutdown |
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

The top bar contains the terminal, reboot, power-off and user-account icons. The account menu lists the logged-in username and **Sign out**. Follow the secure-console installation in section 13 before using these controls.

### 12.1 Enable the host buttons on an existing server

The normal GitHub deployment updates the page only. For the trusted host services, follow section 13.1 from a **regular SSH connection**, not from the terminal panel that will be restarted. No Docker daemon restart or operating-system reboot is required.

### 12.2 Verify the HTTPS endpoints before password entry

From your already trusted SSH session:

```sh
doas openssl x509 -in /etc/valkyrie-install/cert.pem -noout -subject -fingerprint -sha256 -dates
```

All three administration ports (443, 9444 and 9445) use this existing certificate for **valkyrie.local**. Compare the SHA256 fingerprint using the browser certificate viewer. Establish trust for the exact verified public certificate, following section 4.2. Do not globally disable TLS checking or enter credentials after an unexplained certificate change. You can use a trusted local CA instead. No account or GitHub password belongs in a certificate file.

### 12.3 Open the terminal

1. Open [Valkyrie Console](https://valkyrie.local/) and sign in with username **bubun** and your current Alpine password.
2. Click the terminal icon in the top bar. The panel opens in the same page, below the current view, and attaches automatically to **valkyrie-web**. No second password prompt or saved SSH key is used. If you need to elevate a command, run `doas` normally.
3. Minimize or maximize the panel using the toolbar. Close disconnects the browser only. Reopening resumes the session.
4. If the panel is blocked, verify the certificate and visit [the direct terminal](https://valkyrie.local:9445/) in the **same browser profile**. A signed-out browser sees the terminal connection page with a link back to the dashboard, not a shell or SSH password prompt. Protected terminal requests return 401 until the sign-in completes.

#### Reconnectable shell sessions with tmux

The tmux server belongs to bubun. Shells, working directories, running commands, windows and bounded scrollback survive browser refreshes, temporary Wi-Fi failure, closing the panel and sign-out, provided the host and tmux server are still running. Two authenticated clients may share the session; avoid simultaneous typing.

| Task | Command or keys |
| --- | --- |
| Detach, keeping the shell running | Ctrl+B, release, then D |
| New window | Ctrl+B, C |
| Switch windows | Ctrl+B, N or P |
| Split pane | Ctrl+B, % or " |
| Resume from regular SSH as bubun | `tmux attach-session -t valkyrie-web` |
| List sessions | `tmux list-sessions` |

Test it without affecting any Docker application:

```sh
echo "Valkyrie tmux reconnect test"
sleep 300
```

Close and reopen the panel while the command runs. You should see the same shell and command. Use Ctrl+C to stop the test. Sign out, then sign in again: the tmux session can still be attached, but the signed-out browser's existing terminal socket has been revoked.

**Important:** do not leave a root shell or sensitive output unattended in this shared session. Use `exit` to leave a privileged shell. A host reboot, power-off or termination of tmux ends RAM-backed sessions. Save files to persistent storage; tmux does not write session memory to USB.

### 12.4 Reboot or power off the server

The reboot and power buttons open the separate HTTPS confirmation page at the verified installer origin (9444). Confirm the desired action with the current Alpine admin password. Signing in to the dashboard does not authorize a power action. The same fresh confirmation requirement applies to each Compose installation. Test opening and cancelling the confirmation page without submitting unless a shutdown or reboot is intended. With both console and API upgraded, the trusted installer invokes the Go agent through its root-only Unix socket. If that agent fails, the request fails closed. See [the API/agent guide](../services/README.md) for non-destructive health checks and rollback.

## 13. Secure integrated dashboard

### 13.1 One-time setup or upgrade

**The existing hostname and URLs are unchanged.** Visit https://valkyrie.local/ for the dashboard, https://valkyrie.local:9445/ for the terminal, https://valkyrie.local:9444/ for the installer, and https://valkyrie.local:9443/ for Portainer. HTTP port 80 redirects to the HTTPS homepage.

Browser cookies alone cannot be isolated by TCP port. Instead, the portal uses two independent random browser session credentials. The HttpOnly cookie is scoped to a reserved URL prefix, and a companion proof is kept in browser storage for the exact dashboard origin (HTTPS + hostname + port). Other HTTPS applications on the same hostname cannot read that origin's storage or use the cookie alone. The terminal gets a separate proof using a short-lived one-use ticket via a trusted, origin-checked iframe bridge. No new hostname, DNS record, manually configured client key, or SSH password replay is needed.

Requirements: the already healthy GitHub-connected homepage, Avahi mDNS, Docker installer (including PAM), a fixed 192.168.1.100 LAN IP and a writable USB boot archive. For a fresh installation, complete sections 1–3 first; setup.sh invokes portal-setup.sh automatically.

For an existing system, SSH into Valkyrie and obtain the reviewed latest master checkout using the exact commands in [section 2.2](#22-download-the-current-master-branch), then:

```sh
doas cat "$work/alpine/installer/portal-setup.sh"
doas cat "$work/backend/gateway/portal.py"
doas cat "$work/alpine/installer/terminal-openrc"
doas cat "$work/alpine/installer/https-nginx.conf"
doas sh "$work/alpine/installer/portal-setup.sh"
```

This root-only migration keeps valkyrie.local, removes only the retired automatically added console alias if present, installs the packages, restricts Django to 127.0.0.1:80, moves ttyd behind a private Unix socket, installs the PAM session gateway and reconfigures the existing Nginx gateway. It restarts the homepage, installer, terminal and gateway; it leaves Docker, Portainer, project data, and the deploy key untouched. Save ongoing installer work before upgrading. Active browser sessions disconnect. It saves the APKs and trusted configuration to the USB with `lbu commit`, checks the boot archive and prints the existing installer certificate fingerprint. Do not reboot if the script reports an error or missing archive member.

### 13.2 Verify the HTTPS entry point

```sh
doas rc-service valkyrie-home status
doas rc-service valkyrie-install status
doas rc-service valkyrie-terminal status
doas rc-service valkyrie-portal status
doas rc-service valkyrie-https status
doas netstat -lntp | grep -E ':(80|443|9444|9445) '
doas ls -ld /run/valkyrie-terminal /run/valkyrie-portal
doas ls -l /run/valkyrie-terminal/ttyd.sock /run/valkyrie-portal/gateway.sock
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep -E 'valkyrie-portal|private-dashboard'
```

Expected: all five services started; Django listens only at 127.0.0.1:80, Nginx on 192.168.1.100:80/443/9445, installer on 192.168.1.100:9444; ttyd has no LAN TCP listener. Terminal socket directory is 0700 and owned by bubun; gateway directory is root:nginx 0750. The boot archive includes the private binding marker, portal Python/HTML/JS files and service registrations.

If curl is already installed, verify using the actual public certificate, without a password:

```sh
doas curl --cacert /etc/valkyrie-install/cert.pem --resolve valkyrie.local:443:192.168.1.100 -I https://valkyrie.local/
doas curl --cacert /etc/valkyrie-install/cert.pem --resolve valkyrie.local:443:192.168.1.100 -I https://valkyrie.local/__valkyrie/dashboard
doas curl --cacert /etc/valkyrie-install/cert.pem --resolve valkyrie.local:9445:192.168.1.100 -I https://valkyrie.local:9445/__valkyrie/terminal/document
```

Expected: 200 for the trusted sign-in page at /; 401 for the private dashboard and terminal document without both session credentials. HTTP redirects to https://valkyrie.local/. Once the certificate is verified (section 12.2), log in using bubun. Confirm that the account icon is next to power-off, refresh/reopen the browser, open the terminal without signing in again, and sign out. Test in a private browser window as well: the overview, logs, and direct terminal must not expose data without login.

### 13.3 Session security and lifetime

- PAM checks the existing bubun account via an isolated helper using stdin. No password, SSH login secret, manual key or session credential is saved to USB or GitHub.
- A random 256-bit HttpOnly cookie is Secure, SameSite=Strict, host-only (no Domain attribute) and scoped to /__valkyrie/. Cookie paths reduce ordinary delivery to other apps but are not a hard boundary. A separate 256-bit random companion credential in the dashboard's origin-specific localStorage is also required for every protected dashboard request. The browser's same-origin policy includes the TCP port. Neither credential is sufficient alone. This protects against another port obtaining just the cookie, not against a compromised dashboard origin or a compromised browser.
- A dedicated origin-checked bridge shares a short-lived (30 seconds), single-use ticket only between valkyrie.local:443 and valkyrie.local:9445 using postMessage. The terminal exchanges it for its own independent sessionStorage proof, bound to the original cookie/session. Dashboard and terminal proofs are not interchangeable. The terminal supplies its proof on protected HTTP and WebSocket requests; the gateway forwards only the normal tty protocol to the Unix socket. No credential appears in the URL, or is forwarded to Django or ttyd.
- Login attempts are limited to five per minute globally. Cross-origin login, logout, ticket-exchange and terminal WebSocket requests are blocked. The browser's storage must be enabled for the existing two HTTPS origins.
- Login remains valid for up to 24 hours, or eight hours without authenticated activity; periodic dashboard polling counts as activity. Browser close/reopen normally preserves login until expiry. Server-side session and proof hashes exist only in RAM: host or portal restart requires a fresh login. Sign-out revokes this browser session, all its terminal proofs/tickets and live WebSockets. Other signed-in browser profiles remain separate.
- ttyd runs as bubun and is reachable only via a private Unix socket. It does not receive passwords, browser cookies or companion credentials. No root terminal is granted automatically.
- Installer and power controls still require fresh administrator password confirmation, and retain their independent HTTPS origin on 9444.
- Never port-forward the administration ports to the Internet. Verify the TLS certificate, review trusted source updates, and protect the boot USB and browser profile. Do not put untrusted content on the dashboard or terminal origins.

### 13.4 Troubleshooting and recovery

- **Name doesn't resolve:** check `hostname` (valkyrie) and `doas rc-service avahi-daemon status`. The original name is advertised automatically. If the client blocks mDNS, configure LAN DNS or a client hosts-file entry mapping 192.168.1.100 to valkyrie.local. No additional alias is needed.
- **Certificate or frame error:** compare the SHA256 fingerprint via SSH, then establish trusted TLS for the existing hostname on ports 443, 9444 and 9445. The old separately generated terminal or retired console certificate is no longer used. Do not disable TLS or origin checks.
- **502/503:** inspect `doas tail -n 50 /var/log/valkyrie-portal.log`, `doas tail -n 50 /var/log/valkyrie-https.log` and `doas tail -n 50 /var/log/valkyrie-home.log`. Verify the sockets and run `doas rc-service valkyrie-portal restart` if needed. This revokes current logins.
- **Terminal won't connect:** confirm browser site storage is enabled and both existing HTTPS origins are trusted. Open https://valkyrie.local:9445/ in the same signed-in browser profile. Then `doas tail -n 50 /var/log/valkyrie-terminal.log`, `doas rc-service valkyrie-terminal status`; check the socket and ownership above. Do not open ttyd on a public TCP port as a workaround.
- **Failed upgrade:** keep the SSH session open. Check the script error, review and rerun the same portal-setup.sh when fixed. The private binding should stay enabled; do not restore a wildcard dashboard or legacy unauthenticated gateway. Do not reboot until all services and the USB archive checks pass.

The homepage UI deploys automatically from master through GitHub Actions. Root-level setup is manual by design. The local tests use simulated PAM and local HTTP/WebSocket servers; actual browser iframe/storage and ttyd-client integration, Alpine OpenRC, Unix-socket behavior and certificate trust must be verified on the target with the commands above.


## Optional Backend API and System Agent

The secure gateway can delegate login verification and read-only overview data to the new private API/agent pair. See [installation, verification and rollback](../services/README.md). The Compose installer and power confirmation remain on the existing service with per-operation password verification. With both console and API updated, the fixed power commands are executed by the Go agent; there is no public power API. The same HTTPS hostname and session-proof protections are used.

