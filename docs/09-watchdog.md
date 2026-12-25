# 09 · Watchdog: monitors, alerts and automatic recovery

[Home](../README.md) · [Previous: File sharing](08-file-sharing.md)

The Watchdog page at `https://valkyrie.local/#watchdog` watches things on your network and on Valkyrie itself. When something goes down or comes back it can tell you (dashboard bell, phone push, Discord…), restart what is broken, and keep apps that depend on it stopped until it is back. Checks run in the local system agent, keep running when no browser is open, and survive reboots. A week of history is kept.

## Install or update

On **Valkyrie, over SSH**, run the installer:

```sh
wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
```

Tick **core** and **homepage**. Core installs `cifs-utils` and `samba-client` (SMB checks) and `smartmontools` (disk health). Verify on Valkyrie:

```sh
doas rc-service valkyrie-agent status
command -v smbclient mount.cifs smartctl
```

Expected: the service is started and all three commands are found. In your browser open **Watchdog** in the sidebar. Watchdog rules made by an earlier version are converted automatically on the first start and behave as before (see [Upgrading from the first Watchdog](#upgrading-from-the-first-watchdog)).

## The page

- **Summary tiles** count all monitors and those down, up and paused. Click a tile to show only those.
- **Search** and the **check type** filter narrow the list. Monitors with a **group** (for example *Media* or *Network*) are listed under it.
- Each row shows the state dot, what is checked, the latest result, the last 24 hours as 48 half-hour bars (green: all checks passed, amber: some failed, red: all failed, dark: no checks), the 24-hour uptime and the average response time. Tags show what it acts on (`keeps 2 stopped`, `restarts 1`, `→ ntfy`, `mounted`).
- **Click a row** for details: a 24-hour or 7-day chart of uptime and response time, the number of checks and outages, and the monitor's events. **Pause**, **Resume**, **Duplicate**, **Delete** and **Unmount** (paused SMB monitors) are there.
- **Recent activity** lists the latest events of all monitors: down, up, paused, actions taken and errors.

The page refreshes every five seconds. Saving, pausing, resuming, deleting, unmounting and **Test** need your Valkyrie administrator password; **Check now** does not.

## Create a monitor

Select **+ New monitor** and choose what to check:

| Group | Check | Up when | Notes |
| --- | --- | --- | --- |
| Network | **Website / HTTP** | The address answers with an accepted status code (default `200-399`), in time, and (optionally) the page contains your text | GET or HEAD; redirects are followed only if ticked; certificates are verified unless **Accept any certificate** is ticked (self-signed devices) |
| Network | **TCP port** | A connection to host:port opens | SSH, databases, SMB (445), game servers |
| Network | **Ping** | The device answers one ping | Windows blocks ping by default: use TCP 445 or 3389 for Windows PCs |
| Network | **DNS** | The name resolves (A, AAAA or either), optionally to an address you enter, optionally asking a specific DNS server | Check your Pi-hole/AdGuard by entering its IP as the server |
| Valkyrie | **Container** | The Docker container is running; optionally its Docker health check also passes | |
| Valkyrie | **Virtual machine** | The VM is running | |
| Valkyrie | **Service** | `rc-service <name> status` reports started | |
| Storage | **Free space** | A folder's file system has at least the % or GB you enter free | Watch `/media/usb` (the boot stick) and your Docker/VM disks |
| Storage | **Disk health** | `smartctl -H` reports the disk's SMART self-assessment as passed | USB adapters without SMART pass-through report an error |
| Storage | **Mount point** | Something is mounted at the folder and it is readable | |
| Storage | **Windows / SMB share** | Port 445 answers and an authenticated SMB3 listing of the share works | Can also **mount** the share at `/mnt/valkyrie-network/<ID>` for containers and VMs |
| Custom | **Command** | Your shell command exits with 0 | Runs with `/bin/sh` as the administrator account, **never root**, in its own process group, killed at the time limit. The last line of output is shown |

Then:

1. Use **Test this check** (enter the administrator password at the bottom first). It runs once without saving; an SMB share is only listed, never mounted. A blank SMB password while editing uses the saved one.
2. Give it a **name**. The **ID** is filled in from the name (lower-case letters, digits, `-` and `_`) and cannot change later. A **group** is optional.
3. **Timing**: check every 10–3600 seconds (default 60); give up a check after 1–60 seconds (must be shorter than the interval); **down after** 1–20 failures in a row (default 2, so one lost packet raises no alarm); **up after** 1–20 successes in a row (default 1).
4. **When it goes down or comes back** — choose any combination:
   - **Dashboard notifications (bell)**, on by default.
   - **Also send to**: [ntfy](https://ntfy.sh) (phone push: subscribe to the same topic in the ntfy app), Discord (channel settings → Integrations → Webhooks → copy the URL), Gotify (`https://gotify.example/message?token=…`) or any other service as a JSON `POST` with `title`, `message`, `down`, `server` and `time`. **Send test** sends a test message. The address is a secret (it contains the token): it is never shown again; leave it blank when editing to keep it.
   - **Restart when it goes down**: containers, Docker projects, VMs or services (not `valkyrie-agent`). They are restarted when the monitor goes down and again every few minutes (at least a minute, and at least *interval × down after*) while it stays down, up to **at most restarts per hour** (1–20, default 3). After that you get one *restarts did not help* notification and no more restarts until the hour has passed.
   - **Keep stopped while it is down** (guard): saved Docker projects (not RAM-only ones), containers or VMs that need the checked thing. They are stopped while it is down or the monitor is paused, and started once it is up. Docker's own restart policy is turned off for them, and only the Watchdog starts them — also after a reboot and when you press Start on the Containers or VMs page (that is refused while the monitor is down). Several monitors can guard the same app: it starts only when all are up. Never guard the thing the monitor itself checks (it could never come up).
5. Enter your administrator password and **Save monitor**.

Up to 64 monitors and 10 restart/guard targets each are allowed. Every monitor is checked on its own: a slow or hanging check never delays the others, and editing does not wait for checks.

## Example: Jellyfin with its media on a Windows VM

1. On the Windows VM, share the media folder (for example `Media`) with a dedicated password-protected user that has read-only share and NTFS permissions. Give the VM a fixed address and turn on its **Autostart** in Valkyrie. Never open SMB to the internet.
2. In Watchdog choose **Windows / SMB share**: server `192.168.1.50` (**example: use your VM's address or host name; IPv6 addresses are not supported for SMB**), share `Media`, the Windows user and password. Tick **Mount it on Valkyrie**, keep user/group ID 1000 (match your container) and **Read-only**. Name it `Windows media` (ID `windows-media`). **Test**, then save.
3. Wait until it is **Up** and the detail view shows *Share mounted at `/mnt/valkyrie-network/windows-media`*. Over SSH on Valkyrie:

   ```sh
   doas grep ' /mnt/valkyrie-network/windows-media ' /proc/mounts
   doas ls /mnt/valkyrie-network/windows-media
   ```

   Expected: a `cifs` line and your media files. Do not deploy against an empty folder.
4. Deploy Jellyfin to a persistent disk with the Docker installer: host folder `/mnt/valkyrie-network/windows-media` → container `/media`, read-only. Keep `/config` on the SSD and `/dev/dri:/dev/dri` for AMD VA-API.
5. Edit the monitor and under **Keep stopped while it is down** add the Jellyfin project. Save.
6. Test with a non-critical library: shut the Windows VM down. After one or two checks the monitor is **Down** and Jellyfin is stopped. Start Windows: once the share answers, the Watchdog starts Jellyfin again.

More ideas: a **Free space** monitor for `/media/usb` at 15 %; **Disk health** for each data disk; **Website** monitors for your apps with **Restart** of their container; a **Ping** of your router; a **Container** monitor with *health check must pass* that restarts it.

## Pause, unmount, delete

- **Pause** stops checks and actions; guarded apps are stopped and stay stopped. A mounted share stays mounted. **Resume** starts checking again.
- **Unmount** (SMB, only when paused): stop the containers and VMs using the share first. An unmount is never forced and no files are deleted.
- **Delete** also deletes the monitor's history. Apps it guarded go back to starting normally; start them yourself if needed. A monitor whose share is still mounted must be paused and unmounted first.
- To change an SMB monitor's server, share, user, password, IDs or read-only setting while it is mounted: pause, unmount, edit, resume.

## Storage, persistence and security

- Monitors are stored in the root-only `/etc/valkyrie-agent/watchdog.json` (mode 0600) and saved to the boot USB with `lbu commit`. This file holds SMB passwords and webhook addresses: they are never returned by the API or shown on the page, and are not in the Git repository. Protect the boot USB and its backups like other credentials.
- History (5-minute summaries for 7 days, and the latest 1000 events) is kept in RAM at `/var/lib/valkyrie-agent/watchdog-history.json.gz` (saved every minute) and on the boot USB at `/media/usb/valkyrie-agent/watchdog-history.json.gz` (every 30 minutes and when the agent stops), so it survives reboots. After a power cut up to 30 minutes of history can be missing.
- After a reboot nothing guarded is started until a fresh check passes. VM autostart waits until the Watchdog has loaded.
- During a disk move (Disks → Move to another disk…) the Watchdog does not stop or restart anything; it waits for the move to finish.
- Custom commands run as the administrator account with that account's groups only, never as root. Anyone with the administrator password can already run commands as that account in the terminal.

## Upgrading from the first Watchdog

Rules from the first Watchdog (SMB, TCP, HTTP, mount) are converted on the first start of the new agent: the same check and interval, **down after 1** and **up after 1** failures (as before), the bell on, HTTP accepting `200-299` only, SMB still mounted, and the guarded project kept as a guard. Nothing needs to be done. The agent log shows `watchdog: N rule(s) converted to monitors`. Update **core and homepage together**: the old page cannot read the new format.

## What is tested

- Unit tests (`go test ./internal/watchdog`, also run by the installer on your server): down/up thresholds, guards (two monitors guarding one app, pause, disk move, reboot), restart limits and the single give-up notification, validation of every check type, secrets never returned and kept when left blank, conversion of old rules, HTTP/TCP/DNS/container/free-space/mount checks, custom commands running as an unprivileged account and being killed at the time limit, webhook formats for ntfy/Discord/Gotify/JSON, 7-day history and its files, slow checks blocking nothing, and **Test** never mounting.
- The [Alpine workflow](../.github/workflows/alpine.yml) on a real diskless Alpine server after a reboot: an SMB monitor (the server's own Samba share) guarding a Compose project — mount, files readable, password never returned, Docker restart policy off, project stopped and manual start refused when Samba stops, a *CI share is DOWN* notification, project started again when Samba returns, history with the outage, then pause, unmount and delete with their safeguards. It also tests a wrong share password, a custom command running as the administrator and not root, and a free-space check of the boot USB.
- The page is tested in Chromium with fixture data, and was checked against the agent in a local test stack (all twelve check types, guard and restart actions, pause, resume, delete). Still check on your own server: a Windows VM as the SMB server, SMART on your disks and your webhook service.

## Troubleshooting

On Valkyrie over SSH:

```sh
doas tail -n 80 /var/log/valkyrie-agent.log
doas docker compose ls -a
doas lbu status
```

| Problem | Fix |
| --- | --- |
| *Install the latest Valkyrie core update* on the page | Run the installer with **core** and **homepage** ticked |
| Saving reports that `lbu commit` failed | Fix the boot USB, then run `doas lbu commit`. Do not reboot with unsaved monitors |
| A guarded app does not start | Open its monitor: it starts only when every monitor guarding it is up and not paused |
| Pressing Start on a container or VM is refused | It is guarded and its monitor is down or paused: fix the dependency or remove the guard |
| Ping to a Windows PC fails | Windows blocks ping by default; use a TCP check on port 445 or 3389 |
| Disk health reports an error | Check `doas smartctl -H /dev/<disk>`; many USB enclosures do not pass SMART through |
| Webhook test fails | The message shows the service's answer; check the address and token |
| A command check fails but works in the terminal | It runs as the administrator account with a minimal `PATH`; use full paths and no `doas` |
