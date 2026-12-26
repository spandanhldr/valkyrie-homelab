# Valkyrie Homelab

A self-hosted home server built on **diskless Alpine Linux**, Docker Engine, QEMU/KVM virtual machines and a lightweight Django dashboard. Valkyrie boots from a USB drive, runs its operating system in RAM and keeps persistent services and configuration on selected storage.

Valkyrie is a monorepo: the Alpine installer, the system agent, the Backend API and the dashboard. It installs on a fresh x86-64 Alpine installation, without requiring an internal system disk or a paid server OS.

> [!IMPORTANT]
> The supplied host scripts target Alpine Linux with OpenRC and the diskless boot layout described below. A conventional Debian, Ubuntu or other Linux installation can run Docker and Django, but requires different service installation and persistence steps. Do not run the Alpine setup scripts on those distributions.

## Start here

New server? Two steps:

1. **[01 · Install Alpine Linux](docs/01-alpine-install.md)** in diskless mode (boot USB, `setup-alpine`, admin user, automatic DHCP networking).
2. **Run the Valkyrie installer** on the server, over SSH as your admin user:

   ```sh
   wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
   ```

   (`curl -fsSL … | doas sh` works too when curl is installed.) [get.sh](get.sh) downloads this repository to `/tmp/valkyrie-source` and opens the [installer](alpine/README.md)'s menus. It asks for your hostname and admin user (LAN IPv4 is automatic), shows a plan, then installs Docker, the core services (system agent and Backend API), the dashboard, the HTTPS console, the virtual machine host and SMB file sharing in the right order (untick any you do not want). Piping a script into a root shell trusts this repository: read [get.sh](get.sh) first if you prefer, or [copy the folders yourself](alpine/README.md#2-copy-the-files-to-the-server). If it says `can't connect to remote host`, run it again: on a fresh Alpine the built-in `wget` gives up after one try; once Core is installed the server keeps Wi-Fi awake and uses GNU `wget`, which retries ([details](alpine/core/README.md#downloads-fail-the-first-time)).

The guides below explain each part in depth, and how to do it by hand.

| Guide | What you will accomplish |
| --- | --- |
| [**Installer** · alpine/README.md](alpine/README.md) | One guided (or config-file driven) install of everything below on a fresh diskless Alpine. Re-runnable for adding components, updating, and moving a server from the old services. |
| [01 · Install Alpine Linux](docs/01-alpine-install.md) | Prepare the boot USB, connect Wi-Fi or Ethernet, configure SSH, admin access, mDNS and persistent settings. |
| [02 · Install Docker](docs/02-docker.md) | Start Docker automatically, what survives a reboot, and removing Portainer left by older versions. |
| [03 · Homepage](docs/03-homepage.md) | Dashboard pages: install and update from your source copy, live resources, navigation, app cards. |
| [Core services](alpine/core/README.md) | System agent and Backend API: what they do, install, verify, migration from the old services, troubleshooting. |
| [04 · Console, Docker install, terminal and power](alpine/console/README.md) | HTTPS sign-in, session security, Compose installs on RAM/USB/SSD, reboot restore, terminal, reboot and power-off. |
| [Virtual machines](alpine/vm/README.md) | libvirt/QEMU/KVM, Windows, hardware editor, networking, firewall, passthrough, snapshots, clone, XML, browser console. |
| [06 · Disk management](docs/06-disk-management.md) | The Disks page: safeguards, every operation, preparing an SSD, moving everything to a new disk, troubleshooting. |
| [07 · File manager](docs/07-file-manager.md) | Browsing the whole server, Open as root (password, time limit, safeguards, log), RAM and lbu. |
| [08 · File sharing](docs/08-file-sharing.md) | SMB shares for Windows, macOS, Linux and phones: share users, per-user read/write, guests, connecting, security. |
| [09 · Watchdog](docs/09-watchdog.md) | Monitor websites, ports, ping, DNS, containers, VMs, services, free space, disk health, mounts, SMB shares and custom commands, each with a no-code workflow (n8n-style canvas) for on failure / on success: bell, ntfy, Discord, Slack, Telegram, email, HTTP calls, commands, start/stop/restart, guarded apps, wait, if, limit, repeat; 7 days of history. |
| [05 · Operations and troubleshooting](docs/05-operations.md) | Verify services, preserve changes, manage storage, update safely and recover from failures. |

If you do not use the installer, follow the guides in order on a fresh server. The homepage can also run without Docker if you only need monitoring. Each guide identifies where to run the commands and has a verification checkpoint.

## Example values

| Setting | Value used in the examples |
| --- | --- |
| OS | Alpine Linux Extended, x86-64, diskless mode (tested with Alpine 3.21 and newer) |
| Boot drive | 16 GB USB with a writable FAT filesystem, mounted at `/media/usb` |
| Storage | Optional internal NVMe SSD for durable application data |
| Hostname | `valkyrie` |
| Local administrator | `admin` with `doas` access |
| LAN address | Automatically follows the current IPv4; a router DHCP reservation is optional |
| Timezone | `UTC` (choose your own in `setup-alpine`) |
| Repository | `spandanhldr/valkyrie-homelab` |
| Source branch | `master` |

These values only appear in the examples. Your server can use any hostname, admin account and repository: [the installer](alpine/README.md) saves the hostname and account in `/etc/valkyrie/valkyrie.conf`. Avahi publishes the hostname via mDNS to IPv4 and IPv6 clients; the HTTPS listener follows the live LAN IPv4, subnet and IPv6 addresses, even when DHCP or the router's prefix changes them. The installer never sets a static IP. Only when following the manual guides do you need to substitute your values in the commands yourself.

## Services

| Service | Address | Where it runs |
| --- | --- | --- |
| SSH | `ssh admin@valkyrie.local` | OpenSSH on TCP 22 (SFTP for WinSCP/FileZilla) |
| Dashboard | [https://valkyrie.local/](https://valkyrie.local/) ([HTTP redirects to HTTPS](http://valkyrie.local/)) | nginx 443 → session gateway; sign in with the Alpine password of admin |
| Live host resources | [#overview](https://valkyrie.local/#overview) | Animated CPU, RAM, storage, GPU (when available) and network cards; VMs, containers and shares below Apps ([details](docs/03-homepage.md#live-host-resources)) |
| Apps | [#overview](https://valkyrie.local/#overview) | Auto-discovered web app cards with logos; rename, change logo, port/path or hide ([details](docs/03-homepage.md#4-customize-app-cards)) |
| Docker install | [#docker](https://valkyrie.local/#docker) | Compose upload to RAM, USB or SSD with reboot restore; a setup window (Simple or YAML) to change ports, folders and variables before installing, with port-conflict checks; *Saved projects* lists, starts, stops and deletes projects kept on disk, several at once, optionally with their volumes and images ([guide](alpine/console/README.md#5-install-your-first-docker-application)) |
| Containers | [#containers](https://valkyrie.local/#containers) | Every container: start/stop/restart/pause/kill, live logs, edit all settings (image, command, environment, ports, volumes, network, restart policy, limits, devices, labels), remove ([guide](alpine/console/README.md#9-manage-containers)) |
| Files | [#files](https://valkyrie.local/#files) | The whole server as the admin user (opens in the home folder), and **Open as root** with the password: previews, copy/move, drag-and-drop folder uploads, downloads ([guide](docs/07-file-manager.md)) |
| Shares | [#shares](https://valkyrie.local/#shares) | SMB file sharing (Samba, TCP 445, LAN only): share users with their own passwords, per-user read-only or read & write, optional guest read; *Share on the network…* in Files; live connections, also on the Overview ([guide](docs/08-file-sharing.md)) |
| Disks | [#disks](https://valkyrie.local/#disks) | GPT/MBR tables, partitions (types, names, flags, primary/extended/logical), format, resize, labels, checks, mount (also at boot), SMART health; moving everything from one disk to another with Docker projects, VMs and shares pointed at the new disk; boot disk protected ([guide](docs/06-disk-management.md)) |
| Watchdog | [#watchdog](https://valkyrie.local/#watchdog) | Monitors for network, Valkyrie, storage and custom checks; uptime bars and 24 h / 7 day charts; a drag-and-drop workflow editor for what happens on failure and on success, with runs shown on the canvas; SMB auto-mount ([guide](docs/09-watchdog.md)) |
| Updates | [#updates](https://valkyrie.local/#updates) | Alpine package updates: security fixes only (Alpine's security database) or everything, now or on a schedule, reboot right after or on its own schedule; history. The bell in the top bar lists notifications ([guide](alpine/console/README.md#14-updates-and-notifications)) |
| Virtual machines | [#vms](https://valkyrie.local/#vms) | libvirt QEMU/KVM: ISO upload to a disk or the boot USB, moving ISOs between storages, browser console; unified New VM form with independent firmware, Secure Boot, TPM, disk and network models, and optional Autostart for disk-backed VMs; per VM a hardware editor (CPU type/topology, disks, NICs, PCI/USB passthrough), NAT/internal/bridge/routed networking, firewall rules, snapshots, clone and the XML editor ([guide](alpine/vm/README.md), [drive address troubleshooting](alpine/vm/README.md#troubleshooting)) |
| Terminal | Header terminal button | tmux shells as admin in tabs, reconnectable, full-window at `#terminal/<name>` ([details](alpine/console/README.md#4-terminal)) |
| Reboot / power off | Header buttons | Each asks for the password again |

Everything except SSH and file sharing (SMB on TCP 445, only once a share exists) goes through the one HTTPS address; the old ports 9444–9447 are retired. Configure LAN DNS or a client hosts entry for `valkyrie.local` if mDNS is unavailable. Access is intended for a trusted local network. Do not forward these ports from the Internet.

## How it works

Valkyrie has four layers, each with only the rights it needs:

```mermaid
flowchart TD
  Browser["Browser"] -->|"HTTPS 443"| Gateway["nginx + session gateway"]
  Gateway -->|"pages"| Django["Django frontend · valhome · 127.0.0.1:80"]
  Gateway -->|"/__valkyrie/api/v1"| API["Backend API · FastAPI · valapi"]
  API -->|"private Unix socket"| Agent["System agent · Go · root"]
  Agent --> Alpine["Alpine Linux · Docker · QEMU · files · PAM"]
  Agent -->|"runs, checks, rolls back"| Django
  Installer["Installer over SSH · your source copy"] -->|"release zip on the boot USB"| Agent
```

- **Django** serves only HTML pages and static files. The browser calls the API directly through the gateway.
- **Backend API** (unprivileged `valapi`) collects metrics, discovers apps, keeps app card edits and answers every dashboard request. It cannot touch the host itself.
- **System agent** (root) accepts only the API's user, on fixed routes: PAM password check, Docker inventory and container management, disk management, Compose installs, files and terminal as admin, VMs through libvirt (QEMU runs as `qemu`), reboot/power-off, and the homepage launcher. Dangerous actions carry the password, which the agent checks.
- **Homepage releases** are packed by the installer from your source copy and left on the boot USB. The agent health-checks a new release, keeps the last two and keeps the running one if the new one fails. Nothing is downloaded automatically; everything is installed only by you, over SSH ([core](alpine/core/README.md)).

Sessions use a path-scoped HttpOnly cookie plus a second secret held by the dashboard tab; a login lasts up to 24 hours (8 idle) and ends at sign-out, gateway restart or reboot ([details](alpine/console/README.md#3-session-security)). The sidebar lists Overview, Files, Shares, Docker install, Containers, Virtual machines, Disks, Watchdog and Updates and can collapse to an icon rail ([navigation](docs/03-homepage.md#collapsible-navigation)).

## Repository map

| Path | Responsibility |
| --- | --- |
| [homepage/](homepage/) | Django frontend: dashboard pages (overview, files, VMs, Docker install, terminal), static libraries (xterm.js), tests. Installed by the installer's `homepage` component. |
| [backend/](backend/README.md) | Backend API (`valkyrie_api/`), session gateway (`gateway/`), PAM helper (`authentication/`), tests |
| [system-agent/](system-agent/README.md) | Privileged Go agent (independent Go module, standard library only) |
| [alpine/](alpine/README.md) | **Start here for server setup**: installer and the `core`, `homepage`, `console` and `vm` component scripts |
| [alpine/valkyrie.conf.example](alpine/valkyrie.conf.example) | Answers file for `install.sh --config` |
| [homepage/config.json](homepage/config.json) | Optional defaults only: every setting is changed on the dashboard (**Apps → ⚙**), and apps are detected automatically ([how](docs/03-homepage.md#how-apps-are-found-no-port-lists)) |
| [.github/workflows/homepage.yml](.github/workflows/homepage.yml) | Homepage tests (no deployment) |
| [.github/workflows/backend.yml](.github/workflows/backend.yml) | Backend API and gateway tests, installer syntax and Alpine package check (no deployment) |
| [.github/workflows/system-agent.yml](.github/workflows/system-agent.yml) | Go agent build and tests (no deployment) |
| [.github/workflows/alpine.yml](.github/workflows/alpine.yml) | Checks on Alpine 3.25 itself: all tests with Alpine's packages, and a diskless Alpine machine that installs, uses and reboots Valkyrie ([details](#automated-checks-on-alpine)) |
| [projects/](projects/) | Future independent applications |
| [docs/](docs/) | Setup, administration and recovery wiki |

## Before you change anything

- Start with a backup of the boot USB and important application data.
- Read the relevant guide and understand which files are RAM-backed and which are persistent.
- Keep credentials, private keys, Compose secrets, backups and runtime data out of Git.
- Update the README index and the appropriate guide in the same change whenever behavior, commands, paths, ports, dependencies, authentication or persistence changes. See [repository maintenance instructions](AGENTS.md).

## Verification

### Automated checks on Alpine

Every push to `master`, every pull request and once a week (Monday 03:17 UTC, to catch changes in Alpine's own packages) GitHub runs the **Alpine 3.25** workflow ([alpine.yml](.github/workflows/alpine.yml)):

| Job | What it proves |
| --- | --- |
| Tests on Alpine packages | The agent builds with Alpine's Go exactly as the installer builds it, and every Go, Backend API, gateway and homepage test passes with Alpine's Python, FastAPI, aiohttp and Django (apk, never pip). Installer scripts pass BusyBox `sh -n` and shellcheck. Script: [.github/alpine/unit.sh](.github/alpine/unit.sh) |
| Diskless boot, install and reboot | A QEMU/KVM machine boots the official Alpine ISO (checksum checked) from a virtual FAT USB stick and runs `setup-alpine` diskless (configuration and package cache on the USB, user `admin`). After a reboot, the one-line installer `get.sh` installs this exact commit with every component. Through the dashboard's HTTPS sign-in it then formats and mounts a data disk, installs a Compose project with *Start again after a reboot*, creates a share user and share (checked with Samba) and creates, starts and stops a VM. After another reboot it checks that the services, the mount, the Compose project (images pulled again into RAM), the share, the share user and the VM all came back, then deletes the VM. Scripts: [.github/alpine/diskless.py](.github/alpine/diskless.py), [.github/alpine/verify.py](.github/alpine/verify.py) |

A failed run shows the serial console in the job log; the full console is kept as the *serial-console* artifact for 14 days. Start a run by hand from the repository's **Actions** tab → *Alpine 3.25* → **Run workflow**. Not covered by any automated check: real KVM speed, Windows installs, PCI passthrough, Wi-Fi, a physical USB stick and your router.

### By hand on the server

After completing the guides, test SSH, the dashboard, files, the browser terminal and a small Compose project. Check power-control password prompts without confirming a shutdown unless intended. Reboot once and verify all enabled services and persistent data. A successful GitHub workflow means the release was published, while the server's health check and log confirm installation.

The four-layer stack was tested end to end in a simulated environment (real agent, API, Django, gateway and nginx; fake Docker; QEMU without KVM). A real Alpine install, reboot, the move from the old services, KVM/Windows/TPM, bridge networking and the live GitHub download still need a practical test on the server or a spare USB before treating this as a disaster-recovery rehearsal.
