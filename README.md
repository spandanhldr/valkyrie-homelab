<p align="center">
  <img src="docs/images/banner.svg" alt="Valkyrie — your home server, in one beautiful dashboard" width="100%">
</p>

<p align="center">
  <a href="https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/alpine.yml"><img alt="Alpine install and reboot test" src="https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/alpine.yml/badge.svg"></a>
  <a href="https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/system-agent.yml"><img alt="System agent" src="https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/system-agent.yml/badge.svg"></a>
  <a href="https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/backend.yml"><img alt="Backend API" src="https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/backend.yml/badge.svg"></a>
  <a href="https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/homepage.yml"><img alt="Dashboard" src="https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/homepage.yml/badge.svg"></a>
</p>

<p align="center">
  <b>An Unraid / Proxmox alternative that runs entirely from RAM, boots from a USB stick,<br>and is managed from one fast, no-code web dashboard.</b>
</p>

<p align="center">
  <a href="#-install-in-three-steps"><b>Install</b></a> &nbsp;·&nbsp;
  <a href="#-what-you-get"><b>Features</b></a> &nbsp;·&nbsp;
  <a href="#-a-look-inside"><b>Screenshots</b></a> &nbsp;·&nbsp;
  <a href="docs/README.md"><b>Documentation</b></a>
</p>

<br>

<p align="center">
  <a href="https://cdn.jsdelivr.net/gh/spandanhldr/valkyrie-homelab@master/docs/images/valkyrie.mp4"><img src="docs/images/valkyrie-preview.webp" alt="Watch the Valkyrie film: the dashboard comes together, apps appear on their own and a Watchdog workflow reacts to a failure" width="100%"></a>
  <br>
  <sub>▶ <b>Watch the film</b> — 34 seconds, sound on</sub>
</p>

<br>

<p align="center">
  <img src="docs/images/dashboard.png" alt="The Valkyrie dashboard: live CPU, memory, storage and network, app cards, virtual machines and containers" width="100%">
</p>

<br>

## ✨ Why Valkyrie

<table>
<tr>
<td width="33%" valign="top">

### 🧊 Runs from RAM
Alpine Linux in diskless mode: the system lives in memory and boots from a USB stick, so your disks hold only your data. A reboot always brings back a clean, known system — with your settings, apps and VMs restored.

</td>
<td width="33%" valign="top">

### 🖱️ No code, no config files
Everything — apps, VMs, disks, shares, monitors, updates — is done in the browser. Apps you start are found and shown automatically, with their logos. The terminal is there when you want it, never because you need it.

</td>
<td width="33%" valign="top">

### 🛡️ Secure by design
HTTPS sign-in with your server password, four separated layers where only a small, audited agent runs as root, the password asked again for anything dangerous, and secrets that never leave the server.

</td>
</tr>
</table>

## 🚀 What you get

| Feature | What you can do |
| --- | --- |
| 📊 **Live overview** | Animated CPU, memory, storage, GPU and network, with every app, VM, container and share at a glance |
| 🧩 **Apps, found for you** | Start a container or a VM and its web app gets a card with its logo — no ports to type in |
| 🐳 **Docker apps** | Paste a Compose file, pick RAM, USB or SSD, check ports and folders, install — restored after every reboot |
| 📦 **Containers** | Start, stop, logs, and edit every setting of any container |
| 🖥️ **Virtual machines** | Windows 11 and Linux on QEMU/KVM: Secure Boot, TPM, GPU/USB passthrough, snapshots, clones, browser console |
| 💾 **Disks** | Partition, format, mount, SMART health, and move everything to a new disk — the boot USB is always protected |
| 📁 **Files** | A full file manager for the whole server, with drag-and-drop uploads and a password-locked root mode |
| 🔗 **File sharing** | SMB shares for Windows, macOS, Linux and phones, with per-user read or read & write |
| 🐕 **Watchdog** | Monitor websites, ports, devices, apps, disks and shares; draw what happens on failure and success on an n8n-style canvas |
| 🔄 **Updates** | Alpine security updates or everything, now or on a schedule, with notifications in the bell |
| ⌨️ **Terminal** | Tabbed, reconnectable shells in the browser when you want one |

## 👀 A look inside

<table>
<tr>
<td width="50%"><img src="docs/images/watchdog-editor.png" alt="Watchdog workflow editor: a check, then a wait, a second check, a restart, an email and a phone message"><p align="center"><sub><b>Watchdog workflows</b> — drag nodes, connect them, done</sub></p></td>
<td width="50%"><img src="docs/images/run-workflow.png" alt="Run workflow window listing in plain words what will happen"><p align="center"><sub><b>Run before you save</b> — in plain words, what will really happen</sub></p></td>
</tr>
<tr>
<td width="50%"><img src="docs/images/virtual-machines.png" alt="Virtual machines page with a Windows server and an Ubuntu VM running"><p align="center"><sub><b>Virtual machines</b> — Windows and Linux side by side</sub></p></td>
<td width="50%"><img src="docs/images/watchdog.png" alt="Watchdog monitor list with uptime bars"><p align="center"><sub><b>Monitors</b> — uptime at a glance, grouped your way</sub></p></td>
</tr>
</table>

## 📦 Install in three steps

### What you need

- A 64-bit (x86-64) PC or mini PC. Any recent Intel or AMD CPU works; VMs need VT-x / AMD-V turned on in the BIOS.
- A reliable **USB stick of 16 GB or more** to boot from (it is erased while preparing it), and ideally an SSD or HDD for your apps and data.
- A network cable or Wi-Fi, and another computer on the same network.

### 1 · Put Alpine Linux on the USB stick

Install **Alpine Linux in diskless mode** on the USB stick, following **[guide 01](docs/01-install-alpine.md)** step by step (on the server's own screen and keyboard). At the end you can sign in to the server over SSH.

### 2 · Run the Valkyrie installer

On your own computer, connect to the server and paste one command:

```sh
ssh admin@valkyrie.local
wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
```

> `admin` and `valkyrie` are examples — use the user name and host name you chose in step 1.

A full-screen menu asks a couple of questions, shows what will be installed, and sets everything up. Keep every component ticked unless you know you don't need it. ([Installer guide](docs/02-installer.md))

### 3 · Open the dashboard

Browse to **<https://valkyrie.local>** and sign in with the same user name and password. Your browser warns about the certificate once: it is the server's own, made during install ([why, and how to check it](docs/05-console-and-docker-apps.md#2-sign-in-and-check-the-certificate)).

That's it. Reboot the server once to see everything come back on its own.

<details>
<summary><b>🔁 Updating later</b></summary>
<br>

Run the same command again on the server, and tick the parts you want to update:

```sh
wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
```

Your apps, VMs, monitors and settings stay as they are. Nothing updates itself without you. ([Details](docs/02-installer.md))

</details>

## 🧱 How it works

```mermaid
flowchart LR
  B["🌐 Browser"] -->|"HTTPS"| G["Session gateway"]
  G --> D["Dashboard pages"]
  G --> A["Backend API<br/><sub>no root rights</sub>"]
  A -->|"private socket"| S["System agent<br/><sub>root, fixed operations</sub>"]
  S --> H["Alpine · Docker · QEMU · disks"]
```

Only the small system agent runs as root, and it accepts nothing but a fixed list of checked operations from the API. Ports open on your network: **443** (HTTPS, with 80 redirecting), **22** (SSH) and, if you share folders, **445** (SMB). [More in the core services guide](docs/03-core-services.md).

## 📚 Documentation

Every guide is written for beginners, with exact commands and what you should see.

| Start | Use | Look after |
| --- | --- | --- |
| [Install Alpine](docs/01-install-alpine.md) | [The dashboard](docs/04-dashboard.md) | [Operations & recovery](docs/12-operations.md) |
| [The installer](docs/02-installer.md) | [Docker apps & sign-in](docs/05-console-and-docker-apps.md) | [Disk management](docs/08-disk-management.md) |
| [Core services](docs/03-core-services.md) | [Virtual machines](docs/07-virtual-machines.md) | [Watchdog](docs/11-watchdog.md) |

→ **[All guides](docs/README.md)** · Contributing or using an AI assistant on this code? Read **[AGENTS.md](AGENTS.md)** first.

<br>

<p align="center"><sub>Made for homelabs · Runs on Alpine Linux · Every change is tested on a real diskless Alpine install and reboot</sub></p>
