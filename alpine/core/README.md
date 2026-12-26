# Core: system agent and Backend API

[Home](../../README.md) · [Installer](../README.md) · [Console](../console/README.md) · [Backend source](../../backend/README.md) · [Agent source](../../system-agent/README.md)

The **core** component installs the two services that do the work behind the dashboard:

| Layer | Runs as | Listens on | Does |
| --- | --- | --- | --- |
| Django frontend ([homepage/](../../homepage/)) | `valhome` | `127.0.0.1:80` | Dashboard pages and static files only |
| Backend API ([backend/valkyrie_api/](../../backend/valkyrie_api/)) | `valapi` | `/run/valkyrie-api/api.sock` (0600) | Resource metrics, app discovery and cards, and every API request from the browser |
| System agent ([system-agent/](../../system-agent/)) | root | `/run/valkyrie-agent/agent.sock` (0660 root:valapi) | Only explicitly permitted operations: PAM password check, Docker inventory and container management, disk management, Compose installs, files (as admin), terminal (as admin), VMs through libvirt (QEMU as `qemu`), reboot/power-off, the homepage launcher |
| Alpine Linux | | | Docker, hardware, OS |

The browser reaches the API only through the [console](../console/README.md) gateway. The agent accepts a request only from the API's user (checked with `SO_PEERCRED`) and only on its fixed routes; anything else is refused. Reboot, power-off and Docker installs carry the password, which the agent checks itself.

The agent also runs the homepage: the installer's `homepage` component leaves a release packed from your source copy on the boot USB, and the agent starts Django as `valhome`, health-checks it and keeps the previous release if a new one fails. Nothing is downloaded. It keeps the last two releases on the boot USB (`/media/usb/valkyrie-home/`), so the dashboard comes back after a reboot even without Internet.

## Install or update

Choose **core** in the [installer](../README.md), over SSH:

```sh
doas sh /tmp/valkyrie-source/alpine/install.sh
```

It needs `base` and `docker`, and the sibling folders `backend/` and `system-agent/` from the same revision as `alpine/`. [setup.sh](setup.sh):

1. Installs from the stable Alpine repositories (never pip): `python3 py3-fastapi uvicorn py3-psutil py3-aiohttp py3-websockets linux-pam tmux git openssh-client-default iproute2 cifs-utils samba-client wget iw`, and the disk tools for the [Disks page](../../docs/06-disk-management.md): `blkid sfdisk wipefs partx util-linux-misc e2fsprogs e2fsprogs-extra xfsprogs xfsprogs-extra btrfs-progs dosfstools exfatprogs ntfs-3g-progs smartmontools`.
2. Keeps Wi-Fi awake: installs [wifi-awake.start](wifi-awake.start) as `/etc/local.d/valkyrie-wifi-awake.start`, enables the OpenRC `local` service and runs it, so power saving is off on every wireless interface now and at every boot (wired interfaces are not touched). GNU `wget` replaces BusyBox's: see [Downloads fail the first time](#downloads-fail-the-first-time).
3. Creates the system accounts `valapi` (only in its own group, never in `docker`) and `valhome`.
4. Installs the PAM helper `/etc/valkyrie-install/auth.py` and `/etc/pam.d/valkyrie-install`, and removes the obsolete saved IP file. The agent detects the active LAN IPv4/subnet directly rather than storing a lease. VM NAT forwards and managed Samba ACLs follow changes at runtime.
5. Builds the agent from the copied source with Go (installed temporarily, removed afterwards), without downloads, after running its tests.
6. Stops the services it replaces (see below), installs `/etc/valkyrie-agent/agent` and the API in `/etc/valkyrie-api/`, and starts `valkyrie-agent` and `valkyrie-api`.
7. Checks that the API answers and the agent is reachable. **If not, it restarts the old services and saves nothing.**
8. Saves to the boot USB and checks the boot archive.

Run it again after copying a newer source to update both services. Running VMs are shut down cleanly when the agent restarts (it gives them up to 60 seconds).

For the Watchdog (monitors, alerts, restarts, guarded apps and managed SMB mounts), update both Core and Homepage. See the [Watchdog guide](../../docs/09-watchdog.md) for configuration, persistence, and troubleshooting.

### Moving from the old services

Servers installed before this layout ran separate services. The core step replaces them:

| Old service | Port | Now |
| --- | --- | --- |
| `valkyrie-home` (`host.py`) | 80 | Homepage launcher inside the agent |
| `valkyrie-install` (`server.py`) | 9444 | Docker install and power through the API and agent |
| `valkyrie-terminal` (ttyd) | 9445 | Terminal through the API and agent |
| `valkyrie-vm` (`vmd.py`) | 9446 | VMs through the API and agent |
| `valkyrie-files` (`fmd.py`) | 9447 | Files through the API and agent |

Your data stays where it is and is used as before: VM disks and ISOs (`/mnt/ssd/valkyrie-vms`, `/run/valkyrie-vms`), Compose projects (`/media/usb/valkyrie-stacks`, `/mnt/ssd/valkyrie-stacks`), homepage releases (`/media/usb/valkyrie-home`), app card edits (moved from `/media/usb/valkyrie-home` to `/media/usb/valkyrie-api` on first save) and the certificate. The GitHub deploy key of older versions is removed by the homepage component. A `local.json` override in `/etc/valkyrie-host/` is copied to `/etc/valkyrie-api/local.json`. The installer updates the **console** in the same run, because the old sign-in page cannot talk to the new core.

## Verify

```sh
doas rc-service valkyrie-agent status
doas rc-service valkyrie-api status
doas ls -l /run/valkyrie-agent/agent.sock /run/valkyrie-api/api.sock
doas netstat -lntp | grep -E ':(80|944[4-7]) '
doas tail -n 5 /var/log/valkyrie-home.log
```

Expected: both services *started*; `agent.sock` is `srw-rw---- root valapi`, `api.sock` is `srw------- valapi valapi`; Django (python3) on `127.0.0.1:80` only and nothing on 9444–9447; the homepage log ends with `Healthy homepage <commit>`.

Ask the API for its health over its socket:

```sh
doas -u valapi python3 -c "import http.client,socket
class C(http.client.HTTPConnection):
    def connect(self):
        self.sock=socket.socket(socket.AF_UNIX); self.sock.connect('/run/valkyrie-api/api.sock')
c=C('localhost'); c.request('GET','/v1/health'); print(c.getresponse().read())"
```

Expected: `b'{"version":2,"ok":true,"agent":true}'`. Then sign in at `https://valkyrie.local/` and check Overview, Files, Docker install, Containers, Virtual machines, Disks and the terminal.

Finally reboot once and repeat the checks: `doas reboot`.

## Troubleshooting

| Problem | Check |
| --- | --- |
| `apk` cannot find a package | `cat /etc/apk/repositories`: the stable `main` and `community` lines for your Alpine version must be enabled (never `edge`). Then `doas apk update`. The package is `uvicorn`, not `py3-uvicorn`. |
| Go build or tests fail | The three folders must come from the same revision. Read the error; nothing on the server was changed yet. |
| *did not become healthy* | `doas tail -n 50 /var/log/valkyrie-agent.log /var/log/valkyrie-api.log`. The old services were restarted and nothing was saved. |
| Every sign-in is refused | The agent checks the password: `doas rc-service valkyrie-agent status`; `ls -l /etc/valkyrie-install/auth.py /etc/pam.d/valkyrie-install` |
| Homepage missing after sign-in | `doas tail -n 20 /var/log/valkyrie-home.log`. *Rejecting release*: the newest release failed its health check and the previous one runs; fix `homepage/` and run the installer again. No `current.zip` in `/media/usb/valkyrie-home/`: install the homepage component. |
| `wget: can't connect to remote host` the first time, works the second time | See [Downloads fail the first time](#downloads-fail-the-first-time). |
| Docker cards empty | `doas rc-service docker status`; the agent reads `/var/run/docker.sock` every 10 seconds. |

### Downloads fail the first time

Run on **Valkyrie over SSH**. Symptom: `wget -qO- https://raw.githubusercontent.com/…/get.sh | doas sh` (or another download) says `can't connect to remote host`, and the same command works right after. Two causes, both handled by Core:

- **Wi-Fi power saving.** The radio dozes between packets, so the first connection after a quiet moment fails. Core turns it off at every boot. Check (replace `wlan0` with your interface from `ip link`):

  ```sh
  iw dev wlan0 get power_save
  ```

  Expected: `Power save: off`. If it says `on`, run `doas sh /etc/local.d/valkyrie-wifi-awake.start` and `doas rc-update add local default`.
- **BusyBox `wget` tries only one address.** GitHub's servers have IPv6 and IPv4 addresses; when the IPv6 one does not answer (a router or provider with patchy IPv6), BusyBox gives up instead of trying IPv4. Core installs GNU `wget`, which tries each address and retries short failures. Check:

  ```sh
  wget --version | head -n 1
  ```

  Expected: `GNU Wget …`. The error shows which address failed: one with `:` in brackets, like `(2606:50c0:8000::154)`, is IPv6.

`get.sh` itself also retries its own download up to four times, and does nothing if it arrived incomplete. On a fresh Alpine without Core yet, simply run the command again.

Restart order if needed: `doas rc-service valkyrie-agent restart && doas rc-service valkyrie-api restart` (restarting the agent stops running VMs cleanly and restarts Django).

## Files on the server

| Path | Purpose | On the boot USB |
| --- | --- | --- |
| `/etc/valkyrie-agent/agent` | Agent program (folder 0755: the file manager runs it as the admin user) | Yes |
| `/etc/valkyrie-api/backend.py`, `valkyrie_api/`, `local.json` (optional) | Backend API | Yes |
| `/etc/init.d/valkyrie-agent`, `/etc/init.d/valkyrie-api` | Services ([agent.openrc](agent.openrc), [api.openrc](api.openrc)) | Yes |
| `/etc/valkyrie-install/auth.py`, `ip`, `/etc/pam.d/valkyrie-install` | Password check and LAN address | Yes |
| `/var/lib/valkyrie-api/` | API state (app cards, discovery); saved to `/media/usb/valkyrie-api/` every 10 s | USB copy |
| `/run/valkyrie-home/` | Running homepage release | No (RAM) |
| `/var/log/valkyrie-agent.log`, `valkyrie-api.log`, `valkyrie-home.log` | Logs | No (RAM) |

## For developers

The installer never builds or runs anything from the homepage release branch: the agent and API come only from the folders you copy and install over SSH. [source-layout.sh](source-layout.sh) checks and stages the source files (no caches, tests or credentials); [test-source-layout.sh](test-source-layout.sh) tests it. Application tests live in [backend/](../../backend/README.md) and [system-agent/](../../system-agent/README.md).
