# alpine/ · Turn a fresh diskless Alpine into a Valkyrie server

[Home](../README.md) · [Alpine install guide](../docs/01-alpine-install.md) · [Operations](../docs/05-operations.md)

This folder holds the **Alpine-specific installer and service configuration**. The independent Backend API and System Agent source projects are siblings of this folder. Copy the three folders together as described in Step 2. From `alpine/`, the guided install command remains:

```sh
doas sh install.sh
```

The installer asks a few questions (each with a sensible default you can accept with Enter), checks the machine, shows a plan, and then sets up Docker, Portainer, the dashboard, the secure HTTPS console, QEMU/KVM virtual machines, a browser file manager, and the optional private Backend API and System Agent. Everything is saved to the boot USB, so it survives reboots even though Alpine runs from RAM.

## Contents

- [Backend API and System Agent · install, verify and rollback](services/README.md)

- [What you need first](#what-you-need-first)
- [Step 1 · Make your own private copy of this repository](#step-1--make-your-own-private-copy-of-this-repository)
- [Step 2 · Copy the installation source to the server](#step-2--copy-the-installation-source-to-the-server)
- [Step 3 · Run the installer](#step-3--run-the-installer)
- [Step 4 · Open the dashboard and test a reboot](#step-4--open-the-dashboard-and-test-a-reboot)
- [Unattended install with a config file](#unattended-install-with-a-config-file)
- [Running it again, adding components, updating](#running-it-again-adding-components-updating)
- [What each component does](#what-each-component-does)
- [What is in this folder](#what-is-in-this-folder)
- [Troubleshooting the installer](#troubleshooting-the-installer)

## What you need first

Finish [guide 01 · Install Alpine Linux in diskless mode](../docs/01-alpine-install.md). In short, on the server's own screen and keyboard:

1. Boot the **Alpine Linux Extended (x86_64)** USB.
2. Run `setup-alpine` and answer: your hostname (for example `valkyrie`), DHCP networking, a root password, **create an admin user** (for example `bubun`), `openssh`, disk **`none`**, configuration storage **`usb`**, APK cache **`/media/usb/cache`**.
3. Run `lbu commit` and reboot once to prove the settings survive.
4. In your router, **reserve a fixed LAN IP** for the server (DHCP reservation), then reboot so it gets it.

Check from your PC that `ssh <admin>@<server-ip>` works. The installer verifies all of this again and tells you exactly what to fix if something is missing.

| You will be asked for | Example | Where it comes from |
| --- | --- | --- |
| Hostname | `valkyrie` | Must match the name chosen in `setup-alpine` (default = current name) |
| Admin user | `bubun` | The user created in `setup-alpine`; its Alpine password logs in to the dashboard |
| LAN IP | `192.168.1.100` | The address reserved in your router (default = current address) |
| GitHub repository | `alice/valkyrie-homelab` | Your private copy from Step 1 (only for the homepage) |

The examples are the reference server's values. Use your own; nothing in this folder needs editing by hand.

## Step 1 · Make your own private copy of this repository

**On your PC.** The dashboard (homepage) keeps itself up to date by downloading releases from *your* GitHub repository using a read-only key. Skip this step if you only want Docker and Portainer.

Install [Git](https://git-scm.com/downloads) and [GitHub CLI](https://cli.github.com/), then:

```sh
gh auth login
git clone https://github.com/spandanhldr/valkyrie-homelab.git
cd valkyrie-homelab
gh repo create valkyrie-homelab --private --source . --remote mine --push
```

(If you were given the code another way, e.g. as a ZIP, unpack it, `git init`, commit, and use the same `gh repo create` line.)

Then on GitHub, in **your** repository:

1. **Actions** tab → enable workflows if asked.
2. **Actions → Homepage → Run workflow** on `master`. Wait for a green tick.
3. **Code → branches**: a branch named `deploy/homepage` now exists. The server downloads from it.

From now on, everything you push to `master` in `homepage/` is tested and published automatically.

## Step 2 · Copy the installation source to the server

**On your PC**, from the folder containing your copy (replace the user and IP):

```sh
ssh bubun@192.168.1.100 "mkdir /tmp/valkyrie-source"
scp -O -r valkyrie-homelab/alpine valkyrie-homelab/backend valkyrie-homelab/system-agent bubun@192.168.1.100:/tmp/valkyrie-source/
```

Choose a new destination directory if `/tmp/valkyrie-source` already exists; adjust the commands below to match. The resulting directories must be siblings:
 
```text
/tmp/valkyrie-source/
├── alpine/
├── backend/
└── system-agent/
```

Use all three directories from the same reviewed GitHub revision. Only `base`, `docker` and `portainer` can be installed from Alpine-only source. The `homepage`, `console`, `vm` and `files` components require the matching sibling `backend/`; `api` additionally requires `system-agent/`. Missing files are rejected at pre-flight before installation. The original in-server service names and paths have not changed.

`-O` is needed because a fresh Alpine SSH server has no SFTP yet. `/tmp` is in RAM, so this copy disappears on reboot; that is intended—copy it again whenever you want to re-run or update.

Prefer a graphical tool? In [WinSCP](https://winscp.net/) copy all three folders as siblings, choosing protocol **SCP** for this first copy (host = server IP, port 22, your admin user). After the installer's `base` component has run, **SFTP** works too, in WinSCP, FileZilla or any SFTP client.

## Step 3 · Run the installer

**On the server**, over SSH (not the browser terminal, which restarts during setup):

```sh
ssh bubun@192.168.1.100
doas sh /tmp/valkyrie-source/alpine/install.sh --check   # optional: only checks, changes nothing
doas sh /tmp/valkyrie-source/alpine/install.sh
```

What happens:

1. **Pre-flight checks**: Alpine, RAM root filesystem, boot USB at `/media/usb`, saved configuration `<hostname>.apkovl.tar.gz`, admin user, LAN IP.
2. **Questions**: hostname, admin user, IP, which components, your GitHub repository.
3. **Plan**: a summary of what will be installed. Type `y` to continue.
4. **Components** are installed in order: `base` → `docker` → `portainer` → `homepage` → `console` → `vm` → `files` → `api`. For `vm` it also checks VT-x/AMD-V and offers to enable IOMMU (with a backup of the boot files).
5. **Connecting GitHub** (homepage only, one time): the installer prints a line starting with `ssh-ed25519`. In your repository open **Settings → Deploy keys → Add deploy key**, title it `<hostname>-readonly`, paste the line, keep **Allow write access OFF**, save, and press Enter in the installer. It checks the key and continues.
6. **Summary**: your addresses and the HTTPS certificate fingerprint.

The whole run typically takes 5–15 minutes, mostly downloading packages and the Portainer image; building the Go agent may take additional time.

## Step 4 · Open the dashboard and test a reboot

On your PC or phone (same network):

| Open | What it is |
| --- | --- |
| `https://<hostname>.local/` | Dashboard. Sign in with the admin user and its Alpine password. |
| `https://<hostname>.local:9443/` | Portainer. **Create its admin account within 5 minutes** of installation, otherwise run `doas rc-service portainer-usb restart` and try again. |
| `https://<hostname>.local/#docker` | Upload a `docker-compose.yml` and run it (see [the Compose installer guide](installer/README.md#5-install-your-first-docker-application)). |
| `https://<hostname>.local/#vms` | Create and run virtual machines from ISO files with a browser console (see [the VM guide](vm/README.md)). |
| `https://<hostname>.local/#files` | Desktop-style home folder browser with Places, multiple views, copy/cut/paste and drag-and-drop uploads (see [the file manager guide](files/README.md)). |

The browser warns that the certificate is self-signed. Compare the SHA-256 fingerprint it shows with the one printed by the installer before you type a password. If `<hostname>.local` does not open (some Windows/Android setups lack mDNS), use `https://<server-ip>/`.

Finally prove everything survives a restart:

```sh
doas reboot
```

After 1–2 minutes the dashboard, Portainer and your saved answers are back.

## Unattended install with a config file

For a second server or a rebuild, put the answers in a file instead of typing them:

```sh
cp /tmp/valkyrie-source/alpine/valkyrie.conf.example /tmp/my.conf
vi /tmp/my.conf
doas sh /tmp/valkyrie-source/alpine/install.sh --config /tmp/my.conf --check
doas sh /tmp/valkyrie-source/alpine/install.sh --config /tmp/my.conf --yes
```

See [valkyrie.conf.example](valkyrie.conf.example) for every setting. The file is read as plain `KEY=value` text and never executed. With `--yes` the installer never waits for input: if GitHub does not accept the deploy key yet, it prints the key and stops; add the key and run the same command again.

## Running it again, adding components, updating

The installer is safe to run again at any time:

- Your answers are remembered in `/etc/valkyrie/valkyrie.conf` (saved on the USB) and offered as defaults.
- Finished components are detected. `base` and `docker` are skipped; `portainer` is **never** reinstalled. For an installed `homepage` the installer offers *Update its files*, which refreshes only the launcher code (`host.py`, `metadata.py`, GitHub's pinned key) and restarts it, and updates the secure console if it is too old to save app card edits. The deploy key and settings stay untouched.
- **Add a component later**: run it again and answer `y` for the new one.
- **Update the console, VM manager or trusted file manager backend** after pulling and copying a newer version of the matching source directories: run it again and answer `y` to *Update its files*. Services restart for a few seconds; updating the VM manager shuts running VMs down cleanly first. After the one-time file service migration, compatible frontend changes in `homepage/files-ui.html` deploy automatically with the homepage; no installer is needed for those changes.
- **Backend API and System Agent updates**: choose `api` after copying all three matching source directories. This explicitly restarts the trusted services and may sign out browser sessions. Merely moving source folders does not require reinstallation on an already working host. To activate agent-backed reboot/poweroff, also choose **console: Update its files**.
- **Homepage updates** need no installer: push to `master`, wait ~2 minutes, refresh the browser.

Servers set up before this installer existed (with the individual scripts) are recognised as installed; running the installer on them does not change anything unless you choose to update the console.

## What each component does

| Component | Installs | Ports | Kept on the USB |
| --- | --- | --- | --- |
| `base` | Community package repository; OpenSSH with the SFTP add-on, started at boot (your `sshd_config` is not changed); Avahi + D-Bus so `<hostname>.local` works on your LAN | 22, 5353/udp | Package list, service settings |
| `docker` | Docker Engine, Compose plugin, containerd; started at boot | – | Nothing: images/containers are in RAM unless a project uses USB/SSD storage |
| `portainer` | Portainer CE via [portainer-usb.sh](portainer-usb.sh), database in a 512 MiB ext4 image file on the USB | 9443 | `/media/usb/portainer-usb/` |
| `homepage` | Unprivileged `valhome` account, read-only deploy key, release poller [host.py](../backend/launcher/host.py) via [setup.sh](setup.sh) | 80 | Last two working releases in `/media/usb/valkyrie-home/` |
| `console` | Self-signed TLS certificate, PAM login gateway, Compose installer, ttyd + tmux terminal, nginx, via [installer/setup.sh](installer/setup.sh) | 80→443, 443, 9444, 9445 | Certificate and service files in `/etc` |
| `vm` | KVM module, QEMU, OVMF, noVNC, dnsmasq, `valvm` account, VM manager via [vm/setup.sh](vm/setup.sh); optional IOMMU boot options; Ethernet bridge helper [vm/bridge.sh](vm/bridge.sh). Guide: [vm/README.md](vm/README.md) | 9446 | Service in `/etc`; VM disks on the SSD |
| `files` | Trusted file manager backend for the admin user's home folder, running as that user, via [files/setup.sh](files/setup.sh). Guide: [files/README.md](files/README.md) | 9447 | Service and recovery UI in `/etc`; deployed frontend from homepage release; home folder is RAM |
| `api` | Private FastAPI backend and Go agent, via [services/setup-api-stack.sh](services/setup-api-stack.sh). Guide: [services/README.md](services/README.md) | None (Unix sockets only) | Backend files, agent executable, and service configuration in `/etc` |

The dashboard and console are for your **local network only**. Do not forward these ports on your router.

## What is in this folder

| Path | Purpose |
| --- | --- |
| `services/` | API stack setup and Alpine/OpenRC wiring; application source is in the sibling `backend/` and `system-agent/` projects. |
| `install.sh` | **Start here.** Guided/unattended installer that runs the scripts below in the right order. |
| `valkyrie.conf.example` | Answers file for `install.sh --config`. |
| `setup.sh`, `openrc` | Alpine installation and service definition for the [homepage launcher](../backend/launcher/); deploy logic and pinned GitHub SSH key are in backend. |
| `portainer-usb.sh` | Portainer installer with USB-backed data. |
| `installer/` | Alpine setup and service definitions for the secure console: Compose installer, login gateway, terminal, power controls and nginx. Detailed usage in [installer/README.md](installer/README.md). |
| `vm/` | QEMU/KVM installation, service definition and Ethernet bridge helper. VM manager source: `backend/virtualization/`. Guide: [vm/README.md](vm/README.md). |
| `files/` | File manager setup and service definition. Source: `backend/files/`. Guide: [files/README.md](files/README.md). |
| `services/test-source-layout.sh` | Installer source staging tests; application tests live under `backend/` and `system-agent/`. |

The component scripts are written for the reference server (`valkyrie`, `bubun`, `192.168.1.100`, `spandanhldr/valkyrie-homelab`). `install.sh` copies them to a private temporary folder with your hostname, admin user, IP and repository substituted, then runs that copy; the files in this folder are never modified. Do not run the component scripts directly on a server with different values.

## Troubleshooting the installer

| Message | Fix |
| --- | --- |
| `Run as root from your admin account` | Prefix with `doas`. |
| `The root filesystem is '…', not RAM` | Alpine was installed to a disk ("sys" mode). This project needs diskless mode; reinstall following guide 01 with disk `none`. |
| `No FAT boot USB mounted at /media/usb` | Boot from the Alpine USB. Check with `mount \| grep /media/usb`. |
| `The boot USB has no saved configuration` | `doas setup-lbu` (choose `usb`), `doas setup-apkcache` (choose `/media/usb/cache`), `doas lbu commit`. |
| `This server's hostname is 'x', not 'y'` | Accept the current hostname, or change it as shown, reboot, and re-run. |
| `No network interface has the address …` | Create the DHCP reservation in your router and reboot, or enter the address the server actually has. |
| `No community repository` | `doas setup-apkrepos -c`, then re-run. |
| WinSCP: *Cannot initialize SFTP protocol* | Run the installer's `base` component (or `doas apk add openssh-sftp-server && doas lbu commit`). If the installer warned about a missing `Subsystem sftp` line, add `Subsystem sftp /usr/lib/ssh/sftp-server` to `/etc/ssh/sshd_config`, then `doas rc-service sshd restart` and `doas lbu commit`. Meanwhile use protocol **SCP**. |
| `Deploy key not accepted yet` | Add the printed `ssh-ed25519 …` line as a read-only deploy key in **your** repository, make sure the Homepage workflow ran once (branch `deploy/homepage` exists), then re-run. |
| `Port 80 busy` | Another web server is running. Stop it (`doas netstat -lntp \| grep ':80 '`) and re-run. |
| `Existing installation or incomplete setup found` (Portainer) | An earlier attempt left `/media/usb/portainer-usb` or `/etc/init.d/portainer-usb`. Inspect before deleting; see [guide 02](../docs/02-docker-portainer.md). |
| A component fails half-way | Read the last lines above the error, fix the cause, and run the installer again. Logs: `/var/log/valkyrie-home.log`, `/var/log/valkyrie-install.log`, `/var/log/valkyrie-portal.log`, `/var/log/docker.log`. |

More recovery help: [guide 05 · Operations and troubleshooting](../docs/05-operations.md).


## Backend API and System Agent

The API installer requires `py3-fastapi`, `uvicorn` (not `py3-uvicorn`) and `py3-psutil` from the configured repositories. See [APK dependency troubleshooting](services/README.md#apk-dependency-not-found) if package selection fails.

Choose the `api` component (requires the existing secure console). Follow the [dedicated guide](services/README.md) for existing and fresh installations, verification and recovery. The component creates no new externally accessible port.

