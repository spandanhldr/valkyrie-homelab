# 04 · The dashboard

[Home](../README.md) · [All guides](README.md) · [← Core services: system agent and Backend API](03-core-services.md) · [Sign-in, Docker apps, terminal and power →](05-console-and-docker-apps.md)

The homepage is the **frontend layer**: a small Django application that serves the dashboard pages and their static files. It holds no host data itself; the page in your browser calls the [Backend API](13-backend-api.md) through the signed-in HTTPS gateway for metrics, apps, files, VMs, Docker and the terminal. The [installer](02-installer.md) packs the `homepage/` folder of your source copy into a release; the [system agent](14-system-agent.md) checks it and runs Django as the unprivileged `valhome` user on `127.0.0.1:80`, so it is reachable only through the [console](05-console-and-docker-apps.md) at `https://valkyrie.local/`.

### Dashboard density

At 100% browser zoom, Valkyrie uses a 40 CSS-pixel header, 14px hostname, 16px action icons, 32px desktop navigation rows and 24px page headings, with responsive cards and larger mobile navigation targets. Refresh the browser after a new release is active.

### Live host resources

The Overview page opens with animated cards for **CPU**, **Memory**, **Storage**, **GPU** (shown only when a GPU is detected) and **Network**. They refresh every 3 seconds while the tab is visible. Ring gauges and storage bars glide to each new value, and the CPU, memory, GPU and network cards draw a sparkline of the last 40 samples (about two minutes). Hover over a value for details. **Clock** on the Memory card is the speed the memory is set to, in MT/s (3200 MT/s is often written as 3200 MHz); it is hidden when the firmware does not report it, as in most VMs, and needs **Core** and **Homepage** updated. A card turns amber at 70% and red at 90%. Uptime appears under the cards. Animations are off when the operating system requests reduced motion.

The Backend API measures them (`backend/valkyrie_api/metrics.py`, with `psutil`):

| Card | Source | Notes |
| --- | --- | --- |
| CPU | `psutil.cpu_percent()` since the previous request, core count, load average, temperature from `coretemp`/`k10temp` | The first reading after a homepage restart may show 0%. Temperature appears only when the kernel exposes a CPU sensor. |
| Memory | `total - available` from `psutil.virtual_memory()` | On this diskless host the RAM figure includes the RAM-backed root filesystem and Docker data. |
| Storage | Real mounted filesystems (for example `/media/usb` and a mounted SSD), largest six | RAM filesystems (`tmpfs`, `overlay`, `squashfs` and so on) are excluded, so the RAM root does not appear here. Mounts the unprivileged API cannot read are skipped. With no extra disks mounted, only the boot USB is shown. |
| GPU | Intel/AMD: world-readable files under `/sys/class/drm/card*`. NVIDIA: `nvidia-smi`, if installed in `/usr/bin` | **AMD** (`amdgpu`): busy %, clock, VRAM, temperature, power. **Intel** (`i915`): busy % estimated from RC6 sleep residency, plus clock; integrated GPUs have no dedicated VRAM, so that row is hidden. **NVIDIA**: busy %, VRAM, temperature, power, clock (the proprietary driver is rarely available on Alpine). The first GPU fills the ring; further GPUs appear as bars below it. If the driver exposes no busy figure, the ring shows clock speed as a share of the maximum. |
| Network | Byte counters of physical interfaces, rate from the change between requests | Loopback and virtual `veth*`, `docker*`, `br-*`, `tun*`, `tap*`, `wg*` interfaces are excluded to avoid double counting container traffic. |

The Overview is arranged from top to bottom: **Host resources**, **Apps**, then **Virtual machines**, **Containers** and **Shares** side by side (stacked on narrow screens). Shares appears only when at least one SMB share exists ([file sharing](10-file-sharing.md)). Containers lists running containers first with state or health, image, CPU, memory, uptime, Compose project and clickable published ports; stopped containers are folded under *Show N stopped*. Click a container to open it on the **Containers** page (logs, actions, editing; see the [console guide](05-console-and-docker-apps.md#9-manage-containers)). The data comes from the agent's Docker inventory; neither Django nor the API touches the Docker socket.

To check the data on the server without a browser, see [core · Verify](03-core-services.md#verify); the dashboard reads it from `/__valkyrie/api/v1/overview`.

### Collapsible navigation

1. Open [https://valkyrie.local/](https://valkyrie.local/) and sign in.
2. Click the double-left chevron at the top of the sidebar to switch to a 48 CSS-pixel icon-only rail. The sidebar stays in place while the page scrolls. On phones and narrow tablets it is a row below the top bar that also stays in place: swipe it sideways for the other pages.
3. Hover over an icon for its label, or use Tab and Enter: **Overview**, **Files**, **Shares**, **Docker install**, **Containers**, **Virtual machines**, **Disks**. Docker install uses the Docker whale mark from [Simple Icons](https://github.com/simple-icons/simple-icons/blob/15.0.0/icons/docker.svg), bundled locally. Docker is a trademark of Docker, Inc.
4. Click the double-right chevron to expand it again. The choice is saved in the browser's local storage.

### Watchdog

The **Watchdog** sidebar page lists monitors (websites, ports, ping, DNS, containers, VMs, services, free space, disk health, mounts, SMB shares and custom commands) with their state, 24-hour uptime bars and response times. Click one for a 24-hour or 7-day chart and its events. **Edit workflow** opens a full-screen, n8n-style canvas: the check is the trigger, and you drag steps (notifications, messages, email, HTTP, commands, start/stop/restart, keep stopped, wait, if, limit, repeat) onto its **On failure** and **On success** outputs. See the [Watchdog guide](11-watchdog.md). Update both Core and Homepage to use it.

### Docker install, files, VMs and terminal

All dashboard views are pages of this Django app and call the API through the same session; there are no other ports or extra passwords, except that Docker installs, reboot and power-off ask for the password again. See the [console guide](05-console-and-docker-apps.md) for sign-in, Docker install and the terminal, and the [VM guide](07-virtual-machines.md). The **New VM** form is shared by all guests: choose firmware, Secure Boot (on by default with supported UEFI), TPM, disk bus and network model separately. Check **Autostart** only for disk-backed VMs to start them after a server reboot. Advanced hardware settings are optional. Existing installations need both **Core** and **Homepage** updated for the unified form; existing VMs are not modified.

## 1. Install or update the homepage

The [installer](02-installer.md)'s `homepage` component does this (it needs `core`). **On the server, over SSH**, with the newest sources:

```sh
wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
```

(or, with a copy already in `/tmp/valkyrie-source`: `doas sh /tmp/valkyrie-source/alpine/install.sh`). Tick `homepage` (or its *update* line). The component:

1. installs Django from the Alpine repositories;
2. packs every file of `homepage/` except tests into a release zip, named by a fingerprint of its contents;
3. leaves it on the boot USB as `/media/usb/valkyrie-home/incoming.zip`;
4. waits while the system agent starts it as `valhome` and checks `http://127.0.0.1/`. A healthy release becomes `current.zip` and the one before it is kept as `previous.zip`; an unhealthy one is rejected and the running release stays (the installer then stops with the reason).

Nothing is downloaded by the server afterwards: the dashboard changes only when you run the installer again. Servers from older versions also lose their GitHub update files (`/etc/valkyrie-host/deploy_key`, `deploy_key.pub`, `known_hosts`, `public-source`) at this step.

Verify:

```sh
doas tail -n 5 /var/log/valkyrie-home.log
ls -lh /media/usb/valkyrie-home/
doas netstat -lntp | grep ':80 '
```

Expected: `Healthy homepage <fingerprint>` and `Saved on USB <fingerprint>`; `current.zip` (and after an update `previous.zip`) on the USB; python3 listening on `127.0.0.1:80` only. If not, see [troubleshooting](12-operations.md#homepage-does-not-start).

## 2. Customize app cards

Apps are detected, not configured: start a container that publishes a web port and its card appears within about 30 seconds, with the Compose project as its category and a logo matched from the image name (for example `lscr.io/linuxserver/jellyfin` gets the Jellyfin logo). Logos come from the open-source [dashboard-icons](https://github.com/homarr-labs/dashboard-icons) collection (Apache-2.0); the **server** downloads them from `cdn.jsdelivr.net` and caches them, so your browser never contacts the CDN. Without Internet access, cards show initials.

A found app stays listed while it is stopped (it shows as stopped, under *All*) as long as its container or VM port forward still exists. Once the container is removed, or the project deleted, the card disappears at the next scan. While Docker is not answering, nothing is forgotten. Extra links you added in **Dashboard settings** always stay.

Hover a card (on a phone, tap the ✎ button) to edit:

| Setting | What it does |
| --- | --- |
| Name, Category | Text shown on the card. Leave the name empty to use the detected one. |
| Logo | **Automatic** (matched from the image), **Icon library** (search 2,000+ logos), **Upload** (PNG, JPEG, WebP or SVG up to 200 KB) or **Initials**. |
| Port, Protocol, Path | Which of the container's ports the card opens, HTTP or HTTPS, and a path such as `/web` or `/admin`. |
| Hide this app | Removes the card from the overview. Choose **Hidden** in the filter to find it and unhide it. |
| Remove | Only for an app that is not running: removes its card and your changes to it, for example after you deleted the app inside a VM. Nothing on the server or the VM is deleted. If the app runs again, it comes back by itself. Update **Core** and **Homepage** for this. |

**Reset to detected** removes all your changes for that card. Edits are kept by the Backend API in `/var/lib/valkyrie-api/apps.json`; the agent copies them to `/media/usb/valkyrie-api/` within about 10 seconds, so they survive reboots and homepage updates. Cards are keyed by container name (`c:jellyfin`), VM name or port, so recreating a container with the same name keeps its customization. Edits need the signed-in session; uploaded images are checked for type and size and shown only as `<img>` data URLs.

### How apps are found (no port lists)

Nothing is configured by port number. Every scan (every 30 seconds by default):

- **On this server:** every listening TCP port (from the kernel's socket list) and every port a container publishes is asked for its start page (`GET /`, HTTP then HTTPS, redirects not followed). An answer below 400, or 401/403 (a sign-in page), makes it an app. Services that only speak HTTP to programs answer 404 or another error on `/` (Docker's API, device and printer services, many APIs) and are left out, and services that do not speak HTTP at all (SSH, Samba, databases) never answer. Valkyrie's own ports (the dashboard and its services: 80, 443, 9444–9447) are never shown.
- **Inside VMs:** Apps inside VMs are found too, without a list of port numbers. For a running VM with its own LAN address (a **Routed LAN IP** card, or a **Bridge** card whose address the guest agent reports):

1. **Which ports listen:** the system agent asks the guest through the QEMU guest agent (it runs one fixed, read-only command: `netstat -an` on Windows, reading `/proc/net/tcp` on Linux; listening ports only, sockets bound to loopback left out). Refreshed every minute. Without a guest agent — or when the guest agent does not allow running commands (some Linux distributions block `guest-exec`) — the API sweeps all 65535 TCP ports of the VM's address instead, slowly in the background (once at first, then every 30 minutes; a few minutes for a Windows VM whose firewall drops closed ports). Turn the sweep off in **Dashboard settings** (below).
2. **Which are web apps:** each listening port is asked for its start page (`GET /`, redirects not followed, HTTP and HTTPS). An answer below 400, or 401/403 (a sign-in page), is an app; 404 and other errors are services that only speak HTTP to programs (for example Windows remote management on 5985), and file sharing or remote desktop do not answer HTTP at all. A port that is not an app is asked again after a minute, then less and less often (at most 10 minutes apart), and at once when you click the refresh button.
3. **The card:** one per app, named from the page title (for example *qBittorrent WebUI*; *win-server · port 8080* when the page has none), with the logo guessed from that name, opening at the VM's address (`http://192.168.1.100:8080/`). Rename it or change its logo with the pencil like any app.

Apps of a stopped VM show *not running*; they are forgotten when the VM no longer has that address. An app you deleted inside a VM that still runs looks the same as a stopped one, so remove its card yourself: pencil → **Remove**. NAT VMs show their port forwards instead (their internal 10.73.x addresses are not reachable from your network). Only addresses from Valkyrie's own VM list are probed — never an address from a request. Update **Core** and **Homepage** for this.

To hide one card but keep it discoverable, use **Hide this app** on the card.

### Dashboard settings

Everything else is changed on the dashboard: the **⚙** button next to the search box in **Apps** (it shows when you opened the dashboard through `https://valkyrie.local/`).

| Setting | What it does | Default |
| --- | --- | --- |
| Title | The name in the browser tab and header | Valkyrie |
| Look for apps every | Seconds between scans (10–3600). The refresh button (↻) next to the filter looks for apps now; a port that just opened inside a VM can take up to a minute longer, until the guest agent reports it | 30 |
| Look for apps on | **Automatic** looks at every address of the server; choose one (for example Ethernet when the server also has Wi-Fi) to show only apps reachable on it | Automatic |
| Never show these ports | Ports you never want as cards, separated by commas | none |
| Look for apps in VMs without a guest agent | The slow background sweep described above | on |
| Extra links | A card for a service on this server that cannot be found by itself: name, port, HTTP/HTTPS, category | none |

**Save** checks every value (a port must be 1–65535, every link needs a name, two links cannot share a port) and shows what is wrong without saving anything; the dashboard shows the result of a fresh scan straight away. **Reset to defaults** removes all of these settings (your app card edits stay). The settings are kept by the Backend API in `/var/lib/valkyrie-api/dashboard.json`, copied to `/media/usb/valkyrie-api/` within about 10 seconds, so they survive reboots and homepage updates. Update **Core** and **Homepage** for this.

There is no settings file to edit. A settings file from older versions (`/etc/valkyrie-api/local.json`) is carried over into these settings once, the first time the updated API starts, and ignored after that; the homepage release no longer ships a `config.json`.

## 3. Change the dashboard

Edit `homepage/` in your copy of the repository, test it, then copy the sources to the server and run the installer, ticking the *update* line for `homepage`.

Local tests on a development machine with Python 3.12 and a virtual environment:

```sh
cd homepage
python -m venv .venv
```

Activate the environment using `source .venv/bin/activate` on Linux/macOS or `.\.venv\Scripts\Activate.ps1` in PowerShell, then run:

```sh
python -m pip install -r requirements.txt
python -m compileall -q .
python -m django check --settings=homepage.settings
python -m unittest -v
```

`python -m unittest` also checks that every script in the pages parses, when Node.js is installed. Do not commit the virtual environment. GitHub Actions runs the same tests on every push and pull request; it does not deploy anything.

The homepage release contains only Django pages and static files; it never replaces or runs the root services.

Continue to [05 · Sign-in, Docker apps, terminal and power](05-console-and-docker-apps.md).
