# 03 · Django homepage, GitHub CI/CD and deployment logs

[Home](../README.md) · [Previous: Docker and Portainer](02-docker-portainer.md) · [Next: Console and Docker install](04-docker-installer.md)

The homepage is the **frontend layer**: a small Django application that serves the dashboard pages and their static files. It holds no host data itself; the page in your browser calls the [Backend API](../backend/README.md) through the signed-in HTTPS gateway for metrics, apps, files, VMs, Docker and the terminal. The [system agent](../system-agent/README.md) downloads each release from the `deploy/homepage` branch of the public project or of your private fork and runs Django as the unprivileged `valhome` user on `127.0.0.1:80`, so it is reachable only through the [console](../alpine/console/README.md) at `https://valkyrie.local/`.

### Dashboard density

At 100% browser zoom, Valkyrie uses a 40 CSS-pixel header, 14px hostname, 16px action icons, 32px desktop navigation rows and 24px page headings, with responsive cards and larger mobile navigation targets. Refresh the browser after a new release is active.

### Live host resources

The Overview page opens with animated cards for **CPU**, **Memory**, **Storage**, **GPU** (shown only when a GPU is detected) and **Network**. They refresh every 3 seconds while the tab is visible. Ring gauges and storage bars glide to each new value, and the CPU, memory, GPU and network cards draw a sparkline of the last 40 samples (about two minutes). Hover over a value for details. A card turns amber at 70% and red at 90%. Uptime appears under the cards. Animations are off when the operating system requests reduced motion.

The Backend API measures them (`backend/valkyrie_api/metrics.py`, with `psutil`):

| Card | Source | Notes |
| --- | --- | --- |
| CPU | `psutil.cpu_percent()` since the previous request, core count, load average, temperature from `coretemp`/`k10temp` | The first reading after a homepage restart may show 0%. Temperature appears only when the kernel exposes a CPU sensor. |
| Memory | `total - available` from `psutil.virtual_memory()` | On this diskless host the RAM figure includes the RAM-backed root filesystem and Docker data. |
| Storage | Real mounted filesystems (for example `/media/usb` and a mounted SSD), largest six | RAM filesystems (`tmpfs`, `overlay`, `squashfs` and so on) are excluded, so the RAM root does not appear here. Mounts the unprivileged API cannot read are skipped. With no extra disks mounted, only the boot USB is shown. |
| GPU | Intel/AMD: world-readable files under `/sys/class/drm/card*`. NVIDIA: `nvidia-smi`, if installed in `/usr/bin` | **AMD** (`amdgpu`): busy %, clock, VRAM, temperature, power. **Intel** (`i915`): busy % estimated from RC6 sleep residency, plus clock; integrated GPUs have no dedicated VRAM, so that row is hidden. **NVIDIA**: busy %, VRAM, temperature, power, clock (the proprietary driver is rarely available on Alpine). The first GPU fills the ring; further GPUs appear as bars below it. If the driver exposes no busy figure, the ring shows clock speed as a share of the maximum. |
| Network | Byte counters of physical interfaces, rate from the change between requests | Loopback and virtual `veth*`, `docker*`, `br-*`, `tun*`, `tap*`, `wg*` interfaces are excluded to avoid double counting container traffic. |

The Overview is arranged from top to bottom: **Host resources**, **Apps**, then **Virtual machines** and **Containers** side by side (stacked on narrow screens). Containers lists running containers first with state or health, image, CPU, memory, uptime, Compose project and clickable published ports; stopped containers are folded under *Show N stopped*. Click a container to open it on the **Containers** page (logs, actions, editing; see the [console guide](../alpine/console/README.md#9-manage-containers)). The data comes from the agent's Docker inventory; neither Django nor the API touches the Docker socket.

To check the data on the server without a browser, see [core · Verify](../alpine/core/README.md#verify); the dashboard reads it from `/__valkyrie/api/v1/overview`.

### Collapsible navigation

1. Open [https://valkyrie.local/](https://valkyrie.local/) and sign in.
2. Click the double-left chevron at the top of the sidebar to switch to a 48 CSS-pixel icon-only rail.
3. Hover over an icon for its label, or use Tab and Enter: **Overview**, **Files**, **Docker install**, **Containers**, **Virtual machines**, **Disks**, **Deployment logs**. Docker install uses the Docker whale mark from [Simple Icons](https://github.com/simple-icons/simple-icons/blob/15.0.0/icons/docker.svg), bundled locally. Docker is a trademark of Docker, Inc.
4. Click the double-right chevron to expand it again. The choice is saved in the browser's local storage.

### Docker install, files, VMs and terminal

All dashboard views are pages of this Django app and call the API through the same session; there are no other ports or extra passwords, except that Docker installs, reboot and power-off ask for the password again. See the [console guide](../alpine/console/README.md) for sign-in, Docker install and the terminal, and the [VM guide](../alpine/vm/README.md).

## 1. Choose where updates come from

- **public** (default): the public Valkyrie project, downloaded anonymously over HTTPS. Nothing to prepare.
- **fork**: your own private copy, as described in [alpine/README.md · Step 1](../alpine/README.md#step-1--optional-your-own-private-fork). Use it to change the dashboard or to decide which releases reach your server.

The installer asks; the dashboard's GitHub links follow the repository recorded by the CI workflow in each release (`release.json`), so no source file needs editing.

With **fork**, open your repository's **Settings → Actions** and ensure GitHub Actions is enabled and the publish job may write contents. In the **Actions** tab, select **Homepage**, choose **Run workflow** on `master` if no successful run exists, and wait for both jobs to pass. Confirm that the branch `deploy/homepage` exists. Never edit that branch by hand.

## 2. Connect the server to your repository

The [installer](../alpine/README.md)'s `homepage` component does this (it needs `core`). **On the server, over SSH**:

```sh
doas sh /tmp/valkyrie-source/alpine/install.sh
```

Choose `homepage`. With **public** it installs Django, checks that `https://github.com/<owner>/<name>` has a `deploy/homepage` branch and writes `/etc/valkyrie-host/public-source`; the agent then downloads over HTTPS (outbound 443 only). With **fork** it installs Django, creates a read-only deploy key in `/etc/valkyrie-host/` and prints its public line (`ssh-ed25519 …`). In your repository open **Settings → Deploy keys → Add deploy key**, title it `<hostname>-readonly`, paste the line, keep **Allow write access** off, and press Enter in the installer. GitHub's ED25519 host key is pinned (check it against [GitHub's SSH fingerprints](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/githubs-ssh-key-fingerprints)); the server needs only outbound SSH to GitHub.

The agent notices the key within 10 seconds; no restart. Verify:

```sh
doas tail -n 5 /var/log/valkyrie-home.log
ls -lh /media/usb/valkyrie-home/
doas netstat -lntp | grep ':80 '
```

Expected: `Healthy homepage <commit>` and `Saved on USB <commit>`; `current.zip` (and later `previous.zip`) on the USB; python3 listening on `127.0.0.1:80` only. If not, see [troubleshooting](05-operations.md#homepage-does-not-start).

## 3. Deployment logs

Open [Deployment logs](https://valkyrie.local/#deployments). The agent reads its own launcher log (as root) and the release archives on the USB, and returns only known events with commit, time and GitHub actor. No permission changes are needed. The log is in RAM and starts again after a reboot; the last two USB archives give limited durable history.

## 4. Customize app cards

Apps are detected, not configured: start a container that publishes a web port and its card appears within about 30 seconds, with the Compose project as its category and a logo matched from the image name (for example `lscr.io/linuxserver/jellyfin` gets the Jellyfin logo). Logos come from the open-source [dashboard-icons](https://github.com/homarr-labs/dashboard-icons) collection (Apache-2.0); the **server** downloads them from `cdn.jsdelivr.net` and caches them, so your browser never contacts the CDN. Without Internet access, cards show initials.

Hover a card (on a phone, tap the ✎ button) to edit:

| Setting | What it does |
| --- | --- |
| Name, Category | Text shown on the card. Leave the name empty to use the detected one. |
| Logo | **Automatic** (matched from the image), **Icon library** (search 2,000+ logos), **Upload** (PNG, JPEG, WebP or SVG up to 200 KB) or **Initials**. |
| Port, Protocol, Path | Which of the container's ports the card opens, HTTP or HTTPS, and a path such as `/web` or `/admin`. |
| Hide this app | Removes the card from the overview. Choose **Hidden** in the filter to find it and unhide it. |

**Reset to detected** removes all your changes for that card. Edits are kept by the Backend API in `/var/lib/valkyrie-api/apps.json`; the agent copies them to `/media/usb/valkyrie-api/` within about 10 seconds, so they survive reboots and homepage updates. Cards are keyed by container name (`c:jellyfin`), VM name or port, so recreating a container with the same name keeps its customization. Edits need the signed-in session; uploaded images are checked for type and size and shown only as `<img>` data URLs.

### Other settings in config.json

[homepage/config.json](../homepage/config.json) holds the title, scan interval, LAN IP selection and `exclude_ports` (the `dashboard_port` key is ignored). To never show a port, add it to `exclude_ports`; to hide a card while keeping it discoverable, use **Hide this app**. The `links` list can add a fixed link (`{"name": "Router", "port": 8081, "scheme": "http", "category": "Network"}`) for a service that does not answer discovery probes.

A server-specific override replaces the whole Git-managed file. **On the server**:

```sh
doas cp /run/valkyrie-home/app/config.json /etc/valkyrie-api/local.json
doas vi /etc/valkyrie-api/local.json
doas chown root:valapi /etc/valkyrie-api/local.json
doas chmod 640 /etc/valkyrie-api/local.json
doas lbu include /etc/valkyrie-api/local.json
doas lbu commit
doas rc-service valkyrie-api restart
```

Invalid JSON is ignored and the release's `config.json` is used. To return to Git management, remove the file, run `doas lbu include -r /etc/valkyrie-api/local.json`, `doas lbu commit` and restart `valkyrie-api`.

## 5. Publish code changes automatically

On your development computer, inside the cloned repo:

```sh
git switch master
git pull --ff-only origin master
# Make and review changes to the homepage and the relevant documentation.
git status --short
git add homepage README.md docs
git diff --cached
git commit -m "Update homepage and documentation"
git push origin master
```

The Homepage workflow runs for changes to `homepage/**` or its workflow file, or via manual dispatch. It compiles Python, runs Django checks and unit tests, then writes the tested homepage tree plus source commit and GitHub actor metadata to `deploy/homepage`.

The system agent on the server checks approximately every 120 seconds, starts the new homepage, checks its HTTP endpoints and saves the release to USB if healthy. A bad release is rejected and the previous cached version is tried. Only the server log and deployment page confirm activation on Valkyrie. A green GitHub run confirms publication.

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

Do not commit the virtual environment. For host runtime dependencies, update the corresponding Alpine packages and cache as required.

### Which changes auto-deploy?

| Path | Behavior |
| --- | --- |
| `homepage/` | Tests and publishes via GitHub Actions |
| `.github/workflows/homepage.yml` | Runs the Homepage workflow |
| `alpine/`, `backend/`, `system-agent/` | Trusted host code. Tested by their own workflows; installed only by you over SSH ([installer](../alpine/README.md)) |
| `README.md`, `docs/` | Documentation only; no restart or deployment required |
| `projects/` | Independent project workflows when implemented |

The homepage release contains only Django pages and static files; it never replaces or runs the root services. Do not change the workflow to execute unreviewed root-level infrastructure from the deployment branch.

Continue to [04 · Console and Docker install](04-docker-installer.md).
