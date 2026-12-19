# Valkyrie Homelab

A self-hosted home server built on **diskless Alpine Linux**, Docker Engine, QEMU/KVM virtual machines, Portainer and a lightweight Django dashboard. Valkyrie boots from a USB drive, runs its operating system in RAM and keeps persistent services and configuration on selected storage.

The project is a private monorepo with separate deployment workflows for independent applications. This guide reproduces the existing Valkyrie setup on a fresh x86-64 Alpine installation, without requiring an internal system disk or a paid server OS.

> [!IMPORTANT]
> The supplied host scripts target Alpine Linux with OpenRC and the diskless boot layout described below. A conventional Debian, Ubuntu or other Linux installation can run Docker and Django, but requires different service installation and persistence steps. Do not run the Alpine setup scripts on those distributions.

## Start here

New server? Two steps:

1. **[01 · Install Alpine Linux](docs/01-alpine-install.md)** in diskless mode (boot USB, `setup-alpine`, admin user, fixed LAN IP).
2. **[Run the Valkyrie installer](alpine/README.md)**: copy the sibling `alpine/`, `backend/` and `system-agent/` folders to the server and run `doas sh alpine/install.sh` from their parent folder. It asks for your hostname, admin user, IP and GitHub repository, then installs Docker, Portainer, the dashboard, the secure HTTPS console, the virtual machine manager and the file manager in the right order.

The guides below explain each part in depth, and how to do it by hand.

| Guide | What you will accomplish |
| --- | --- |
| [**Installer** · alpine/README.md](alpine/README.md) | One guided (or config-file driven) install of everything below on a fresh diskless Alpine. Re-runnable for adding components and updating the console. |
| [01 · Install Alpine Linux](docs/01-alpine-install.md) | Prepare the boot USB, connect Wi-Fi or Ethernet, configure SSH, admin access, mDNS and persistent settings. |
| [02 · Install Docker and Portainer](docs/02-docker-portainer.md) | Start Docker automatically, install USB-backed Portainer and verify container management. |
| [03 · Install the homepage and CI/CD](docs/03-homepage-cicd.md) | Connect the private GitHub repository, deploy Django on port 80, enable deployment logs and update from master. |
| [04 · Install and use the Docker installer](alpine/installer/README.md) | Complete installer setup and upgrades, copyable examples, password authentication, RAM/USB/SSD preparation, reboot restore, terminal, power controls, and troubleshooting. |
| [05 · Operations and troubleshooting](docs/05-operations.md) | Verify services, preserve changes, manage storage, update safely and recover from failures. |

If you do not use the installer, follow the guides in order on a fresh server. The homepage can also run without Docker or Portainer if you only need monitoring. Each guide identifies where to run the commands and has a verification checkpoint.

## Reference environment

| Setting | Valkyrie configuration |
| --- | --- |
| OS | Alpine Linux Extended, x86-64, diskless mode (existing host uses Alpine 3.25.1) |
| Boot drive | 16 GB USB with a writable FAT filesystem, mounted at `/media/usb` |
| Storage | Optional internal NVMe SSD for durable application data |
| Hostname | `valkyrie` |
| Local administrator | `bubun` with `doas` access |
| LAN address | `192.168.1.100` via router DHCP reservation |
| Timezone | `Asia/Kolkata` |
| Repository | `spandanhldr/valkyrie-homelab` (private) |
| Source branch | `master` |
| Published homepage branch | `deploy/homepage` |

These are the reference server's values and appear in the examples. Your server can use any hostname, admin account, LAN IP and private GitHub repository: [the installer](alpine/README.md) asks for them and applies them to its own copy of the host scripts, and the dashboard reads its hostname and repository automatically. Only when following the manual guides do you need to substitute your values in the commands yourself.

## Services

| Service | Address | Where it runs |
| --- | --- | --- |
| SSH | `ssh bubun@valkyrie.local` | OpenSSH on TCP 22 |
| Homepage | [https://valkyrie.local/](https://valkyrie.local/) ([HTTP redirects to HTTPS](http://valkyrie.local/)) | PAM login, HTTPS gateway 443; Django on loopback 80 |
| Live host resources | [https://valkyrie.local/#overview](https://valkyrie.local/#overview) | Animated CPU, RAM, storage, GPU (when available) and network cards above Apps; VMs and Containers are below Apps ([details](docs/03-homepage-cicd.md#live-host-resources)) |
| Apps | [https://valkyrie.local/#overview](https://valkyrie.local/#overview) | Compact auto-discovered web app cards with automatic logos; use the card edit button to rename, change logo, port/path or hide ([details](docs/03-homepage-cicd.md#4-customize-app-cards)) |
| Deployment logs | [https://valkyrie.local/#deployments](https://valkyrie.local/#deployments) | Homepage sidebar |
| Portainer CE | [https://valkyrie.local:9443/](https://valkyrie.local:9443/) | Docker, with a USB-backed data filesystem |
| Docker install | [Integrated view](https://valkyrie.local/#docker) or [direct](https://valkyrie.local:9444/) | Separate password-protected HTTPS installer |
| Virtual machines | [Integrated view](https://valkyrie.local/#vms) or [direct](https://valkyrie.local:9446/) | QEMU/KVM manager: ISO upload, browser console, NAT/bridge/routed networking ([guide](alpine/vm/README.md)) |
| Files | [Integrated view](https://valkyrie.local/#files) or [direct](https://valkyrie.local:9447/) | Full-window desktop-style file manager with auto-deployed frontend for the admin user's home: Places, icon/details/compact views, copy/cut/paste, previews and uploads ([guide](alpine/files/README.md)) |
| Browser terminal | Dashboard bottom panel or [direct](https://valkyrie.local:9445/) | Shared console login; private ttyd Unix socket and reconnectable tmux |
| Reboot / power off | [Reboot](https://valkyrie.local:9444/power/reboot) / [Power off](https://valkyrie.local:9444/power/poweroff) | Confirm each action with the current Alpine administrator password |

The existing hostname remains `valkyrie.local` for the dashboard, terminal, installer and applications. Configure LAN DNS or a client hosts entry for it if mDNS is unavailable. Access is intended for a trusted local network. Do not forward these ports from the Internet.

## Backend API and System Agent

The Alpine dependency names are `py3-fastapi`, `uvicorn` and `py3-psutil`. See the [dependency troubleshooting guide](alpine/services/README.md#apk-dependency-not-found) if APK cannot select a package.

The optional [Backend API and System Agent](alpine/services/README.md) retains Django and the signed-in HTTPS gateway while introducing a dedicated unprivileged FastAPI service and Go privileged agent on private Unix sockets. The migration covers login verification, resource metrics, Docker inventory and fixed reboot/power-off execution. Power operations still require fresh password verification on the trusted Compose service; only that root service can invoke the agent power endpoint. Compose deployment, VM, file and terminal operations retain their existing implementations in the backend source tree. No new LAN port or hostname is required. The installer saves the components to the USB; the privileged agent is never installed via homepage CI/CD. The [backend](backend/README.md) and [system agent](system-agent/README.md) are independent top-level source projects with separate test/build workflows; Alpine-specific installation and OpenRC wiring live in [alpine/services/](alpine/services/README.md).

## How it works

```mermaid
flowchart TD
  USB["Boot USB · Alpine, APK cache, saved releases"] --> OS["Alpine Linux · RAM"]
  OS --> Docker["Docker Engine"]
  OS --> Host["OpenRC homepage launcher"]
  Git["GitHub master"] --> CI["GitHub Actions · test + publish"]
  CI --> Published["deploy/homepage"]
  Published --> Host
  Host --> Web["Django · port 80"]
  Gateway["HTTPS dashboard · port 443"] --> Web
  Docker --> Portainer["Portainer · port 9443"]
  Docker --> Installer["Compose installer and power controls · port 9444"]
  OS --> Terminal["Authenticated browser terminal · port 9445"]
  Installer --> Storage["RAM / USB / mounted SSD"]
```

The local launcher polls GitHub approximately every two minutes, checks a candidate release and keeps the last working ZIP on USB. The homepage account is unprivileged. Portainer and the installer can administer Docker and must be treated as privileged interfaces. The compact fixed 40-pixel header includes terminal, reboot, power-off and a user account menu with Sign out. The [secure console setup](alpine/installer/README.md#13-secure-integrated-dashboard) retains the existing hostname and verifies bubun using PAM. A path-scoped HttpOnly cookie plus a companion credential held in the dashboard browser origin protect the session. The terminal receives a separate proof using a short-lived one-use ticket through an origin-checked bridge; possession of a cookie alone is not sufficient on another port. Session identifiers and proof hashes are held in RAM. The existing HTTP homepage redirects after setup. A login lasts up to 24 hours (eight hours idle), but a service/host restart or sign-out revokes it. The terminal runs as bubun using a protected Unix socket and attaches to the user's named tmux session; it survives browser disconnects, not host reboots. Sign-out disconnects the terminal, not its tmux processes. Reboot, shutdown and Compose installation still require fresh password confirmation. Trusted host infrastructure upgrades are manual, never a homepage CI/CD side effect. The sidebar lists Overview, Files, Docker install, Virtual machines and Deployment logs in that order; all icons follow the navigation text color and the sidebar can collapse to a 48px icon-only rail, with the preference saved in the browser. See [dashboard navigation](docs/03-homepage-cicd.md#collapsible-navigation).

## Repository map

| Path | Responsibility |
| --- | --- |
| [homepage/](homepage/) | Dashboard source, automatic service discovery, favicon, deployment API and tests |
| [backend/](backend/) | Unprivileged FastAPI application, metrics, and separately installed trusted gateway, deployment, authentication, Compose, file, terminal and VM components |
| [system-agent/](system-agent/) | Privileged Go agent, independent Go module and tests |
| [alpine/services/](alpine/services/) | Alpine-specific installation, source staging and OpenRC definitions for the API and agent |
| [homepage/config.json](homepage/config.json) | Title, scan interval and excluded ports (apps are detected automatically and edited on the dashboard) |
| [alpine/README.md](alpine/README.md) | **Start here for server setup**: guided installer, config-file installs, re-runs and troubleshooting |
| [homepage/files-ui.html](homepage/files-ui.html) | File manager frontend, automatically deployed with the homepage |
| [alpine/files/](alpine/files/README.md) | Alpine setup and OpenRC for the trusted file manager ([source](backend/files/)) |
| [alpine/vm/](alpine/vm/README.md) | Alpine QEMU/KVM, VT-x/IOMMU setup and bridge helper ([manager source](backend/virtualization/)) |
| [alpine/install.sh](alpine/install.sh) | Guided/unattended installer that runs the component scripts below in order with your values |
| [alpine/valkyrie.conf.example](alpine/valkyrie.conf.example) | Answers file for `install.sh --config` |
| [alpine/setup.sh](alpine/setup.sh) | First-time installation of the trusted homepage launcher |
| [alpine/portainer-usb.sh](alpine/portainer-usb.sh) | Fresh USB-backed Portainer installation |
| [alpine/installer/README.md](alpine/installer/README.md) | Complete install/usage guide for the HTTPS Compose uploader, PAM authentication, browser terminal, power controls and project restore |
| [.github/workflows/homepage.yml](.github/workflows/homepage.yml) | Homepage test and publication pipeline |
| [.github/workflows/backend.yml](.github/workflows/backend.yml) | Independent Backend API test pipeline (no trusted-service deployment) |
| [.github/workflows/system-agent.yml](.github/workflows/system-agent.yml) | Independent Go agent build/test pipeline (no trusted-service deployment) |
| [projects/](projects/) | Future independent applications |
| [docs/](docs/) | Setup, administration and recovery wiki |

## Before you change anything

- Start with a backup of the boot USB and important application data.
- Read the relevant guide and understand which files are RAM-backed and which are persistent.
- Keep credentials, private keys, Compose secrets, backups and runtime data out of Git.
- Update the README index and the appropriate guide in the same change whenever behavior, commands, paths, ports, dependencies, authentication or persistence changes. See [repository maintenance instructions](AGENTS.md).

## Verification

After completing the guides, test SSH, the homepage, Portainer, the deployment log, browser terminal and a small Compose project. Check power-control password prompts without confirming a shutdown unless intended. Reboot once and verify all enabled services and persistent data. A successful GitHub workflow means the release was published, while the server's health check and log confirm installation.

The documentation reflects the existing Alpine host configuration and repository implementation. The full clean-install sequence still requires a practical test on a spare USB or VM before treating it as a disaster-recovery rehearsal.


