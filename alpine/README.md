# alpine/ · Turn a fresh diskless Alpine into a Valkyrie server

[Home](../README.md) · [Alpine install guide](../docs/01-alpine-install.md) · [Operations](../docs/05-operations.md)

This folder holds the **Alpine-specific installer and service configuration**. The application sources are the sibling folders `backend/` and `system-agent/`. The quickest way to get all of them onto the server and start the installer is one command, run **on the server** over SSH as your admin user:

```sh
wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
```

[get.sh](../get.sh) downloads the repository (HTTPS, from GitHub) to `/tmp/valkyrie-source` and starts `alpine/install.sh` in your terminal. Read it first if you prefer; it is short. Options for the installer go after `sh -s --`, for example `… | doas sh -s -- --plain`. To install another fork or version: `… | doas VALKYRIE_SOURCE_REPO=alice/valkyrie-homelab VALKYRIE_REF=v1.0 sh`.

With the files already on the server (Step 2), the same installer starts with:

```sh
doas sh /tmp/valkyrie-source/alpine/install.sh
```

The installer opens full-screen menus (a text user interface in the SSH window), asks a few questions with sensible defaults, checks the machine, shows a plan, and then sets up Docker, Portainer, the core services (system agent and Backend API), the dashboard, the HTTPS console and the virtual machine host. Everything is saved to the boot USB, so it survives reboots even though Alpine runs from RAM.

Valkyrie follows a four-layer design: **Django** serves the dashboard pages; the browser calls the **Backend API** (FastAPI, unprivileged user `valapi`); the API asks the **system agent** (Go, root) over a private Unix socket to do the few explicitly permitted host operations; the agent works on **Alpine Linux** (Docker, hardware, OS). The only LAN ports are SSH (22), HTTPS (443, with 80 redirecting) and Portainer (9443).

## Contents

- [What you need first](#what-you-need-first)
- [Step 1 · Optional: your own private fork](#step-1--optional-your-own-private-fork)
- [Step 2 · Copy the installation source to the server (without get.sh)](#step-2--copy-the-installation-source-to-the-server-without-getsh)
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
2. Run `setup-alpine` and answer: your hostname (for example `valkyrie`), DHCP networking, a root password, **create an admin user** (for example `admin`), `openssh`, disk **`none`**, configuration storage **`usb`**, APK cache **`/media/usb/cache`**.
3. Run `lbu commit` and reboot once to prove the settings survive.
4. In your router, **reserve a fixed LAN IP** for the server (DHCP reservation), then reboot so it gets it.

Check from your PC that `ssh <admin>@<server-ip>` works. The installer verifies all of this again and tells you exactly what to fix if something is missing.

| You will be asked for | Example | Where it comes from |
| --- | --- | --- |
| Hostname | `valkyrie` | Must match the name chosen in `setup-alpine` (default = current name) |
| Admin user | `admin` | The user created in `setup-alpine`; its Alpine password logs in to the dashboard |
| LAN IP | `192.168.1.100` | The address reserved in your router (default = current address) |
| Dashboard updates | `public` · `spandanhldr/valkyrie-homelab` | The public project (default), or `fork` and your private copy from Step 1 |

The examples are the example server's values. Use your own; nothing in this folder needs editing by hand.

## Step 1 · Optional: your own private fork

The dashboard keeps itself up to date by downloading releases from the `deploy/homepage` branch of a GitHub repository:

- **public** (default): this public project over HTTPS, no key. You get the project's updates automatically. Whoever can push to this repository decides what the dashboard pages run (as the unprivileged `valhome` account).
- **fork**: your own private copy, with a read-only deploy key. You decide what reaches your server, and can change the dashboard. Do the rest of this step only for this choice.

**On your PC.**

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

## Step 2 · Copy the installation source to the server (without get.sh)

Skip this step if you used the one-line `get.sh` command above. **On your PC**, from the folder containing your copy (replace the user and IP):

```sh
ssh admin@192.168.1.100 "mkdir /tmp/valkyrie-source"
scp -O -r valkyrie-homelab/alpine valkyrie-homelab/backend valkyrie-homelab/system-agent admin@192.168.1.100:/tmp/valkyrie-source/
```

Choose a new destination directory if `/tmp/valkyrie-source` already exists; adjust the commands below to match. The resulting directories must be siblings:
 
```text
/tmp/valkyrie-source/
├── alpine/
├── backend/
└── system-agent/
```

Use all three directories from the same reviewed GitHub revision. Only `base`, `docker` and `portainer` can be installed from `alpine/` alone; `core` and `console` need `backend/` and `system-agent/`. Missing files are reported at pre-flight, before anything changes.

`-O` is needed because a fresh Alpine SSH server has no SFTP yet. `/tmp` is in RAM, so this copy disappears on reboot; that is intended—copy it again whenever you want to re-run or update.

Prefer a graphical tool? In [WinSCP](https://winscp.net/) copy all three folders as siblings, choosing protocol **SCP** for this first copy (host = server IP, port 22, your admin user). After the installer's `base` component has run, **SFTP** works too, in WinSCP, FileZilla or any SFTP client.

## Step 3 · Run the installer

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
2. **This server**: hostname, admin user and LAN IP in one form, with the current values filled in.
3. **Pre-flight checks** (shown on the plan screen): Alpine, RAM root filesystem, boot USB at `/media/usb`, saved configuration `<hostname>.apkovl.tar.gz`, admin user, LAN IP. A failed check opens a window that explains the fix, then the installer stops.
4. **Components**: a checklist. New components are ticked; installed `core`, `homepage`, `console` and `vm` appear as *update* lines (unticked); `base`, `docker` and `portainer` are listed as already installed and kept. If a ticked component needs another one, it says which.
5. **Dashboard updates** (when core or homepage is ticked): *public* (this project, default) or *fork* (your private copy, Step 1), then the repository as `owner/name`.
6. **Two questions only when they apply**: replacing the old services (servers from before the system agent), and whether to turn on IOMMU for VM passthrough (default: leave off).
7. **Ready to install**: the plan and the check results. Choose **Install**.
8. **Components** are installed in order: `base` → `docker` → `portainer` → `core` → `homepage` → `console` → `vm`, each in a window that scrolls its output (“Installing core (3 of 5)”). Everything is also written to `/var/log/valkyrie-install.log`. The core step builds and tests the system agent (a few minutes). If a step fails, the window shows the last lines of the log; the installer then stops and prints the error. Fix it and run the installer again: finished parts are skipped.
9. **Connecting GitHub** (homepage with *fork* only, one time; *public* needs nothing): the menus step aside so you can copy the key. The screen shows the steps and a line starting with `ssh-ed25519`. In your repository open **Settings → Deploy keys → Add deploy key**, title it `<hostname>-readonly`, paste the line, keep **Allow write access OFF**, save, and press Enter. It checks the key and continues (type `q` to stop and continue later).
10. **Done**: your addresses and the HTTPS certificate fingerprint, shown in a window and then printed on the screen so you can copy the fingerprint.

Prefer questions line by line (or a terminal where the menus look wrong)? Add `--plain`:

```sh
doas sh /tmp/valkyrie-source/alpine/install.sh --plain
```

Plain questions are also used automatically with `--check`, with `--config`, without a terminal, or when `dialog` cannot be installed (no network).

The whole run typically takes 10–20 minutes, mostly downloading packages and the Portainer image and building the agent.

## Step 4 · Open the dashboard and test a reboot

On your PC or phone (same network):

| Open | What it is |
| --- | --- |
| `https://<hostname>.local/` | Dashboard. Sign in with the admin user and its Alpine password. |
| `https://<hostname>.local:9443/` | Portainer. **Create its admin account within 5 minutes** of installation, otherwise run `doas rc-service portainer-usb restart` and try again. |
| `https://<hostname>.local/#docker` | Upload a `docker-compose.yml` and run it (see [the console guide](console/README.md#5-install-your-first-docker-application)). |
| `https://<hostname>.local/#vms` | Create and run virtual machines from ISO files with a browser console (see [the VM guide](vm/README.md)). |
| `https://<hostname>.local/#files` | File manager for the whole server as the admin user (opens in your home folder), with **Open as root** after a password check ([guide](../docs/07-file-manager.md)). |
| Terminal button in the header | A tmux shell as the admin user. |

The browser warns that the certificate is self-signed. Compare the SHA-256 fingerprint it shows with the one printed by the installer before you type a password. If `<hostname>.local` does not open (some Windows/Android setups lack mDNS), add `<server-ip> <hostname>.local` to that device's hosts file; `https://<server-ip>/` only redirects to the name.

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
- Finished components are detected. `base` and `docker` are skipped; `portainer` is **never** reinstalled. For an installed `core`, `homepage`, `console` or `vm` it offers an *update* line (plain mode: *Update its files*). The deploy key and the certificate are never replaced.
- **Add a component later**: run it again and tick the new one.
- **Update the core services or the console** after copying a newer matching `alpine/`, `backend/` and `system-agent/`: run it again and tick the *update* line for **core** (and **console** if wanted). In plain mode (`--plain`) answer `y` to *Update its files*. Services restart for a few seconds and everybody is signed out; restarting the agent shuts running VMs down cleanly first.
- **Homepage updates** need no installer: push to `master`, wait about 2 minutes, refresh the browser. The homepage only contains Django pages; it can never change the root services.

**Servers from before the system agent** (with the services on ports 9444–9447 and the old `valkyrie-home` launcher) show `core`, `homepage` and `console` as not installed. Choose them: the core step stops and removes the old services (after a clean VM shutdown), keeps all data, and restarts the old services if the new ones fail their health check. The steps are in [core/README.md](core/README.md#moving-from-the-old-services).

## What each component does

| Component | Installs | Ports | Kept on the USB |
| --- | --- | --- | --- |
| `base` | Community package repository; OpenSSH with the SFTP add-on, started at boot (your `sshd_config` is not changed); Avahi + D-Bus so `<hostname>.local` works on your LAN | 22, 5353/udp | Package list, service settings |
| `docker` | Docker Engine, Compose plugin, containerd; started at boot | – | Nothing: images/containers are in RAM unless a project uses USB or disk storage |
| `portainer` | Portainer CE via [portainer-usb.sh](portainer-usb.sh), database in a 512 MiB ext4 image file on the USB | 9443 | `/media/usb/portainer-usb/` |
| `core` | System agent (root) and Backend API (`valapi`) via [core/setup.sh](core/setup.sh); PAM password check; replaces the old services. Guide: [core/README.md](core/README.md) | None (Unix sockets only) | Agent, API and service files in `/etc`; API state in `/media/usb/valkyrie-api/` |
| `homepage` | Django, the read-only deploy key and GitHub's pinned host key via [homepage/setup.sh](homepage/setup.sh); the agent downloads and runs each release as `valhome` | 127.0.0.1:80 (not on the LAN) | Deploy key; last two releases in `/media/usb/valkyrie-home/` |
| `console` | Self-signed certificate, session gateway, nginx via [console/setup.sh](console/setup.sh). Guide: [console/README.md](console/README.md) | 80→443, 443 | Certificate and service files in `/etc` |
| `vm` | KVM module, QEMU, OVMF, swtpm, noVNC, dnsmasq, `valvm` account via [vm/setup.sh](vm/setup.sh); optional IOMMU boot options; Ethernet bridge helper [vm/bridge.sh](vm/bridge.sh). Guide: [vm/README.md](vm/README.md) | – | Modules list; VM disks on the SSD |

The dashboard and console are for your **local network only**. Do not forward these ports on your router.

## What is in this folder

| Path | Purpose |
| --- | --- |
| `install.sh` | **Start here.** Guided/unattended installer that runs the scripts below in the right order. |
| `valkyrie.conf.example` | Answers file for `install.sh --config`. |
| `portainer-usb.sh` | Portainer installer with USB-backed data. |
| `core/` | System agent and Backend API: setup, OpenRC services, source staging and its test. Guide: [core/README.md](core/README.md). |
| `homepage/` | Deploy key setup and GitHub's pinned SSH host key (`known_hosts`). |
| `console/` | nginx, session gateway service and certificate setup. Guide: [console/README.md](console/README.md). |
| `vm/` | QEMU/KVM host packages, VT-x/IOMMU checks and the Ethernet bridge helper. Guide: [vm/README.md](vm/README.md). |

Nothing in this repository is specific to one server. This server's hostname, admin user, LAN IP and fork are kept in one file, `/etc/valkyrie/valkyrie.conf` (written by the installer before any component runs, saved on the boot USB), and every part reads them from there:

| Part | Reads the values from |
| --- | --- |
| Component scripts (`core/`, `console/`, `homepage/`, `vm/`, `portainer-usb.sh`) | [settings.sh](settings.sh): environment set by `install.sh`, otherwise `/etc/valkyrie/valkyrie.conf`. A missing or invalid value stops the script with a message. |
| System agent service | `/etc/conf.d/valkyrie-agent` (`VALKYRIE_ADMIN`, `VALKYRIE_REPO`), written by `core/setup.sh`. |
| nginx | `/etc/valkyrie-https/nginx.conf`, made from the template `console/https-nginx.conf` (`@IP@`, `@FQDN@`, `@LAN@`). |
| Sign-in gateway | `/etc/valkyrie/valkyrie.conf` at start (hostname and admin account). |
| Password check | The agent passes the admin account to `/etc/valkyrie-install/auth.py`. |
| Dashboard pages (Django) | The machine's hostname. |

`install.sh` copies the scripts and sources to a private temporary folder and runs them from there; nothing is rewritten. To change a value, run the installer again (or edit `/etc/valkyrie/valkyrie.conf` and run it again to apply it to every part).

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
| `… did not become healthy` (core) | The old services were restarted and nothing was saved. Read `/var/log/valkyrie-agent.log` and `/var/log/valkyrie-api.log`; see [core troubleshooting](core/README.md#troubleshooting). |
| `'x' needs 'y'` | Add the named component, or install it first. |
| `Existing installation or incomplete setup found` (Portainer) | An earlier attempt left `/media/usb/portainer-usb` or `/etc/init.d/portainer-usb`. Inspect before deleting; see [guide 02](../docs/02-docker-portainer.md). |
| A component fails half-way | Read the last lines above the error, fix the cause, and run the installer again. Logs: `/var/log/valkyrie-agent.log`, `/var/log/valkyrie-api.log`, `/var/log/valkyrie-home.log`, `/var/log/valkyrie-portal.log`, `/var/log/docker.log`. |

More recovery help: [guide 05 · Operations and troubleshooting](../docs/05-operations.md).
