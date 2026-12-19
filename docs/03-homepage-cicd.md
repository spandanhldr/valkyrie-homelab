# 03 · Django homepage, GitHub CI/CD and deployment logs

[Home](../README.md) · [Previous: Docker and Portainer](02-docker-portainer.md) · [Next: Docker installer](04-docker-installer.md)

The homepage is a lightweight Django application served by Waitress at loopback port 80 after secure console setup. It lists configured local services and discovers HTTP/HTTPS listeners and Docker-published TCP ports. The left sidebar includes **Deployment logs** and **Docker install**. The fixed 40 CSS-pixel top bar displays the actual server hostname in uppercase and links to the browser terminal, reboot, power-off and user-account controls. Ports 443, 9444 and 9445 are reserved for the HTTPS dashboard and administrative interfaces and do not appear as service cards. Install the trusted host services using [the installer README](../alpine/installer/README.md#12-host-controls-terminal-reboot-and-power-off); a homepage-only CI/CD deployment cannot install them. If the terminal service crashes with a stderr log permission error, follow the [terminal troubleshooting instructions](../alpine/installer/README.md#122-verify-the-two-https-endpoints-before-password-entry).

### Dashboard density

At 100% browser zoom, Valkyrie uses a 40 CSS-pixel header, 14px hostname, 16px action icons, 32px desktop navigation rows and 24px page headings. The overview and deployment logs are compact and aligned to the content area, with responsive cards and larger mobile navigation targets. Browser zoom and display scaling can change physical pixel sizes. These visual updates are delivered through the normal homepage CI/CD process; refresh the browser after the new release is active. The separate HTTPS installer and power confirmation pages use the same header height after the installer is updated using its guide.

### Live host resources

The Overview page opens with animated cards for **CPU**, **Memory**, **Storage**, **GPU** (shown only when a GPU is detected) and **Network**. They refresh every 3 seconds while the tab is visible (polling pauses in background tabs). Ring gauges and storage bars glide to each new value, numbers count up or down, and the CPU, memory, GPU and network cards draw a sparkline of the last 40 samples (about two minutes). Hover over a value for details such as the 5/15-minute load, maximum GPU clock, total VRAM or GPU power. A card turns amber at 70% and red at 90%. Network shows download (blue) and upload (violet) per second plus totals since boot. Uptime appears under the cards. Animations are switched off when the operating system requests reduced motion.

How the numbers are measured (server side, `homepage/homepage/metrics.py`, using the existing `psutil` dependency):

| Card | Source | Notes |
| --- | --- | --- |
| CPU | `psutil.cpu_percent()` since the previous request, core count, load average, temperature from `coretemp`/`k10temp` | The first reading after a homepage restart may show 0%. Temperature appears only when the kernel exposes a CPU sensor. |
| Memory | `total - available` from `psutil.virtual_memory()` | On this diskless host the RAM figure includes the RAM-backed root filesystem and Docker data. |
| Storage | Real mounted filesystems (for example `/media/usb` and a mounted SSD), largest six | RAM filesystems (`tmpfs`, `overlay`, `squashfs` and so on) are excluded, so the RAM root does not appear here. Mounts the unprivileged homepage cannot read are skipped. With no extra disks mounted, only the boot USB is shown. |
| GPU | Intel/AMD: world-readable files under `/sys/class/drm/card*`. NVIDIA: `nvidia-smi`, if installed in `/usr/bin` | **AMD** (`amdgpu`): busy %, clock, VRAM, temperature, power. **Intel** (`i915`): busy % estimated from RC6 sleep residency, plus clock; integrated GPUs have no dedicated VRAM, so that row is hidden. **NVIDIA**: busy %, VRAM, temperature, power, clock (the proprietary driver is rarely available on Alpine). The first GPU fills the ring; further GPUs appear as bars below it. If the driver exposes no busy figure, the ring shows clock speed as a share of the maximum. |
| Network | Byte counters of physical interfaces, rate from the change between requests | Loopback and virtual `veth*`, `docker*`, `br-*`, `tun*`, `tap*`, `wg*` interfaces are excluded to avoid double counting container traffic. |

The Overview is arranged from top to bottom: **Host resources**, then **Apps** across the full content width, then **Virtual machines** (left) and **Containers** (right) in equal-width panels. On narrow screens the workload panels stack vertically; if only one panel is visible it spans the full width. The Containers panel lists running containers first with state or health, image, CPU, memory, uptime, Compose project and clickable published ports; stopped containers are folded under *Show N stopped*. Container details come from the trusted launcher (`backend/launcher/metadata.py`, as root) via `/run/valkyrie-home/docker.json`; the homepage itself never touches the Docker socket. Servers installed before this feature show a hint until you run the installer and answer `y` to **homepage: Update its files**. The **Apps** section above the workload panels is built automatically from what runs on the server: one card per container that publishes a web port (all its ports grouped on one card), per VM port forward, and per other web listener. Nothing is hardcoded. See [section 4](#4-customize-app-cards) to rename cards or change logos.

When the [VM manager](../alpine/vm/README.md) is installed, the Overview also lists every virtual machine (state, CPU, memory, forwarded ports, uptime) in its Virtual machines panel below Apps, and the sidebar gains **Virtual machines**. The homepage only reads the manager's public summary file `/run/valkyrie-vms/status.json`; it cannot control VMs.

The metrics are added as a `system` object to the existing `/api/services/` response, so the HTTPS portal allowlist and the trusted installer need **no** update; the change arrives through the normal homepage CI/CD release. Only aggregate numbers and mount paths are returned—no process names, IP addresses or device serials. To check on the server:

```sh
wget -qO- http://127.0.0.1/api/services/ | grep -o '"system".*'
```

Expected: JSON containing `cpu`, `memory`, `storage`, `network` and `uptime`. A section that cannot be read is returned as `null` and its card is dimmed instead of breaking the page.

### Collapsible navigation

1. Open [https://valkyrie.local/](https://valkyrie.local/) after setting up the [secure dashboard gateway](../alpine/installer/README.md#13-secure-integrated-dashboard). The old HTTP address redirects to the login-protected HTTPS console.
2. Click the double-left chevron at the top of the sidebar to switch to a compact 48 CSS-pixel icon-only rail. The desktop dashboard uses the freed width automatically.
3. Hover over an icon for its label, or use Tab and Enter to navigate in sidebar order: **Overview**, **Files**, **Docker install**, **Virtual machines**, **Deployment logs**. All views work in either state; the active view stays highlighted. The Files view embeds the desktop-style file manager edge to edge beneath the host toolbar, with Places, three file views, an address bar and an information pane. No outer dashboard padding or duplicate page heading is used; the standalone file manager link is the external-arrow icon in the host toolbar while viewing Files. The workspace shrinks above the optional terminal dock. After the one-time [file service migration](../alpine/files/README.md#install-or-update), changes to `homepage/files-ui.html` deploy with the ordinary Homepage workflow. The installed login shell and filesystem backend remain trusted manual components. See [future frontend deployments](../alpine/files/README.md#deploy-future-frontend-changes-no-installer). Docker install uses the classic Docker whale mark from [Simple Icons](https://github.com/simple-icons/simple-icons/blob/15.0.0/icons/docker.svg), bundled locally (no remote image request) and colored to match the other navigation icons, including the active state. Docker is a trademark of Docker, Inc.
4. Click the double-right chevron to expand the sidebar again. The same state applies to the overview and deployment views and is saved locally in the current browser. On narrow screens, the navigation remains horizontal and the toggle switches between labels and icons.
5. After a new GitHub release publishes, allow approximately two minutes for the server to poll, then refresh the browser. Regular homepage-only updates require no installer rerun or server reboot; enabling the integrated HTTPS administration views requires the one-time trusted installer update. Clearing the site's local browser storage resets the preference to expanded. If the browser blocks local storage, the toggle still works for the current page but cannot remember the preference across reloads.

### Integrated Docker install and terminal

After the [one-time secure dashboard installation](../alpine/installer/README.md#13-secure-integrated-dashboard), open https://valkyrie.local/ and sign in as bubun with your Alpine password. The user icon beside power-off opens the account menu; **Sign out** revokes the current login and terminal connections. A verified login remains valid after refresh or browser restart, for up to 24 hours (eight hours idle). The host or gateway restart requires a new login because sessions are RAM-only.

Choose Docker install in the sidebar to load the existing installer at the separate valkyrie.local:9444 origin. Compose installation and power actions still require a fresh password. Click the terminal icon to open the docked terminal with your existing console login; no SSH password replay or saved login key. Minimize keeps the connection; maximize expands the panel; close disconnects the client without ending the named tmux session. Reopen to reconnect. See [tmux session usage](../alpine/installer/README.md#reconnectable-shell-sessions-with-tmux). A host reboot ends the RAM-backed session.

The nginx gateway redirects HTTP to HTTPS, and Django listens only on loopback. The trusted portal verifies PAM and requires both a path-scoped HttpOnly cookie and an origin-scoped companion credential for private requests. The terminal exchanges a one-use ticket for its own origin-scoped proof. Browser credentials are never forwarded to Django or ttyd. All existing addresses still use valkyrie.local and all three administration ports reuse the existing installer TLS certificate. Verify its fingerprint before entering a password; see the [verification checklist](../alpine/installer/README.md#132-verify-the-https-entry-point). Browser preferences are per origin, so the first console visit may start with an expanded sidebar.

## 1. Prepare the private GitHub repository

On your desktop/laptop, follow [the checkout and file transfer instructions](02-docker-portainer.md#2-obtain-the-reviewed-installation-files) if you have not done so.

This guide uses the existing private repository `spandanhldr/valkyrie-homelab` on branch `master`. To run your own server, create your own private copy as described in [alpine/README.md · Step 1](../alpine/README.md#step-1--make-your-own-private-copy-of-this-repository). The [installer](../alpine/README.md) asks for that repository and writes it into the server's launcher; the dashboard's GitHub links follow the repository recorded by the CI workflow in each release (`release.json`), so no source file needs editing. If you install by hand instead, replace `spandanhldr/valkyrie-homelab` in your server's copy of `backend/launcher/host.py` and `alpine/setup.sh`. Do not copy any secret from the server into the repository.

Open [repository settings](https://github.com/spandanhldr/valkyrie-homelab/settings/actions) and ensure GitHub Actions is enabled and repository policy permits the publish job's contents-write permission. The workflow itself grants only necessary permissions.

In the GitHub [Actions tab](https://github.com/spandanhldr/valkyrie-homelab/actions/workflows/homepage.yml), select the Homepage workflow, choose **Run workflow** on master if no successful run exists, and wait for both test and publish steps to pass. Confirm that the branch `deploy/homepage` exists. Never manually edit the publication branch.

## 2. Install the trusted local launcher

> The [installer](../alpine/README.md)'s `homepage` component runs these steps, including the deploy-key pause. The manual procedure follows.

In the Alpine SSH session, with the reviewed source folders copied in the [guided installer layout](../alpine/README.md#step-2--copy-the-installation-source-to-the-server):

```sh
doas sh /tmp/valkyrie-source/alpine/setup.sh
```

This first invocation installs dependencies, creates the unprivileged `valhome` service account, and generates an SSH deploy key. It prints only the public key. No private key should be uploaded to GitHub.

On the desktop/laptop, open [Deploy keys](https://github.com/spandanhldr/valkyrie-homelab/settings/keys), select **Add deploy key**, name it `valkyrie-readonly`, and paste the public line printed by the installer. Leave **Allow write access** unchecked.

The server only needs outbound SSH access to GitHub. No GitHub runner or inbound port forwarding is required. The launcher pins GitHub's ED25519 host key, which can be checked against [GitHub's official SSH fingerprints](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/githubs-ssh-key-fingerprints).

Do not reboot between the first and second setup commands. Return to the Alpine SSH session:

```sh
doas sh /tmp/valkyrie-source/alpine/setup.sh enable
doas tail -f /var/log/valkyrie-home.log
```

Wait for `Healthy homepage` and `Saved on USB`. Press Ctrl+C to exit the log viewer; the service remains running.

Verify:

```sh
doas rc-service valkyrie-home status
wget -qO- http://127.0.0.1/api/services/
ls -lh /media/usb/valkyrie-home/
```

The API should return JSON with discovered/configured services, a scan time and a `system` object with live CPU, memory, storage and network figures. Use IPv4 loopback for local checks because the homepage listener binds IPv4. Open [http://valkyrie.local/](http://valkyrie.local/) from your client. If the app is unavailable, see [troubleshooting](05-operations.md#homepage-does-not-start).

The homepage can run without Docker. Docker name metadata will simply be unavailable.

## 3. Enable readable deployment history

The dashboard reads allowlisted events from the launcher log and metadata from the USB release archives. On Alpine, OpenRC may make the log root-readable only. The sidebar then shows "Launcher log unavailable. Showing USB records only."

On Valkyrie, grant the service account read access to this specific file:

```sh
doas apk add acl
doas setfacl -m u:valhome:r-- /var/log/valkyrie-home.log
doas -u valhome head -n 2 /var/log/valkyrie-home.log
```

To keep this after reboot, add the following hook to the installed service **once**. Check the file first with `doas cat /etc/init.d/valkyrie-home`. If it already has a start_post function, merge the command inside that function rather than adding another.

```sh
doas tee -a /etc/init.d/valkyrie-home >/dev/null <<'SERVICE'

start_post() {
    setfacl -m u:valhome:r-- /var/log/valkyrie-home.log
}
SERVICE
doas lbu include /etc/init.d/valkyrie-home
doas apk cache sync
doas lbu commit
doas rc-service valkyrie-home restart
doas -u valhome head -n 2 /var/log/valkyrie-home.log
```

The service file is now customized. The fresh-install script deliberately refuses to overwrite modified service files on an existing host. Preserve this hook during any manual host updates.

Open [Deployment logs](http://valkyrie.local/#deployments). The current release may show a USB save time and GitHub actor. Older logs may lack timestamps or actor metadata. The full raw log is not exposed by the web API, and RAM-backed launcher logs do not persist across reboot; the last two USB archives provide limited durable history.

## 4. Customize app cards

Apps are detected, not configured: start a container that publishes a web port and its card appears within about 30 seconds, with the Compose project as its category and a logo matched from the image name (for example `lscr.io/linuxserver/jellyfin` gets the Jellyfin logo), like CasaOS. Logos come from the open-source [dashboard-icons](https://github.com/homarr-labs/dashboard-icons) collection (Apache-2.0). The **server** downloads them from `cdn.jsdelivr.net` and caches them in RAM; your browser never contacts the CDN. Without internet access, cards show initials.

The compact Apps section shows cards without an explanatory footer. Docker availability is still reported by the services API, and the Containers panel provides container status.

On the signed-in HTTPS dashboard, hover a card (on a phone, tap the ✎ button) to edit:

| Setting | What it does |
| --- | --- |
| Name, Category | Text shown on the card. Leave the name empty to use the detected one. |
| Logo | **Automatic** (matched from the image), **Icon library** (search 2,000+ logos), **Upload** (PNG, JPEG, WebP or SVG up to 200 KB) or **Initials**. |
| Port, Protocol, Path | Which of the container's ports the card opens, HTTP or HTTPS, and a path such as `/web` or `/admin`. |
| Hide this app | Removes the card from the overview. Choose **Hidden** in the filter to find it and unhide it. |

**Reset to detected** removes all your changes for that card. Edits are stored in `/run/valkyrie-home/state/apps.json`; the trusted launcher copies the file to `/media/usb/valkyrie-home/apps.json` within about 10 seconds, so they survive reboots and homepage updates. Cards are keyed by container name (`c:jellyfin`), VM name or port, so recreating a container with the same name keeps its customization.

Security: saving goes through the HTTPS login gateway (session cookie, per-tab proof, same-origin check). The gateway then adds a random token that the root launcher generates at every homepage start and stores in `/run/valkyrie-home/edit-token` (root-only). The homepage accepts edits only with that token, so a program on the LAN or a container cannot change cards. Without the secure console (LAN monitoring mode), cards cannot be edited. Uploaded images are checked for type and size and are shown only as `<img>` data URLs, which cannot run scripts.

Servers installed before this feature: rerun `alpine/install.sh`, select `homepage`, and answer `y` to *Update its files*. This refreshes the launcher (edit token, USB persistence) and, if needed, the secure console (edit route). Services restart for a few seconds, so use SSH, not the browser terminal.

### Other settings in config.json

[homepage/config.json](../homepage/config.json) still holds the title, scan interval, LAN IP selection and `exclude_ports`. Keep `dashboard_port` at 80. To never show a port, add it to `exclude_ports`; to hide a card while keeping it discoverable, use **Hide this app** instead. The `links` list is empty by default. You can still add a fixed link there (`{"name": "Router", "port": 8081, "scheme": "http", "category": "Network"}`) for a service that does not answer discovery probes.

A server-specific override is supported. It replaces the complete Git-managed JSON file, and is useful for settings that should remain unique to this server:

```sh
doas cp /run/valkyrie-home/app/config.json /etc/valkyrie-host/local.json
doas vi /etc/valkyrie-host/local.json
doas lbu include /etc/valkyrie-host/local.json
doas lbu commit
doas rc-service valkyrie-home restart
```

Only copy the file on the first creation of an override. The scan reloads valid changes to that file after startup. Invalid JSON keeps the prior valid settings and reports an error. To return to Git management, back up and remove the override, remove its lbu inclusion, commit and restart the service.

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

The installed Alpine launcher polls approximately every 120 seconds, starts the new homepage, checks HTTP endpoints and saves the release to USB if healthy. A bad release is rejected and the previous cached version is tried. Only the server log and deployment page confirm activation on Valkyrie. A green GitHub run confirms publication.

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
| `alpine/` | Trusted host code. Requires manual review and local installation |
| `README.md`, `docs/` | Documentation only; no restart or deployment required |
| `projects/` | Independent project workflows when implemented |

The local privileged host launcher is intentionally not replaced by published homepage code. Do not change the workflow to execute unreviewed root-level infrastructure from the deployment branch.

Continue to [04 · Docker installer](04-docker-installer.md).


### Optional backend migration

The dashboard can consume the private FastAPI/Go services through its existing session gateway. The Homepage workflow publishes only UI changes; see the [Backend API and System Agent installation guide](../alpine/services/README.md) to update trusted services manually. Legacy dashboard metrics and inventory continue to work if the optional API is not installed.

