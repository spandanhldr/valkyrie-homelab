# Valkyrie Homelab

A self-hosted home server built on **diskless Alpine Linux**, Docker Engine, Portainer and a lightweight Django dashboard. Valkyrie boots from a USB drive, runs its operating system in RAM and keeps persistent services and configuration on selected storage.

The project is a private monorepo with separate deployment workflows for independent applications. This guide reproduces the existing Valkyrie setup on a fresh x86-64 Alpine installation, without requiring an internal system disk or a paid server OS.

> [!IMPORTANT]
> The supplied host scripts target Alpine Linux with OpenRC and the diskless boot layout described below. A conventional Debian, Ubuntu or other Linux installation can run Docker and Django, but requires different service installation and persistence steps. Do not run the Alpine setup scripts on those distributions.

## Start here

| Guide | What you will accomplish |
| --- | --- |
| [01 · Install Alpine Linux](docs/01-alpine-install.md) | Prepare the boot USB, connect Wi-Fi or Ethernet, configure SSH, admin access, mDNS and persistent settings. |
| [02 · Install Docker and Portainer](docs/02-docker-portainer.md) | Start Docker automatically, install USB-backed Portainer and verify container management. |
| [03 · Install the homepage and CI/CD](docs/03-homepage-cicd.md) | Connect the private GitHub repository, deploy Django on port 80, enable deployment logs and update from master. |
| [04 · Install and use the Docker installer](alpine/installer/README.md) | Complete installer setup and upgrades, copyable examples, password authentication, RAM/USB/SSD preparation, reboot restore, terminal, power controls, and troubleshooting. |
| [05 · Operations and troubleshooting](docs/05-operations.md) | Verify services, preserve changes, manage storage, update safely and recover from failures. |

Follow the guides in order on a fresh server. The homepage can also run without Docker or Portainer if you only need monitoring. Each guide identifies where to run the commands and has a verification checkpoint.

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

The examples intentionally use this hostname, account and IP. To reproduce the setup on another machine, use those values on an isolated LAN where the IP is free. If you use another address, account or repository, review the hardcoded values in the Alpine scripts, installer, dashboard links and deployment workflow before installation.

## Services

| Service | Address | Where it runs |
| --- | --- | --- |
| SSH | `ssh bubun@valkyrie.local` | OpenSSH on TCP 22 |
| Homepage | [https://valkyrie.local/](https://valkyrie.local/) or [HTTP overview](http://valkyrie.local/) | Nginx read-only HTTPS gateway on 443; Django + Waitress on 80 |
| Deployment logs | [http://valkyrie.local/#deployments](http://valkyrie.local/#deployments) | Homepage sidebar |
| Portainer CE | [https://valkyrie.local:9443/](https://valkyrie.local:9443/) | Docker, with a USB-backed data filesystem |
| Docker install | [Integrated view](https://valkyrie.local/#docker) or [direct](https://valkyrie.local:9444/) | Separate password-protected HTTPS installer |
| Browser terminal | Dashboard bottom panel or [direct](https://valkyrie.local:9445/) | ttyd over HTTPS with local SSH login as bubun and a reconnectable tmux session |
| Reboot / power off | [Reboot](https://valkyrie.local:9444/power/reboot) / [Power off](https://valkyrie.local:9444/power/poweroff) | Confirm each action with the current Alpine administrator password |

Use the reserved IP address if the client cannot resolve `valkyrie.local`. Access is intended for a trusted local network. Do not forward these ports from the Internet.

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
  OS --> Terminal["Browser SSH terminal · port 9445"]
  Installer --> Storage["RAM / USB / mounted SSD"]
```

The local launcher polls GitHub approximately every two minutes, checks a candidate release and keeps the last working ZIP on USB. The homepage account is unprivileged. Portainer and the installer can administer Docker and must be treated as privileged interfaces. The compact, fixed 40 CSS-pixel homepage header opens the docked HTTPS terminal and links to power controls. Docker install is an internal view. The [secure dashboard setup](alpine/installer/README.md#13-secure-integrated-dashboard) adds a read-only Nginx gateway on port 443 and preserves the separate administrator and SSH origins. Automatic homepage deploys do not update trusted host infrastructure. The sidebar can collapse to a 48px icon-only rail on desktop, with the preference saved in the browser. See [dashboard navigation](docs/03-homepage-cicd.md#collapsible-navigation). The terminal transports a local SSH login and attaches to the user's named tmux session only after authentication. It survives browser disconnects, not host reboots. It has its own non-admin service account; OpenRC prepares its writable RAM log on each start (see the [terminal troubleshooting instructions](alpine/installer/README.md#122-verify-the-two-https-endpoints-before-password-entry)); the root installer verifies a fresh password before running a normal reboot or shutdown.

## Repository map

| Path | Responsibility |
| --- | --- |
| [homepage/](homepage/) | Dashboard source, automatic service discovery, favicon, deployment API and tests |
| [homepage/config.json](homepage/config.json) | Configured app links, categories, scan interval and excluded ports |
| [alpine/setup.sh](alpine/setup.sh) | First-time installation of the trusted homepage launcher |
| [alpine/portainer-usb.sh](alpine/portainer-usb.sh) | Fresh USB-backed Portainer installation |
| [alpine/installer/README.md](alpine/installer/README.md) | Complete install/usage guide for the HTTPS Compose uploader, PAM authentication, browser terminal, power controls and project restore |
| [.github/workflows/homepage.yml](.github/workflows/homepage.yml) | Homepage test and publication pipeline |
| [projects/](projects/) | Future independent applications |
| [docs/](docs/) | Setup, administration and recovery wiki |

## Before you change anything

- Start with a backup of the boot USB and important application data.
- Read the relevant guide and understand which files are RAM-backed and which are persistent.
- Keep credentials, private keys, Compose secrets, backups and runtime data out of Git.
- Update the README index and the appropriate guide in the same change whenever behavior, commands, paths, ports, dependencies, authentication or persistence changes. See [repository maintenance instructions](AGENTS.md).

## Verification

After completing the guides, test SSH, the homepage, Portainer, the deployment log, browser SSH terminal and a small Compose project. Check power-control password prompts without confirming a shutdown unless intended. Reboot once and verify all enabled services and persistent data. A successful GitHub workflow means the release was published, while the server's health check and log confirm installation.

The documentation reflects the existing Alpine host configuration and repository implementation. The full clean-install sequence still requires a practical test on a spare USB or VM before treating it as a disaster-recovery rehearsal.
