# 02 · The Valkyrie installer

[Home](../README.md) · [All guides](README.md) · [← Install Alpine Linux in diskless mode](01-install-alpine.md) · [Core services: system agent and Backend API →](03-core-services.md)

The repository's [`alpine/`](../alpine/) folder holds the **Alpine-specific installer and service configuration**. The application sources are the sibling folders `backend/` and `system-agent/`. The quickest way to get all of them onto the server and start the installer is one command, run **on the server** over SSH as your admin user:

```sh
wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
```

[get.sh](../get.sh) downloads the repository (HTTPS, from GitHub) to `/tmp/valkyrie-source` and starts `alpine/install.sh` in your terminal. Read it first if you prefer; it is short. Options for the installer go after `sh -s --`, for example `… | doas sh -s -- --plain`. To install another fork or version: `… | doas VALKYRIE_SOURCE_REPO=alice/valkyrie-homelab VALKYRIE_REF=v1.0 sh`.

With the files already on the server (Step 1), the same installer starts with:

```sh
doas sh /tmp/valkyrie-source/alpine/install.sh
```

The installer opens full-screen menus (a text user interface in the SSH window), asks for this server's hostname and admin user (LAN IPv4 is automatic), checks the machine, shows the components (Docker, the core services, the dashboard, the HTTPS console, virtual machines, file sharing), shows a plan, and then sets up the ones you keep ticked. Everything is saved to the boot USB, so it survives reboots even though Alpine runs from RAM.

Valkyrie follows a four-layer design: **Django** serves the dashboard pages; the browser calls the **Backend API** (FastAPI, unprivileged user `valapi`); the API asks the **system agent** (Go, root) over a private Unix socket to do the few explicitly permitted host operations; the agent works on **Alpine Linux** (Docker, hardware, OS). The only LAN ports are SSH (22), HTTPS (443, with 80 redirecting) and, with the `shares` component and at least one share, SMB (445).

## Contents

- [What you need first](#what-you-need-first)
- [Step 1 · Copy the installation source to the server (without get.sh)](#step-1--copy-the-installation-source-to-the-server-without-getsh)
- [Step 2 · Run the installer](#step-2--run-the-installer)
- [Step 3 · Open the dashboard and test a reboot](#step-3--open-the-dashboard-and-test-a-reboot)
- [Unattended install with a config file](#unattended-install-with-a-config-file)
- [Running it again, adding components, updating](#running-it-again-adding-components-updating)
- [What each component does](#what-each-component-does)
- [What is in the alpine folder](#what-is-in-the-alpine-folder)
- [Troubleshooting the installer](#troubleshooting-the-installer)

## What you need first

Finish [01 · Install Alpine Linux in diskless mode](01-install-alpine.md). In short, on the server's own screen and keyboard:

1. Boot the **Alpine Linux Extended (x86_64)** USB.
2. Run `setup-alpine` and answer: your hostname (for example `valkyrie`), DHCP networking, a root password, **create an admin user** (for example `admin`), `openssh`, disk **`none`**, configuration storage **`usb`**, APK cache **`/media/usb/cache`**.
3. Run `lbu commit` and reboot once to prove the settings survive.
4. Find the current address in your router's DHCP client list or run `ip -4 addr show` on the server. A router DHCP reservation is optional, not required.

Check from your PC that `ssh <admin>@<server-ip>` works. The installer verifies all of this again and tells you exactly what to fix if something is missing.

| You will be asked for | Example | Where it comes from |
| --- | --- | --- |
| Hostname | `valkyrie` | Must match the name chosen in `setup-alpine` (default = current name) |
| Admin user | `admin` | The user created in `setup-alpine`; its Alpine password logs in to the dashboard |

The examples are the example server's values. Use your own; nothing in the `alpine/` folder needs editing by hand.

Once base is installed, use `https://<hostname>.local/` and `ssh <admin>@<hostname>.local` on the same LAN. If upgrading an older IP-bound installation, select **core** and **console** over SSH. The old `VALKYRIE_IP` answer is ignored, the old IP file is retired, and the existing certificate and data are kept. IP changes can briefly interrupt a live connection; reconnect using the same hostname.

## Step 1 · Copy the installation source to the server (without get.sh)

Skip this step if you used the one-line `get.sh` command above. **On your PC**, from the folder containing your copy (replace the user and IP):

```sh
ssh admin@192.168.1.100 "mkdir /tmp/valkyrie-source"
scp -O -r valkyrie-homelab/alpine valkyrie-homelab/backend valkyrie-homelab/homepage valkyrie-homelab/system-agent admin@192.168.1.100:/tmp/valkyrie-source/
```

Choose a new destination directory if `/tmp/valkyrie-source` already exists; adjust the commands below to match. The resulting directories must be siblings:
 
```text
/tmp/valkyrie-source/
├── alpine/
├── backend/
├── homepage/
└── system-agent/
```

Use all four directories from the same revision. Only `base` and `docker` can be installed from `alpine/` alone; `core` and `console` need `backend/` and `system-agent/`, and `homepage` needs `homepage/`. Missing files are reported at pre-flight, before anything changes.

`-O` is needed because a fresh Alpine SSH server has no SFTP yet. `/tmp` is in RAM, so this copy disappears on reboot; that is intended—copy it again whenever you want to re-run or update.

Prefer a graphical tool? In [WinSCP](https://winscp.net/) copy all four folders as siblings, choosing protocol **SCP** for this first copy (host = server IP, port 22, your admin user). After the installer's `base` component has run, **SFTP** works too, in WinSCP, FileZilla or any SFTP client.

## Step 2 · Run the installer

**On the server**, over SSH (not the browser terminal, which restarts during setup). The one-line `get.sh` command above does this for you; with your own copy:

```sh
ssh admin@192.168.1.100
doas sh /tmp/valkyrie-source/alpine/install.sh --check   # optional: only checks, changes nothing
doas sh /tmp/valkyrie-source/alpine/install.sh
```

The installer uses menus. The first run adds Alpine's small `dialog` package for them (it is saved with the other packages). Keys:

| Key | Does |
| --- | --- |
| ↑ ↓ | Move in a list |
| Space | Tick or untick a component |
| Tab | Move between fields and to the buttons |
| Enter | Choose / continue |
| Esc | Back or quit (nothing is changed before you choose **Install**) |

What happens:

1. **Main menu**: *Install or update components*, *Show what is installed and running* (components and services), or *Show the last installation log*.
2. **This server**: hostname and admin user in one form. The current IPv4 appears in the plan but is never saved as a setting.
3. **Pre-flight checks** (shown on the plan screen): Alpine, RAM root filesystem, boot USB at `/media/usb`, saved configuration `<hostname>.apkovl.tar.gz`, admin user and current LAN IPv4 (informational). A failed required check opens a window that explains the fix, then the installer stops.
4. **Components**: a checklist. New components are ticked; untick any you do not want. Installed `core`, `homepage`, `console`, `vm` and `shares` appear as *update* lines (unticked); `base` and `docker` are listed as already installed and kept. If a ticked component needs another one, it says which.
5. **Two questions only when they apply**: replacing the old services (servers from before the system agent), and whether to turn on IOMMU for VM passthrough (default: leave off).
6. **Ready to install**: the plan and the check results. Choose **Install**.
7. **Components** are installed in order: `base` → `docker` → `core` → `homepage` → `console` → `vm` → `shares` (only the ticked ones), each in a window that scrolls its output (“Installing core (3 of 5)”). Everything is also written to `/var/log/valkyrie-install.log`. The core step builds and tests the system agent (a few minutes). If a step fails, the window shows the last lines of the log; the installer then stops and prints the error. Fix it and run the installer again: finished parts are skipped.
8. **Done**: your addresses and the HTTPS certificate fingerprint, shown in a window and then printed on the screen so you can copy the fingerprint.

Prefer questions line by line (or a terminal where the menus look wrong)? Add `--plain`:

```sh
doas sh /tmp/valkyrie-source/alpine/install.sh --plain
```

Plain questions are also used automatically with `--check`, with `--config`, without a terminal, or when `dialog` cannot be installed (no network).

The whole run typically takes 10–20 minutes, mostly downloading packages and building the agent.

## Step 3 · Open the dashboard and test a reboot

On your PC or phone (same network):

| Open | What it is |
| --- | --- |
| `https://<hostname>.local/` | Dashboard. Sign in with the admin user and its Alpine password. |
| `https://<hostname>.local/#docker` | Upload a `docker-compose.yml` and run it (see [the console guide](05-console-and-docker-apps.md#5-install-your-first-docker-application)). |
| `https://<hostname>.local/#vms` | Create and run virtual machines from ISO files with a browser console (see [the VM guide](07-virtual-machines.md)). |
| `https://<hostname>.local/#shares` | SMB file sharing, if the `shares` component is installed ([guide](10-file-sharing.md)). |
| `https://<hostname>.local/#files` | File manager for the whole server as the admin user (opens in your home folder), with **Open as root** after a password check ([guide](09-file-manager.md)). |
| Terminal button in the header | A tmux shell as the admin user. |

The browser warns that the certificate is self-signed. Compare the SHA-256 fingerprint it shows with the one printed by the installer before you type a password. If `<hostname>.local` does not open (some Windows/Android setups lack mDNS), add `<server-ip> <hostname>.local` to that device's hosts file; `https://<server-ip>/` only redirects to the name.

Finally prove everything survives a restart:

```sh
doas reboot
```

After 1–2 minutes the dashboard and your saved answers are back.

## Unattended install with a config file

For a second server or a rebuild, put the answers in a file instead of typing them:

```sh
cp /tmp/valkyrie-source/alpine/valkyrie.conf.example /tmp/my.conf
vi /tmp/my.conf
doas sh /tmp/valkyrie-source/alpine/install.sh --config /tmp/my.conf --check
doas sh /tmp/valkyrie-source/alpine/install.sh --config /tmp/my.conf --yes
```

See [valkyrie.conf.example](../alpine/valkyrie.conf.example) for every setting. The file is read as plain `KEY=value` text and never executed. With `--yes` the installer never waits for input.

## Running it again, adding components, updating

The installer is safe to run again at any time:

- Your answers are remembered in `/etc/valkyrie/valkyrie.conf` (saved on the USB) and offered as defaults.
- Finished components are detected. `base` and `docker` are skipped. Portainer, offered by older versions, is no longer a component: saved answers that list it are accepted and it is ignored (to remove it from the server, see [guide 02](06-docker.md#4-removing-portainer-from-an-older-installation)). For an installed `core`, `homepage`, `console`, `vm` or `shares` it offers an *update* line (plain mode: *Update its files*). The certificate is never replaced.
- **Add a component later**: run it again and tick the new one.
- **Update** after getting newer sources (run `get.sh` again, or copy newer matching folders): run it again and tick the *update* lines for **core**, **homepage** and **console** as wanted. In plain mode (`--plain`) answer `y` to *Update its files*. Services restart for a few seconds and everybody is signed out; restarting the agent shuts running VMs down cleanly first.
- **The dashboard never updates by itself**: nothing is downloaded by the server. A homepage update keeps the previous release on the USB and keeps it running if the new one fails its health check.

**Servers from before the system agent** (with the services on ports 9444–9447 and the old `valkyrie-home` launcher) show `core`, `homepage` and `console` as not installed. Choose them: the core step stops and removes the old services (after a clean VM shutdown), keeps all data, and restarts the old services if the new ones fail their health check. The steps are in [Core services: system agent and Backend API](03-core-services.md#moving-from-the-old-services).

## What each component does

| Component | Installs | Ports | Kept on the USB |
| --- | --- | --- | --- |
| `base` | Community package repository; OpenSSH with the SFTP add-on, started at boot (your `sshd_config` is not changed); Avahi + D-Bus so `<hostname>.local` works on your LAN | 22, 5353/udp | Package list, service settings |
| `docker` | Docker Engine, Compose plugin, containerd; started at boot | – | Nothing: images/containers are in RAM unless a project uses USB or disk storage |
| `core` | System agent (root) and Backend API (`valapi`) via [core/setup.sh](../alpine/core/setup.sh); PAM password check; replaces the old services. Guide: [Core services: system agent and Backend API](03-core-services.md) | None (Unix sockets only) | Agent, API and service files in `/etc`; API state in `/media/usb/valkyrie-api/` |
| `homepage` | Django, and a release packed from your source copy's `homepage/` via [homepage/setup.sh](../alpine/homepage/setup.sh); the agent checks it and runs it as `valhome` | 127.0.0.1:80 (not on the LAN) | Last two releases in `/media/usb/valkyrie-home/` |
| `console` | Self-signed certificate, session gateway, nginx via [console/setup.sh](../alpine/console/setup.sh). Guide: [Sign-in, Docker apps, terminal and power](05-console-and-docker-apps.md) | 80→443, 443 | Certificate and service files in `/etc` |
| `vm` | libvirt (`libvirtd` with its OpenRC service, `virsh`, network and nwfilter drivers), QEMU, OVMF, swtpm, noVNC, dnsmasq, iptables/ebtables, QEMU as the `qemu` user via [vm/setup.sh](../alpine/vm/setup.sh); optional IOMMU boot options; Ethernet bridge helper [vm/bridge.sh](../alpine/vm/bridge.sh). Guide: [Virtual machines](07-virtual-machines.md) | – (consoles via Unix sockets) | Modules list, `/etc/libvirt`; VMs (XML, disks, TPM, snapshots) on the data disks |
| `shares` | Samba (`smbd` only) for SMB file sharing, `valshare` group, Avahi `_smb._tcp` announcement via [shares/setup.sh](../alpine/shares/setup.sh). Needs `core`. Samba starts with the first share. Guide: [docs/08-file-sharing.md](10-file-sharing.md) | 445 (only while a share exists; LAN only) | Shares in `/etc/valkyrie-shares/`, share passwords in `/var/lib/samba/private` (saved with lbu) |

The dashboard and console are for your **local network only**. Do not forward these ports on your router.

## What is in the alpine folder

| Path | Purpose |
| --- | --- |
| `install.sh` | **Start here.** Guided/unattended installer that runs the scripts below in the right order. |
| `valkyrie.conf.example` | Answers file for `install.sh --config`. |
| `core/` | System agent and Backend API: setup, OpenRC services, source staging and its test. Guide: [Core services: system agent and Backend API](03-core-services.md). |
| `homepage/` | Packs the dashboard pages into a release and hands it to the system agent. |
| `console/` | nginx, session gateway service and certificate setup. Guide: [Sign-in, Docker apps, terminal and power](05-console-and-docker-apps.md). |
| `vm/` | QEMU/KVM host packages, VT-x/IOMMU checks and the Ethernet bridge helper. Guide: [Virtual machines](07-virtual-machines.md). |
| `shares/` | Samba for SMB file sharing. Guide: [docs/08-file-sharing.md](10-file-sharing.md). |

Nothing in this repository is specific to one server. This server's hostname and admin user are kept in one file, `/etc/valkyrie/valkyrie.conf` (written by the installer before any component runs, saved on the boot USB), and every part reads them from there:

| Part | Reads the values from |
| --- | --- |
| Component scripts (`core/`, `console/`, `homepage/`, `vm/`, `shares/`) | [settings.sh](../alpine/settings.sh): environment set by `install.sh`, otherwise `/etc/valkyrie/valkyrie.conf`. A missing or invalid value stops the script with a message. |
| System agent service | `/etc/conf.d/valkyrie-agent` (`VALKYRIE_ADMIN`), written by `core/setup.sh`. |
| nginx | `/etc/valkyrie-https/nginx.conf.template` keeps the hostname; the HTTPS supervisor generates `/run/valkyrie-https/nginx.conf` with the live IPv4 and subnet. |
| Sign-in gateway | `/etc/valkyrie/valkyrie.conf` at start (hostname and admin account). |
| Password check | The agent passes the admin account to `/etc/valkyrie-install/auth.py`. |
| Dashboard pages (Django) | The machine's hostname. |

`install.sh` copies the scripts and sources to a private temporary folder and runs them from there; nothing is rewritten. To change a value, run the installer again (or edit `/etc/valkyrie/valkyrie.conf` and run it again to apply it to every part).

## Troubleshooting the installer

| Message | Fix |
| --- | --- |
| `Run as root from your admin account` | Prefix with `doas`. |
| `The root filesystem is '…', not RAM` | Alpine was installed to a disk ("sys" mode). This project needs diskless mode; reinstall following [01 · Install Alpine Linux](01-install-alpine.md) with disk `none`. |
| `No FAT boot USB mounted at /media/usb` | Boot from the Alpine USB. Check with `mount \| grep /media/usb`. |
| `The boot USB has no saved configuration` | `doas setup-lbu` (choose `usb`), `doas setup-apkcache` (choose `/media/usb/cache`), `doas lbu commit`. |
| `This server's hostname is 'x', not 'y'` | Accept the current hostname, or change it as shown, reboot, and re-run. |
| Old install: `No network interface has the address …` or dashboard refuses connections after DHCP changes | Connect over SSH using the current IP (find it in the router), run the latest installer and select **core** and **console**. No IP field or reservation is required. Check `doas cat /run/valkyrie-https/active` and `doas rc-service avahi-daemon status`. |
| `No community repository` | `doas setup-apkrepos -c`, then re-run. |
| WinSCP: *Cannot initialize SFTP protocol* | Run the installer's `base` component (or `doas apk add openssh-sftp-server && doas lbu commit`). If the installer warned about a missing `Subsystem sftp` line, add `Subsystem sftp /usr/lib/ssh/sftp-server` to `/etc/ssh/sshd_config`, then `doas rc-service sshd restart` and `doas lbu commit`. Meanwhile use protocol **SCP**. |
| `The new dashboard failed its health check` | The previous release keeps running. Read `doas tail -n 40 /var/log/valkyrie-home.log`, fix `homepage/`, and run the installer again. |
| `… did not become healthy` (core) | The old services were restarted and nothing was saved. Read `/var/log/valkyrie-agent.log` and `/var/log/valkyrie-api.log`; see [core troubleshooting](03-core-services.md#troubleshooting). |
| `'x' needs 'y'` | Add the named component, or install it first. |
| A component fails half-way | Read the last lines above the error, fix the cause, and run the installer again. Logs: `/var/log/valkyrie-agent.log`, `/var/log/valkyrie-api.log`, `/var/log/valkyrie-home.log`, `/var/log/valkyrie-portal.log`, `/var/log/docker.log`. |

More recovery help: [12 · Operations, troubleshooting and recovery](12-operations.md).
