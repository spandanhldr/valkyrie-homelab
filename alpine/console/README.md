# Console: HTTPS sign-in, Docker install, terminal and power

[Home](../../README.md) · [Installer](../README.md) · [Core](../core/README.md) · [Virtual machines](../vm/README.md) · [Operations](../../docs/05-operations.md)

The **console** component is the only way into the dashboard from your network. It runs nginx on port 443 (port 80 only redirects to it) and the Valkyrie session gateway behind it. After you sign in, every dashboard feature (overview, apps, Docker install, files, virtual machines, terminal, reboot and power-off) goes through the same address, `https://valkyrie.local/`. There are no other dashboard ports; the old ports 9444–9447 are retired.

```text
Browser ──HTTPS 443──▶ nginx ──▶ session gateway ──▶ Django pages (127.0.0.1:80, user valhome)
                                                  └─▶ Backend API (FastAPI, user valapi) ──▶ System agent (root) ──▶ Alpine
```

The examples use the hostname `valkyrie` and admin `admin` from the installer. The LAN address is discovered at runtime. Avahi automatically advertises the current hostname/address over mDNS on the local network.

## Contents

1. [Install or update](#1-install-or-update)
2. [Sign in and check the certificate](#2-sign-in-and-check-the-certificate)
3. [Session security](#3-session-security)
4. [Terminal](#4-terminal)
5. [Install your first Docker application](#5-install-your-first-docker-application)
6. [Choose and prepare storage](#6-choose-and-prepare-storage)
7. [Create a persistent application and test reboot restore](#7-create-a-persistent-application-and-test-reboot-restore)
8. [Update, stop or restore projects](#8-update-stop-or-restore-projects)
9. [Manage containers](#9-manage-containers)
10. [How a Docker install runs](#10-how-a-docker-install-runs)
11. [Reboot and power off](#11-reboot-and-power-off)
12. [Troubleshooting](#12-troubleshooting)
13. [Files on the server](#13-files-on-the-server)
14. [Updates and notifications](#14-updates-and-notifications)
15. [Live server details](#15-live-server-details)

## 1. Install or update

Use the [installer](../README.md) and choose **console**. To migrate an older installation that saved its IP, choose **core** too; both are updated without reinstalling Alpine or changing the hostname. It needs the **core** and **homepage** components. Run it over SSH, not the browser terminal: the gateway restarts and signs everybody out.

```sh
doas sh /tmp/valkyrie-source/alpine/install.sh
```

What [setup.sh](setup.sh) does:

- installs `nginx`, `py3-aiohttp` and `openssl`;
- creates a self-signed certificate for `valkyrie.local` in `/etc/valkyrie-install/` (an existing certificate is kept, so the fingerprint you checked before stays the same);
- installs the gateway ([portal.py](../../backend/gateway/portal.py) and its sign-in page) to `/etc/valkyrie-portal/` as the `valkyrie-portal` service, listening only on `/run/valkyrie-portal/gateway.sock` (owner root, group nginx);
- installs [https-nginx.conf](https-nginx.conf) and [https-run.py](https-run.py) as the `valkyrie-https` service. The supervisor checks the active Ethernet/Wi-Fi (or LAN bridge `br0`) IPv4/subnet every two seconds, binds nginx only to that address, and restarts its listener if DHCP changes either. Without a LAN address it waits without listening; the unauthenticated internal services remain private;
- saves everything to the boot USB and checks the boot archive.

Verify on the server:

```sh
doas rc-service valkyrie-portal status
doas rc-service valkyrie-https status
doas netstat -lntp | grep -E ':(80|443|944[4-7]) '
```

Expected: nginx on the current LAN IPv4 on ports 80 and 443, and on `[::]:80` and `[::]:443` when the LAN has IPv6; nothing on 9444–9447. Django listens on `127.0.0.1:80` only. Run `doas cat /run/valkyrie-https/active` to see the active IPv4, its subnet and the LAN interface's IPv6 addresses (`-` instead of the IPv4 on an IPv6-only LAN). The certificate fingerprint is unchanged when DHCP renews.

### IPv6 clients

Computers that use IPv6 reach the dashboard too, by name and by address:

- **Name:** Avahi answers `<hostname>.local` with the IPv4 and IPv6 addresses whichever way a computer asks (stock Avahi gives IPv6-only answers to IPv6 queries, which left such computers unable to connect). The console component sets `use-ipv6`, `publish-aaaa-on-ipv4` and `publish-a-on-ipv6` to `yes` in `/etc/avahi/avahi-daemon.conf` and changes nothing else there.
- **HTTPS:** nginx listens on `[::]` (link-local addresses cannot be bound one by one) but answers only requests sent to the LAN interface's own IPv6 addresses from the LAN's IPv6 networks (link-local `fe80::/10` and the router's prefixes, taken from the on-link routes); anything else is closed without an answer. A new prefix from the router reloads nginx without dropping connections. Opening `https://[address]/` sends the browser to the name.
- **Addresses from the router:** the server keeps taking its IPv6 addresses from the router's announcements even with forwarding on (`accept_ra` set to 2 on the LAN interface only if it was 1).
- **SMB:** see [file sharing](../../docs/08-file-sharing.md).

Check on the server, then from the other computer:

```sh
doas cat /run/valkyrie-https/active          # IPv4, subnet, IPv6 addresses
grep -E 'use-ipv6|publish-aaaa-on-ipv4|publish-a-on-ipv6' /etc/avahi/avahi-daemon.conf
```

On the other computer: `ping -6 <hostname>.local` (Windows: `ping -6 <hostname>.local`, macOS: `ping6 <hostname>.local`), then open `https://<hostname>.local/`. If the name still does not resolve there, that computer's mDNS is off (Windows: network set to *Private*; Linux: `nss-mdns`/systemd-resolved with mDNS on).

## 2. Sign in and check the certificate

Open [https://valkyrie.local/](https://valkyrie.local/). The browser warns that the certificate is self-signed. Before typing a password, compare the SHA-256 fingerprint the browser shows with the one from the server:

```sh
doas openssl x509 -in /etc/valkyrie-install/cert.pem -noout -fingerprint -sha256
```

Sign in as **admin** with its Alpine password. The password is checked by the system agent through PAM (`/etc/pam.d/valkyrie-install`); it is not the root password. Five attempts per minute are allowed.

If `valkyrie.local` does not resolve, check Avahi and same-LAN multicast first. For a client without mDNS, use a router DHCP reservation plus a local DNS or hosts-file entry mapping `valkyrie.local` to that reserved address; a hosts-file entry does not follow DHCP. Use the hostname for HTTPS because the certificate and session are tied to it. Opening `http://<current-ip>/` redirects to the hostname.

## 3. Session security

- Sign-in sets a path-scoped, HttpOnly, Secure, SameSite=Strict cookie. The dashboard also keeps a second secret (the *proof*) in the browser's local storage and sends it with every request; the cookie alone is not enough. Websockets (terminal, VM console) carry the proof as a subprotocol.
- Changes (POST, PUT, DELETE) must come from `https://valkyrie.local`.
- The gateway forwards only `/__valkyrie/api/v1/...` to the Backend API, with only a few safe headers. Internal routes (`/internal/...`) are never reachable from the browser. File downloads use a single-use ticket valid for 30 seconds.
- A session lasts up to 24 hours, or 8 hours without use. Sign-out, a gateway restart or a reboot ends it, and closes open terminals and consoles (tmux sessions keep running).
- Reboot, power-off and every Docker install ask for the password again.

## 4. Terminal

Click the terminal button in the header. A panel opens with a shell as **admin** inside a tmux session. The shell is started by the system agent on a private pseudo-terminal; there is no ttyd and no separate port. Sessions survive closing the panel, the browser or a network drop, but not a reboot.

**Tabs (sessions).** Each tab is one tmux session of the signed-in account (**admin**). tmux runs one server per Unix account, so the list is kept on the server: every browser and device signed in as that account sees the same tabs, and an SSH login as admin can join them with `tmux attach -t <name>`.

- **+** starts a new session (`shell-2`, `shell-3`, …; the first is `valkyrie`). At most 12.
- Click a tab to switch to it. Each browser remembers the tab it last used.
- Double-click a tab (or press **F2** on it) to rename it: 1–32 letters, digits, `-` or `_`, starting with a letter or digit. **Enter** saves, **Esc** cancels.
- **×** on a tab ends that session after a confirmation: every program in it stops, and its other connections close. Typing `exit` in the last window of a session ends it too. The panel then moves to another tab; with none left, **+** starts a fresh `valkyrie`.
- A number on a tab (for example **2**) shows how many clients are connected to that session: this one plus other browser tabs, devices or SSH logins.
- Hover a tab for a summary. **ⓘ** (Session details) shows the account, running program, folder, connections, windows, start time, last activity and process ID, with **Rename** and **End session…** buttons. The details refresh every 5 seconds while the panel is open.

**Open in a new browser tab.** **↗** opens the current session full-window at `https://<server>/#terminal/<name>`, with the same tabs, so you can keep a terminal beside the dashboard or on a second screen. You can bookmark that address. Both windows show the same session live.

- **Terminal button** (header): opens the panel, and hides it again on a second click. A hidden panel stays connected, so the next click shows the same screen at once. If the panel is minimized, the button restores it.
- **Panel buttons**: **Minimize** shrinks it to its title bar, **Maximize** fills the window, **×** (far right) disconnects this browser; every session keeps running, and the next open reconnects.
- **Copy and paste**: select text and press **Ctrl** + **Shift** + **C** to copy; **Ctrl** + **Shift** + **V** pastes. **Right-click** opens a small menu with **Copy**, **Paste** and **Select all** (the browser asks once whether the page may read the clipboard for *Paste*). Right-clicks are never passed to the program in the terminal, so tmux's own right-click menu does not appear. When tmux mouse mode is on (`set -g mouse on` in `~/.tmux.conf`), a plain drag selects inside tmux; hold **Shift** while dragging to select for copying. tmux's pane and window menus are still on the keyboard: **Ctrl** + **b**, then **>** or **<**.
- **Text size**: with the cursor in the terminal, press **Ctrl** + **Shift** + **+** (or **Ctrl** + **=**) to enlarge, **Ctrl** + **-** to shrink, **Ctrl** + **0** to reset (8–32 px; **Cmd** on a Mac). Only the terminal changes, not the page zoom, and the size is remembered in this browser. The terminal re-fits its columns and rows, and tmux redraws.

> [!NOTE]
> Tabs need the system agent and Backend API from this version. The homepage updates by itself, but until you update **core** with the installer (see [Update an existing installation](#1-install-or-update), tick the *update* line for core) the panel shows *Terminal tabs need the latest core update* and only the `valkyrie` session works.

Check from the server over SSH (as admin):

```sh
tmux ls
```

Expected: one line per tab, for example `valkyrie: 1 windows (created …) (attached)`.

Use SSH, not the browser terminal, to run the installer: it restarts the services the terminal depends on.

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

1. Choosing the file opens **Set up demo-web** (see [5.3](#53-the-setup-window-change-ports-folders-and-variables)). Check the host port and click **Use these settings**. *Review settings…* under the file opens it again.
2. Expand Preview file if you want to inspect the exact file that will be installed. Click **Install project**.
3. The confirmation dialog shows your project name, storage and file. Enter the current password of Alpine user **admin**. Click **Install** in that dialog.
4. Watch the live output through Validate, Pull images and Start services.
5. Wait for **Installed**, with 3 / 3 stages complete.

Open [http://valkyrie.local:8088/](http://valkyrie.local:8088/). You should see the Nginx welcome page. The homepage may discover port 8088 after its next scan.

In the server terminal, inspect the app without exposing passwords:

```sh
doas docker compose -p demo-web -f /run/valkyrie-stacks/demo-web/compose.yaml ps
```

Expected result: a running web container with port 8088 published.

To remove just this disposable demo's containers and network, run:

```sh
doas docker compose -p demo-web -f /run/valkyrie-stacks/demo-web/compose.yaml down
```

The Compose file remains in RAM until reboot or manual cleanup. No volume-removal option is used. RAM projects are deliberately temporary.

### 5.3 The setup window: change ports, folders and variables

Choosing a Compose file on **Docker install** opens a setup window, like an Unraid template, before anything is installed. Nothing reaches the server until you click **Install project**.

**Simple** shows one card per service:

| Setting | What you can change |
| --- | --- |
| Image, Container name, Restart | The image tag (for example `nginx:1.27`), a fixed container name, the restart policy |
| Ports | **Host port** (the port on the server, what you open in the browser), container port and protocol; add or remove ports. Empty host port: Docker picks a free one |
| Folders and volumes | **On the server**: the host folder (suggestions list your mounted disks); `./data` is shown resolved to the project folder. **In the container**, **Read-only**. Docker named volumes are shown by name |
| Variables | `environment:` names and values (values whose names contain *pass*, *secret*, *token* or *key* are hidden while typing) |

Files exported from CasaOS (or similar tools) often contain empty values such as `container_name: ""`, which Docker Compose refuses (*container_name '' does not match pattern*). They are removed as soon as the file is chosen, and the window lists what was removed. `x-casaos:` sections stay; Compose ignores them.

**Container name** is optional. Each container on the server needs its own name, so leave it empty unless you need a fixed one: Docker then names it `<project>-<service>-1`. The same name for two services (*container name "…" is already in use by service*), or the name of an existing container from another project, is marked before installing.

Checks while you edit: a host port already used on the server is marked **Already in use by …** (another container, a VM port forward or a service on the server). Ports 80 and 443 (the dashboard), the same port twice, and invalid ports or paths must be fixed before *Use these settings*. A port already in use is a warning: the install fails while the other service holds it.

**Advanced** is the same form with everything else a service can set, still without writing YAML:

| Section | Settings |
| --- | --- |
| Project (top) | The file's networks (driver, subnet) and Docker volumes |
| Run | Command and entrypoint (a list stays one argument per line, a string stays a string), user, working directory, hostname, pull policy |
| Network | Network mode (Compose networks, host, none, Docker's bridge) and the networks the service joins |
| Starts after | The other services it depends on |
| Resources | Memory limit and reservation (`512m`, `2g`), CPU limit (`1.5`), CPU shares, shared memory |
| Security | Privileged, read-only root filesystem, init process, added capabilities, devices (`/dev/dri:/dev/dri`), labels |

**YAML file** is the Compose file as text, with syntax highlighting and a live check (*Valid YAML · 2 services*, or *Not valid YAML at line 85: …*), for anything the forms do not show (build, healthchecks, logging, port ranges). **Tab** indents with two spaces (YAML does not allow tab characters; with a selection, every line; **Shift+Tab** removes); press **Esc**, then **Tab**, to leave the editor. While the YAML is not valid you stay in this view.

Simple and Advanced edit the same file, so switching between them keeps every change; switching from YAML file reads your text back. Your edits are written into the file with its comments and layout kept; an unchanged file is installed byte for byte. **Preview the file** shows the result.

## 6. Choose and prepare storage

### 6.1 What RAM, USB and SSD mean

| Selection | The installer creates | Typical use | Reboot restore |
| --- | --- | --- | --- |
| RAM | `/run/valkyrie-stacks/<project>/compose.yaml` | Quick tests | Unavailable |
| USB | `/media/usb/valkyrie-stacks/<project>/compose.yaml` | Small, non-sensitive projects or simple static files | Optional |
| A data disk (SSD, HDD, NVMe, USB disk…) | `/mnt/<folder>/valkyrie-stacks/<project>/compose.yaml` | Databases and persistent application files | Optional |

The selection controls the project directory, including relative bind mounts such as ./data. It does **not** move Docker's global image store, container writable layers or default named volumes. In this diskless configuration they normally reside in RAM. Absolute bind paths and external volume definitions remain as authored. For persistent data, use a bind mount on suitable persistent storage. See [Docker bind mounts](https://docs.docker.com/engine/storage/bind-mounts/).

For example:

```yaml
volumes:
  - ./data:/application/data
```

For project myapp on a disk mounted at /mnt/data, this maps the server directory /mnt/data/valkyrie-stacks/myapp/data into the container path /application/data. Choose the actual path documented by your application's image. The same relative mapping uses the USB project directory if USB is selected. Standard Docker named volumes do not automatically become persistent through this storage selector.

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

The boot USB is normally FAT and cannot preserve Linux ownership/permissions per file. Local users may read stored Compose configuration. Use a data disk for databases or sensitive configuration, and leave space for boot packages and backups.

### 6.3 Make an existing SSD available

Docker install lists **every disk mounted directly under `/mnt`** (any SSD, HDD, NVMe or USB disk), by device, model and free space. A disk is usable when it is mounted read-write with ext4, XFS or Btrfs and its folder is owned by root; others are listed as *not usable* with the reason (exFAT, NTFS and FAT have no Linux permissions). Docker install does not partition or format disks; the easiest way is the [Disks page](../../docs/06-disk-management.md#example-prepare-a-new-ssd-for-docker-and-vms): format if needed, then **Mount…** with any folder name and *Mount it again at every boot*. The manual steps over SSH follow, using `/mnt/ssd` as the example folder.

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

Refresh the Docker install page; SSD should now be selectable. Verify the mount again after the next reboot before trusting it with durable application data. For XFS/Btrfs, use the correct filesystem-specific tools and fstab options instead of copying the ext4 example.

## 7. Create a persistent application and test reboot restore

This example intentionally stores a small static website in a bind mount on USB. If a data disk is mounted, you may choose it in the UI and use /mnt/<folder>/valkyrie-stacks in the server commands. Do not proceed until the selected drive is verified as mounted read-write.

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

In your browser choose project name **demo-persistent**, select **USB · persistent**, check **Start after reboot**, upload demo-persistent.yaml, approve the trusted file, and confirm using the admin password. Wait for Installed.

Open [http://valkyrie.local:8089/](http://valkyrie.local:8089/). It should display the custom heading instead of the Nginx welcome page.

### 7.2 Verify what was saved

On the server:

```sh
doas ls -la /media/usb/valkyrie-stacks/demo-persistent
doas cat /media/usb/valkyrie-stacks/demo-persistent/site/index.html
doas docker compose -p demo-persistent -f /media/usb/valkyrie-stacks/demo-persistent/compose.yaml ps
```

Expect to see compose.yaml, a hidden .restore marker and the site/ directory. **Start this project again after a reboot** is ticked by default for USB and data disks. The marker is written as soon as the uploaded file passes validation, so a project whose first start fails (for example an `airflow-init` container that exits with an error) is still tried again at boot. Untick it to keep only the files.

### 7.3 Reboot and verify recovery

When no other important jobs are running:

```sh
sync
doas reboot
```

Reconnect after the server boots. Confirm:

```sh
doas rc-service docker status
doas rc-service valkyrie-agent status
mount | grep ' /media/usb '
doas docker compose -p demo-persistent -f /media/usb/valkyrie-stacks/demo-persistent/compose.yaml ps
```

Allow time for images to download if Docker lost its in-RAM images. Open port 8089 again, and confirm the custom heading remains. The **Docker install** page shows the latest output, including the restore output.

Docker runs from RAM, so after every reboot its images and containers are gone; only the project folder on USB or the disk remains. The system agent first mounts the disks kept at boot, waits until Docker answers (up to 3 minutes), then pulls and starts each marked project in turn. A project that fails is tried twice more, 30 seconds apart, in case the network was still coming up. The agent log shows each step:

```sh
doas grep -i 'restor' /var/log/valkyrie-agent.log
```

Expected: `Restoring Compose project <name> from disk:<folder>` per project; `Compose restore: <name> failed` if it still failed after the retries (its output is on the **Docker install** page). A project on a missing drive is skipped. It does not silently write to an unmounted SSD directory. Data in a plain Docker named volume is still not recovered by this mechanism.

## 8. Update, stop or restore projects

### 8.0 Saved projects on the Docker install page

Below the install form, **Saved projects** lists every project folder Valkyrie finds on RAM, the boot USB and every mounted data disk, even when Docker has no containers for it (for example after a reboot without the restore tick):

| Column / button | Does | Password |
| --- | --- | --- |
| Containers | `2 of 3 running`, or *Not started* when Docker has no containers for it | – |
| After a reboot → *Start again* | Adds or removes the `.restore` marker (not available for RAM) | No |
| Start / Restart / update | Runs the saved `compose.yaml`: validate, pull missing images, `up -d` | Yes |
| Stop | `docker compose stop` (containers stay) | No |
| Remove containers | `docker compose down`: containers and networks go; files, named volumes and images stay | Yes |
| Delete | `docker compose down`, then deletes the whole project folder (compose.yaml and bind-mounted data such as `./data`). Cannot be undone. Tick **Also delete their Docker volumes and images** to free the most space: `down --volumes`, then each of the project's images is removed (an image another container still uses is kept and named in the output) | Yes |

**Delete several at once:** tick the boxes in the first column (the header box selects all), then **Delete selected (n)…**. One password; the projects are deleted one after another and the output panel shows each. A project whose `docker compose down` fails is kept and named at the end.

The output of Start, Stop, Remove containers and Delete shows in the output panel above.


### 8.1 Update an existing app using the browser

Back up important application data first. Edit your Compose YAML on the client, upload it again using the **same project name and storage**, and select the desired Start after reboot setting. Review the file and enter the password. Compose may recreate containers. A failed validation keeps the previous saved configuration. Once a valid file replaces the previous YAML, subsequent pull/start failure may leave a partial update; there is no automated rollback. Keep previous YAML files and backups separately.

If you use the same project name on another mounted destination and the original Compose file is found, Docker install refuses the operation. Choose a unique name or plan a proper data migration. It does not copy data from USB to SSD.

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

Enable restore again with the *Start again* box in **Saved projects** (or by uploading the same project with Start after reboot checked). To stop, start, edit or remove the containers of a project, use the [Containers page](#9-manage-containers); to change the project itself, upload its edited Compose file again. Never remove volumes or bind-mounted directories unless you intend to delete that application data.

## 9. Manage containers

Open **Containers** in the sidebar, or click a container on the Overview. The list on the left shows every container (running first); the right side has three tabs.

**Saved projects · not started** (below the containers, with *All* or *Stopped*): Compose projects saved on the boot USB or a data disk for which Docker has no containers. This is normal right after a reboot: Docker keeps images and containers in RAM, so they are gone, while the project folder and its `compose.yaml` stay on the drive. Choose one to see where it is kept, tick *Start this project again after a reboot*, press **Start** (password): it pulls the images and creates the containers, and they then appear in the list above, or **Delete…** (password; same as Delete in [8.0](#80-saved-projects-on-the-docker-install-page)). Saved projects have checkboxes too: **Select all** includes them, and the selection bar offers **Delete projects… (n)**, with the option to delete their Docker volumes and images.

**Overview** shows the status, health, image, start time, restart policy, command, limits, published ports (with an *Open* link), volumes, networks, environment and labels. Values of variables whose names contain *pass*, *secret*, *token* or *key* are hidden until you click **Show secret values**.

**Actions** (top right): **Start**, **Stop**, **Restart**, **Pause**/**Resume** and **Kill** work at once and need no password. Stop and restart give the container 10 seconds to exit before Docker forces it. **Remove** asks for the password; *Also delete its anonymous volumes* is off by default, and named volumes and host folders are never deleted.

**Several containers at once:** tick the boxes beside containers in the list (ticking does not open them), or tick **Select all** to select every container the search and *All/Running/Stopped* filter currently show. A bar appears above the list with **Start**, **Stop**, **Restart**, **Pause**, **Resume**, **Kill** and **Remove…**. Each button acts only on the selected containers it applies to: with two running and one stopped container selected, **Stop (2)** stops the running two. Hover a button to see which containers it will change. The confirmation dialog lists them; **Remove…** asks for the password once for the whole selection. The system agent works through them one after another (up to 100), shows each step, and carries on if one fails; the dialog then names the containers Docker refused and why. The list refreshes every 10 seconds, and again before a bulk action, so changes made elsewhere (for example `docker` on the server) are taken into account. Only one container change runs at a time; starting another while one runs shows *Another container change is still running.*

**Logs** shows the last 100 to 5,000 lines and follows new output every 2 seconds. Error output (stderr) is shown in orange. You can filter lines, show timestamps, turn wrapping off, and **Download** the lines on screen as a `.log` file.

**Edit** changes everything about the container:

| Section | Settings |
| --- | --- |
| General | Name, image, command, entrypoint, working folder, user, hostname, TTY, keep standard input open |
| Ports | Host port (empty: Docker picks one), container port, TCP/UDP/SCTP, host IP |
| Volumes | Host folder, named volume or RAM (tmpfs), container path, read-only |
| Environment | Name/value rows, or **Edit as text** to paste a `.env` file |
| Network | Network mode (bridge, host, none or your Docker networks), extra networks, DNS servers, extra hosts |
| Restart and resources | Restart policy (and maximum retries for *on failure*), memory limit in MB, CPU limit in cores |
| Security and devices | Privileged, add/drop capabilities, devices such as `/dev/dri` |
| Labels | Name/value rows |

**Save and recreate…** asks for the password and offers *Pull the latest version of the image first* (this is also how you update a container to a newer image). Docker cannot change most settings of an existing container, so the system agent:

1. downloads the image if needed;
2. stops the container and renames it to `<name>-valkyrie-old`;
3. creates the new container with your settings and joins the extra networks;
4. starts it (if the old one was running);
5. removes the old container.

If Docker refuses the settings or the new container does not start, the new one is deleted and the old one gets its name back and is started again; the dialog shows Docker's reason. Settings the form does not show (health checks, log options, sysctls, ulimits, security options) are kept. Anonymous volumes are reused, so their data stays.

> [!IMPORTANT]
> Anything stored inside the container but not in a volume is lost when it is recreated, exactly as with `docker compose up` after a change. Containers of a Compose project show a warning: the next Docker install of that project replaces your changes with the Compose file.

Check from the server, for example:

```sh
doas docker inspect NAME --format '{{.Config.Image}} {{json .HostConfig.PortBindings}} {{.HostConfig.RestartPolicy.Name}}'
doas docker ps -a --filter name=valkyrie-old
```

The second command should list nothing once an edit has finished. If an edit was interrupted by a reboot, a stopped `<name>-valkyrie-old` container may remain: rename it back with `doas docker rename NAME-valkyrie-old NAME` (if no new `NAME` exists) or remove it.

## 10. How a Docker install runs

| Stage | What the system agent runs |
| --- | --- |
| Validate | `docker compose config --quiet` |
| Pull images | `docker compose pull --ignore-buildable` |
| Start services | `docker compose up -d --wait --wait-timeout 120` |

The agent adds the project name, the file path and plain progress output. The bar counts completed stages, not image bytes. Each command can run for up to 30 minutes. Only one install or restore runs at a time, and none starts while a reboot or power-off is pending.

One self-contained `.yaml` or `.yml` file up to 256 KiB can be uploaded. `.env` files, build directories and included Compose files are not uploaded; put them on the server yourself if a file needs them. The latest output (up to 64 KiB) is kept in RAM and shown on the page; closing the page does not stop the install.

Every install asks for the Alpine password of admin again. No password is stored.

## 11. Reboot and power off

The header (top bar) shows, at the right, the time of the last app scan (green dot: the last refresh worked; amber: it reported an error; orange: the server did not answer) and the server's uptime below it; they are hidden on phone-width screens. Next to them is the **bell** with the number of unread notifications ([section 14](#14-updates-and-notifications)). It also has **Reboot** and **Power off** buttons. Each opens a dialog that asks for the admin password. The system agent checks it and then runs `reboot` or `poweroff`. While a Docker install is running, both are refused. Save your work in the terminal first: tmux sessions and RAM-only data end with the reboot.

## 12. Troubleshooting

| Problem | Check |
| --- | --- |
| Page does not open | `doas rc-service valkyrie-https status` and `doas rc-service valkyrie-portal status`. Is your device on the server's subnet? `doas cat /run/valkyrie-https/active` (if absent, see `doas tail /var/log/valkyrie-https.log`) |
| `<hostname>.local` does not resolve, or does not open, on a computer using IPv6 | Update the **console** component (it configures Avahi for IPv6 and serves HTTPS on IPv6). On the server: `doas cat /run/valkyrie-https/active` lists IPv6 addresses only when the router gives the LAN IPv6. On the computer: `ping -6 <hostname>.local`; Windows needs the network set to *Private* for mDNS. |
| *Dashboard unavailable* after sign-in | Django is down: `doas tail -n 30 /var/log/valkyrie-home.log`, `doas rc-service valkyrie-agent status` |
| *Backend API unavailable* | `doas rc-service valkyrie-api status`, `doas tail -n 30 /var/log/valkyrie-api.log` |
| Password rejected | Use admin's Alpine password. Too many tries: wait one minute. If the agent is down, every password is refused: `doas rc-service valkyrie-agent status` |
| Certificate error that cannot be skipped | The browser may have cached an older certificate for the name: remove it, or check the date and time on the server and device |
| USB or SSD not selectable | See [section 6](#6-choose-and-prepare-storage); the folder must be on a mounted, root-owned filesystem |
| Validation, pull or start fails | Read the output on the page. Run the same command over SSH, for example `doas docker compose -p NAME -f /media/usb/valkyrie-stacks/NAME/compose.yaml config` |
| Uploads stop at a fixed size | Use the matching nginx configuration: the `/__valkyrie/api/` block must have `client_max_body_size 0` |

Logs: `/var/log/valkyrie-portal.log`, `/var/log/valkyrie-https.log`, `/var/log/valkyrie-api.log`, `/var/log/valkyrie-agent.log`.

## 13. Files on the server

| Path | Purpose | On the boot USB |
| --- | --- | --- |
| `/etc/valkyrie-portal/portal.py`, `portal-login.html` | Session gateway and sign-in page | Yes |
| `/etc/valkyrie-https/nginx.conf.template`, `/etc/valkyrie-https/https-run.py`, `/etc/init.d/valkyrie-https` | Hostname template and supervised nginx for ports 80/443 | Yes |
| `/run/valkyrie-https/nginx.conf`, `/run/valkyrie-https/active` | Live DHCP address/subnet | No, regenerated |
| `/etc/init.d/valkyrie-portal` | Gateway service | Yes |
| `/etc/valkyrie-install/cert.pem`, `key.pem` | TLS certificate and key | Yes |
| `/etc/valkyrie-agent/updates.json`, `updates-state.json` | Update schedule, history, *reboot needed* | Yes |
| `/etc/valkyrie-agent/notifications.json` | The bell's notifications (at most 200) | Yes, at the next `lbu commit` |
| `/run/valkyrie-portal/gateway.sock` | Gateway socket for nginx | No (RAM) |
| `/run/valkyrie-stacks/`, `/media/usb/valkyrie-stacks/`, `/mnt/<folder>/valkyrie-stacks/` | Docker install projects (RAM, USB, each data disk) | USB folder only |

## 14. Updates and notifications

Runs in the browser: **Updates** in the sidebar (`https://valkyrie.local/#updates`). Needs the **core** component (the system agent installs the updates) and **homepage**.

### 14.1 What is updated

Alpine's packages (`apk`): Docker, libvirt, Samba, Python, OpenSSL, BusyBox and the rest. Valkyrie itself is updated with the installer ([1](#1-install-or-update)), not here.

* **Security updates only** installs the packages for which Alpine's security database ([secdb.alpinelinux.org](https://secdb.alpinelinux.org)) lists a fix between your version and the new one; the list shows the CVEs. When the database cannot be downloaded, a security-only update installs nothing and says so.
* **All updates** installs every newer package.
* **Never the kernel.** On diskless Alpine the kernel and its modules (`modloop`) come from the boot USB. They are listed with a *Kernel* tag and stay as they are; updating them is a separate step with `update-kernel` on the USB, outside the dashboard.

How it survives a reboot: Alpine runs from RAM and installs its packages again from the package cache on the USB (`/media/usb/cache`) at every boot. An update downloads the new packages into that cache, `apk cache clean` removes the old versions from the USB, and `lbu commit` saves the package list. Check on the server (SSH):

```sh
ls /media/usb/cache | head          # the new .apk files
apk version -l '<'                  # nothing listed after a successful full update
```

Running services keep the old versions in memory until they are restarted, which is why the page offers a reboot. Until then the page and the bell show **Reboot needed**.

### 14.2 Install updates now

1. **Check now** downloads the package index and compares (the result also arrives once a day if *Check for updates every day* is on).
2. Choose **Security updates only** or **All updates**.
3. **Reboot when the update finishes** is ticked by default; untick it to reboot later (power menu, or the reboot schedule below).
4. **Install updates…**, enter your password. The page shows each step and the `apk` output; the result goes to **History** and the bell.

### 14.3 Automatic updates and reboots

| Setting | Default | Meaning |
| --- | --- | --- |
| Check for updates every day and tell me | On | Ten minutes after start, then every 24 hours; a notification when something new is available. Installs nothing |
| Install updates automatically | Off | Security only or all updates, every day, on chosen days of the week, or on a day of the month (1–28), at a time |
| Reboot after updating | On | Reboot right after an update installed something. Nothing installed: no reboot |
| When not rebooting after updating | Reboot on a schedule | Its own schedule (for example every night at 04:30), which reboots **only** when installed updates wait for a reboot, including updates installed by hand. Or **I will reboot myself**: the bell reminds you |

**Save schedule…** asks for the password and saves the settings with `lbu commit`. Times are in the **server's** time zone, shown above the form (set with `setup-timezone` on the server). A scheduled time that was missed because the server was off is not caught up after it starts again. A reboot waits if a Docker install is running, and running VMs get up to 60 seconds to shut down first.

### 14.4 Notifications (the bell)

The bell next to *Last scan* opens a panel on the same page. It lists what the server did on its own, newest first:

| From | Examples |
| --- | --- |
| Updates | *5 updates available, 2 with security fixes*; *Installed 3 updates*; *Reboot needed to finish the updates*; *Restarted with the new updates*; failures with the reason |
| Docker | *2 Docker projects started again after the reboot*, or which ones failed |
| VMs | *VM win11 did not start after the reboot*, with libvirt's reason |

The number on the bell counts unread notifications (red when one is an error). Opening the panel marks them read; **Open** goes to the page concerned, **×** removes one, **Clear all** removes all. The **Updates** entry in the sidebar shows **!** while updates or a reboot are waiting. At most 200 notifications are kept in `/etc/valkyrie-agent/notifications.json`; they survive a reboot once the configuration was saved (`lbu commit`, which every update and saved schedule does).

## 15. Live server details

On **Overview**, click the **CPU**, **Memory**, **Storage**, **GPU** or **Network** card (or focus it with Tab and press Enter). A window opens on the same page and refreshes every 2 seconds while it is open; the tabs at the top switch between the parts and **Esc** closes it. Polling pauses while the browser tab is hidden.

| Tab | Shows |
| --- | --- |
| CPU | Total use, model, cores and threads, load (1, 5, 15 min), processes and threads, context switches, uptime, a 2-minute chart, every core's use and clock, temperatures, CPU by app, top processes |
| Memory | Total, in use, available, swap, committed; a breakdown into apps, RAM disks (tmpfs: on diskless Alpine the root filesystem, `/run` and anything else kept in RAM), page cache, kernel, buffers and free; each RAM disk; memory by app; top processes |
| Storage | Read and write speed, a chart, each disk's speed, IOPS, busy % and totals since boot, each mount with used and free space (RAM disks marked), the processes reading and writing |
| GPU | Each card: load, VRAM, shared memory (GTT), core and memory clocks, power, fan, temperatures, and the processes using it with their VRAM and GPU time. A card passed through to a VM is used inside the VM and shows no processes here |
| Network | Download and upload, a chart, each interface (VM links are named after their VM; tick the box to also see container links, loopback and interfaces that are down), traffic per Docker container, established connections per process, listening ports with the process behind each |

Every process is labelled with what it belongs to: a Docker container (by name), a VM, Valkyrie, the Docker engine, libvirt, the kernel or the system. Click a column heading to sort, type in the filter box to search by name, command, user or PID, or pick an app from the list.

The numbers come from the system agent (it runs as root, because other users' disk I/O and GPU use are private), so this needs the **core** and **homepage** components from the same release. Notes: memory per process is resident memory (RSS), and shared libraries count for each process using them, so the sum can be higher than the total; CPU % is a share of the whole processor (100% = every core busy).

Verify after updating (on the server, then in the browser):

```sh
doas rc-service valkyrie-agent status
doas rc-service valkyrie-api status
```

Both should be *started*. Then open Overview, click the **CPU** card and check that the per-core bars and the *Updated* time at the bottom change every 2 seconds. If the window says *Details need the latest core update on the server*, run the installer again with **core** ticked.
