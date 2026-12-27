# 11 · Watchdog

[Home](../README.md) · [All guides](README.md) · [← File sharing (SMB)](10-file-sharing.md) · [Operations, troubleshooting and recovery →](12-operations.md)

The Watchdog page at `https://valkyrie.local/#watchdog` watches things on your network and on Valkyrie itself. Each monitor is a small no-code **workflow**: a check, then the steps you connect to **On failure** (it went down) and **On success** (it came back) — notifications, phone pushes, chat messages, emails, HTTP calls, commands, starting, stopping or restarting apps, keeping dependent apps stopped, waits, conditions, limits and repeats. Checks and workflows run in the local system agent, keep running when no browser is open, and survive reboots. A week of history is kept.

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

Expected: the service is started and all three commands are found. In your browser open **Watchdog** in the sidebar. Watchdog rules made by an earlier version are converted automatically on the first start and behave as before (see [Upgrading from the first Watchdog](#upgrading-from-earlier-watchdog-versions)).

## The page

- **Summary tiles** count all monitors and those down, up and paused. Click a tile to show only those.
- **Search** and the **check type** filter narrow the list. Monitors with a **group** (for example *Media* or *Network*) are listed under it.
- Each row shows the state dot, what is checked, the latest result, the last 24 hours as 48 half-hour bars (green: all checks passed, amber: some failed, red: all failed, dark: no checks), the 24-hour uptime and the average response time. Tags show what it acts on (`keeps 2 stopped`, `restarts 1`, `→ ntfy`, `mounted`).
- **Edit workflow** opens the [editor](#workflows-the-editor). **Click a row** for details: a 24-hour or 7-day chart of uptime and response time, the number of checks and outages, and the monitor's events. **Pause**, **Resume**, **Duplicate**, **Delete** and **Unmount** (paused SMB monitors) are there.
- **Recent activity** lists the latest events of all monitors: down, up, paused, actions taken and errors.

The page refreshes every five seconds. Saving, pausing, resuming, deleting, unmounting and **Test** need your Valkyrie administrator password; **Check now** does not.

## Workflows: the editor

Every monitor is a small **workflow**, built without code on a canvas (like n8n). Select **+ New monitor**, or **Edit workflow** on a row. The editor fills the screen:

- **Top bar**: the name, an optional group, **Active** (off = paused: nothing is checked and nothing runs), **+ Add node**, **↶ Undo** and **↷ Redo** (also Ctrl + Z, Ctrl + Shift + Z or Ctrl + Y; text fields keep their own undo), **Run history**, **▶ Run workflow** and **Save** (also Ctrl + S). ← goes back to the list and asks first if something is unsaved; so does leaving or reloading the page. Undoing back to the saved state clears *Unsaved changes*.
- **The nodes** you can add (left), in four groups: *Checks*, *Actions*, *Apps* and *Flow*. Click one to add it after the selected node (on its first free output), or drag it onto the canvas. The round **‹ / ›** arrow on the edge of the list, half-way down, collapses it to a narrow strip of icons (which still add nodes when clicked or dragged; hover or long-press shows the name) and expands it again; **+ Add node** opens it too. On wide screens (over 1440 px) the full list stays beside the canvas and your choice is remembered; on tablets and laptops up to 1440 px the icon strip stays beside the canvas and the full list opens over it, going back to icons after you pick a node; on phones **+ Add node** opens the list.
- **The canvas**. The blue **When checked** trigger is the check itself. It has two outputs: **On success** (green: it came back up) and **On failure** (red: it went down). Drag from an output dot to a step to connect them, or drop the wire on empty canvas to pick a new step right there. The **+** beside an unconnected output does the same. Drag steps to arrange them; drag the background to move around; Ctrl + mouse wheel (or pinch) zooms; **Fit** shows everything; **Tidy up** lines the steps up left to right. Click a wire to select it and × (or Delete) removes it. Delete also removes a selected step. Wires cannot go in a circle: use a **Repeat** step to do things again.
- **Right: the settings** of the selected node. On tablets they float over the canvas (the canvas keeps its full width and moves the node into view); on phones they fill the screen. The trigger, every check and every action have **▶ Run current node**, which runs only that node once now with the settings shown (no need to save). The three icon buttons beside it (hover for their names) are **Turn off** (power: keeps the node but skips it, so the run passes straight on; amber while off — click again to turn it on), **Duplicate** and **Delete**.

**Tablets and phones** work with touch: drag steps and wires with a finger, pinch to zoom, tap a wire and then the × beside it to remove it (the tap that selects a wire never removes it). Dots, + buttons and wires have larger touch targets, the quick step menu does not pop up the keyboard, and **Fit** never zooms out so far that steps cannot be read — a long workflow starts at the trigger and you pan along it. The editor uses the visible screen height, so the settings' buttons are never hidden under the browser's address bar on Android. It was tested in Chrome as an Android tablet in landscape (1175 × 720 and 1175 × 650) and portrait, with the dashboard sidebar collapsed, and on a phone width.

A new monitor starts with the trigger and one **Notification** on each output (the dashboard bell, as before). Click the trigger to choose what to check, then add steps.

Saving, testing and running ask for your Valkyrie administrator password once; it is kept only while the editor is open.

### What the trigger can check

| Group | Check | Success when | Notes |
| --- | --- | --- | --- |
| Network | **Website / HTTP** | The address answers with an accepted status code (default `200-399`, e.g. `200,204` or `200-299,301`) in time, and every answer rule you set passes: page text that **must contain** or **must NOT contain** something; a value in a JSON answer (`status`, `data.items[0].state`) that must equal your text, or just exist and not be `null`/`false`; the HTTPS certificate valid for at least N more days | Methods GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS. **Authentication**: Basic (user name and password), Bearer token, or an API key in a header you name (e.g. `X-API-Key`) — kept secret like other passwords. Up to 10 extra headers. A request body for POST/PUT/PATCH/DELETE/OPTIONS, sent as JSON, form, text or XML (automatic: JSON when it starts with `{` or `[`). A 401/403 answer says whether authentication is missing or wrong. Redirects followed only if ticked (at most 5; the password, token, API key and your extra headers are never sent on to another host or from HTTPS to plain HTTP — the same applies to *HTTP request* and *Send a message*); certificates verified unless **Accept any certificate** is ticked |
| Network | **TCP port** | A connection to host:port opens | SSH, databases, SMB (445), game servers |
| Network | **Ping** | The device answers. Send 1–10 pings and allow a share of them to be lost (e.g. 5 pings, 20 %) so a busy Wi-Fi link does not raise alarms; *slower than* compares the average | Windows blocks ping by default: use TCP 445 or 3389 |
| Network | **DNS** | The name has a record: A, AAAA, either, CNAME, MX, TXT or NS — optionally asking a specific DNS server, optionally with an answer that must include an address (A/AAAA) or contain your text (the others, upper or lower case) | Check your Pi-hole/AdGuard by entering its IP as the server; check mail with MX, SPF with TXT `v=spf1` |
| Valkyrie | **Container** | The Docker container is running; optionally its health check passes too | |
| Valkyrie | **Virtual machine** | The VM is running | |
| Valkyrie | **Service** | `rc-service <name> status` reports started | |
| Storage | **Free space** | A folder's file system has at least the % or GB you enter free | Watch `/media/usb` (the boot stick) and your Docker/VM disks |
| Storage | **Disk health** | `smartctl -H` passes | USB adapters without SMART pass-through report an error |
| Storage | **Mount point** | Something is mounted at the folder and it is readable | |
| Storage | **SMB share** | Port 445 answers and an authenticated SMB3 listing works | Can also **mount** the share at `/mnt/valkyrie-network/<ID>` for containers and VMs |
| Custom | **Command** | Your shell command exits with 0 | Runs as the administrator account, **never root**; killed at the time limit |

**▶ Run current node** runs the check once without saving (an SMB share is only listed, never mounted). **Timing**: check every 10–3600 seconds (default 60); a time limit of 1–60 seconds, shorter than the interval; **failure after** 1–20 failed checks in a row (default 2, so one lost packet raises no alarm); **success after** 1–20 good checks (default 1). The monitor's **ID** (used in file paths such as the SMB mount folder) is made from the name automatically and is unique: the same name twice gives `nas` and `nas-2`, and a name without Latin letters gives `monitor`. To choose it yourself, open **Advanced: monitor ID** at the bottom of the trigger's settings before the first save; it cannot change later.

### When the branches run

- **On failure** runs when the monitor goes **down**. **On success** runs when it comes **back up** after being down (not for a brand-new monitor's first check, nor when a paused monitor is resumed).
- **Restarts and reboots do not repeat alerts.** Each monitor's state is saved with its history (in RAM every minute, on the boot USB within 15 seconds of a change and when the agent stops). After an update, an agent restart or a reboot, a monitor that is still down does not run **On failure** again; one that went down meanwhile does, and one that came back meanwhile runs **On success**. Guarded apps still wait for a fresh successful check. After a power cut, changes from the last 15 seconds can be missing, so one alert may repeat.
- **Editing does not repeat alerts either.** Renaming, moving steps or changing the workflow keeps the monitor's state. Changing what it checks, its timing, or pausing it starts over (a monitor that is down then runs **On failure** again).
- A newer change stops a run that is still going (for example in a **Wait**): when the monitor comes back up during a "wait 10 minutes, then email me", no email is sent. Pausing, deleting, or changing the steps, check or timing also stops it; renaming or moving steps does not.
- Steps after a step run one after another, top to bottom as drawn; a step that fails is logged and the run carries on (use **If → the step before succeeded** to branch on it).
- **Run history** lists the last 20 runs of this workflow: *automatic* ones (the check result changed), ones *started by hand*, and ones *from the editor* (below). Click one to see it on the canvas: every node that ran gets ✓ or ✗ (hover for its message), the wires it took are highlighted and the rest is dimmed.
- **▶ Run workflow** runs the workflow as it is in the editor — saved or not, even a new monitor without a name. A window opens first; choose at the top what to run:
  - **Check first** (the default): the check runs once and the nodes connected to the result follow — **On success** if it passes, **On failure** if not (one failed check is enough here; *down after N failures* applies to automatic runs).
  - **On failure only** / **On success only**: those nodes run without checking, as if the monitor had just gone down or come back up.

  Below the choice it lists, in plain words, every node that will run (notifications with their text filled in, which apps are restarted or stopped, which nodes are skipped); nodes that affect something are marked *really happens*. **▶ Run** asks for your password once per editor session. Every node really runs (notifications, messages, emails, commands, restarts and stops), except: **Wait** nodes are skipped and say how long they would wait; **Limit** nodes show what they would do without using up the limit; **Repeat** runs one round. Saved passwords, tokens and webhook addresses are used when the editor leaves them blank. A run from the editor stops after 2 minutes; its result opens in **Run history** marked *From the editor* and on the canvas, is not added to the monitor's saved history, and is forgotten when you close the editor.

### Nodes

| Group | Step | What it does |
| --- | --- | --- |
| Checks | **Check something** | Runs any of the twelve checks above, at that point in the flow, and continues on **Passed** or **Failed** — so one workflow can look at several things. Example: On failure of the NAS → check the router (Ping) → **Failed**: *Notification* “the whole network is down”; **Passed**: *Restart* the NAS share's VM. It has its own time limit (1–60 s, default 10). A check step never mounts an SMB share (only the trigger can); its SMB password is kept secret like the trigger's. **▶ Run current node** runs it once. In **Run history** a failed check shows an amber ✗: it is an answer, not an error |
| Actions | **Notification** | A notification in the dashboard bell. Importance *automatic* means a warning on failure and good news on success |
| Actions | **Send a message** | ntfy (phone push), Discord, Slack, Telegram (`https://api.telegram.org/bot<TOKEN>/sendMessage?chat_id=<CHAT ID>`), Gotify, or any service that takes a JSON `POST` (`title`, `message`, `down`, `server`, `time`) |
| Actions | **HTTP request** | GET, POST, PUT, PATCH, DELETE or HEAD to any address, with headers, a body and an optional *Authorization* value (kept secret). A body starting with `{` is sent as JSON and the values filled into it are escaped for JSON. Success when the status matches (default `200-299`) |
| Actions | **Send email** | Plain-text email through your SMTP server: STARTTLS (587), TLS (465) or none (25). A password is only ever sent over STARTTLS or TLS, after the server's certificate is verified; tick **Accept any certificate** only for your own mail server with a self-signed certificate. For Gmail (`smtp.gmail.com`, 587) or Outlook (`smtp.office365.com`, 587) use an *app password* |
| Actions | **Run a command** | A shell command as the administrator account, never root, with a time limit of up to 10 minutes. The monitor's values are in `$WATCHDOG_NAME`, `$WATCHDOG_STATE`, `$WATCHDOG_DETAIL`, `$WATCHDOG_CHECK`, `$WATCHDOG_HOST`, `$WATCHDOG_DURATION` and `$WATCHDOG_ID` (never pasted into the command itself) |
| Apps | **Start**, **Stop**, **Restart** | Containers, saved Docker projects, VMs or Alpine services (not `valkyrie-agent`). Stop is graceful and removes nothing; Restart starts what is not running |
| Apps | **Keep stopped while down** | The guard: the apps you choose (saved Docker projects, containers, VMs) are stopped while the monitor is down or paused and started once it is up. Docker's own restart policy is turned off for them and only the Watchdog starts them — also after a reboot, and Start on the Containers or VMs page is refused meanwhile. It connects straight to **On failure** only, and its apps cannot also be started, stopped or restarted by the same workflow. Several monitors can guard one app: it starts only when all are up |
| Flow | **Wait** | Waits 1 second to 24 hours before the next step |
| Flow | **If** | Two outputs, **True** and **False**: it has been in this state for at least N minutes · it is still in this state (after a Wait) · the time is between two times (server time; 22:00–07:00 goes over midnight) · it is one of the chosen days · the step before succeeded |
| Flow | **Limit** | **Allowed** at most N times per period (counted across runs); **Over the limit** runs once per run — for example to say that restarts did not help |
| Flow | **Repeat while it lasts** | Runs the steps after it now, then again every interval (10 seconds to 24 hours) while the monitor stays in this state, optionally at most N times |

Titles, messages, email subjects, HTTP addresses, headers and bodies can contain these values (click one under the field to insert it):

| Value | Example |
| --- | --- |
| `{{name}}`, `{{id}}`, `{{group}}` | Windows media, windows-media, Media |
| `{{state}}`, `{{STATE}}` | down, DOWN (up, UP on success) |
| `{{detail}}` | SMB authentication or share access failed |
| `{{check}}` | SMB //windows-pc.local/Media |
| `{{host}}`, `{{time}}`, `{{since}}` | valkyrie, 2026-12-26 11:42:36, when the state began |
| `{{duration}}` | how long the previous state lasted (on success: how long it was down) |

Up to 64 monitors, 40 steps and 80 wires each, and 10 apps per step. Every monitor is checked on its own: a slow or hanging check never delays the others, and editing does not wait for checks.

### Recipes

- **Tell my phone**: On failure → *Send a message* (ntfy) · On success → *Send a message* (ntfy) with title `{{name}} is back after {{duration}}`.
- **Restart, but not forever** (what *Restart when it goes down* did before): On failure → *Repeat while it lasts* (every 5 min) → *Limit* (3 per 60 min) → **Allowed** → *Restart* the container; **Over the limit** → *Notification* "restarts did not help".
- **Only bother me if it stays down**: On failure → *Wait* 10 min → *If* "still in this state" → **True** → *Send email*.
- **Quiet nights**: On failure → *If* time between 08:00 and 23:00 → **True** → *Send a message*; **False** → *Notification* (bell only).
- **Home Assistant / any automation**: On failure → *HTTP request* `POST http://homeassistant.local:8123/api/webhook/nas-down` with body `{"name": "{{name}}", "detail": "{{detail}}"}`.
- **Is it the server or the network?**: On failure → *Check something* (Ping the router) → **Passed** → *Send a message* “{{name}} is down”; **Failed** → *Notification* only (the internet is out, so a phone push would not arrive anyway).
- **Media on a Windows share**: below.

## Example: Jellyfin with its media on a Windows VM

1. On the Windows VM, share the media folder (for example `Media`) with a dedicated password-protected user that has read-only share and NTFS permissions. Give the VM a fixed address and turn on its **Autostart** in Valkyrie. Never open SMB to the internet.
2. In Watchdog select **+ New monitor**, click the trigger and choose **SMB share**: server `192.168.1.50` (**example: use your VM's address or host name; IPv6 addresses are not supported for SMB**), share `Media`, the Windows user and password. Tick **Mount it on Valkyrie**, keep user/group ID 1000 (match your container) and **Read-only**. Name it `Windows media` (ID `windows-media`). **▶ Run current node**, then **Save**.
3. Wait until it is **Up** and the detail view shows *Share mounted at `/mnt/valkyrie-network/windows-media`*. Over SSH on Valkyrie:

   ```sh
   doas grep ' /mnt/valkyrie-network/windows-media ' /proc/mounts
   doas ls /mnt/valkyrie-network/windows-media
   ```

   Expected: a `cifs` line and your media files. Do not deploy against an empty folder.
4. Deploy Jellyfin to a persistent disk with the Docker installer: host folder `/mnt/valkyrie-network/windows-media` → container `/media`, read-only. Keep `/config` on the SSD and `/dev/dri:/dev/dri` for AMD VA-API.
5. Edit the workflow: drag from **On failure** to empty canvas, choose **Keep stopped while down** and add the Jellyfin project. Save.
6. Test with a non-critical library: shut the Windows VM down. After one or two checks the monitor is **Down** and Jellyfin is stopped. Start Windows: once the share answers, the Watchdog starts Jellyfin again.

More ideas: a **Free space** monitor for `/media/usb` at 15 %; **Disk health** for each data disk; **Website** monitors for your apps with **Restart** of their container; a **Ping** of your router; a **Container** monitor with *health check must pass* that restarts it.

## Pause, unmount, delete

- **Pause** (or **Active** off in the editor) stops checks and workflows, and stops a run still going; guarded apps are stopped and stay stopped. A mounted share stays mounted. **Resume** starts checking again.
- **Unmount** (SMB, only when paused): stop the containers and VMs using the share first. An unmount is never forced and no files are deleted.
- **Delete** also deletes the monitor's history. Apps it guarded go back to starting normally; start them yourself if needed. A monitor whose share is still mounted must be paused and unmounted first.
- To change an SMB monitor's server, share, user, password, IDs or read-only setting while it is mounted: pause, unmount, edit, resume.

## Storage, persistence and security

- Monitors are stored in the root-only `/etc/valkyrie-agent/watchdog.json` (mode 0600) and saved to the boot USB with `lbu commit`. This file holds SMB passwords, webhook addresses, email passwords, HTTP *Authorization* values and the passwords, tokens and API keys of Website checks: they are never returned by the API or shown on the page (the editor shows *Saved — hidden* with **Replace** and **Remove**), and are not in the Git repository. Protect the boot USB and its backups like other credentials.
- History (5-minute summaries for 7 days, the latest 1000 events, the last 20 workflow runs of each monitor with every step, and each monitor's last state) is kept in RAM at `/var/lib/valkyrie-agent/watchdog-history.json.gz` (saved every minute and when the agent stops) and on the boot USB at `/media/usb/valkyrie-agent/watchdog-history.json.gz` (every 30 minutes, within 15 seconds of a state change, and when the agent stops), so it survives reboots. After a power cut up to 30 minutes of chart history can be missing.
- After a reboot nothing guarded is started until a fresh check passes. VM autostart waits until the Watchdog has loaded.
- During a disk move (Disks → Move to another disk…) the Watchdog does not stop or restart anything; it waits for the move to finish.
- Custom checks and **Run a command** steps run as the administrator account with that account's groups only, never as root. The monitor's values reach a command only as environment variables, so text from a web page or error message can never become part of the command. Anyone with the administrator password can already run commands as that account in the terminal.

## Upgrading from earlier Watchdog versions

Nothing needs to be done; update **core and homepage together** (the old page cannot read the new format). On the first start the agent converts saved monitors into workflows that behave the same, and logs `watchdog: N monitor(s) converted to workflows`:

- The bell → a *Notification* on each output; the webhook → a *Send a message* step on each output (its address is kept).
- *Keep stopped while it is down* → a *Keep stopped while down* step on **On failure**.
- *Restart when it goes down* with *at most N restarts per hour* → *Repeat while it lasts* (every minute, or *interval × down after* if longer) → *Limit* (N per 60 minutes) → *Restart*, and on **Over the limit** a "restarts did not help" notification (and message).
- Rules from the very first Watchdog (one dependency guarding one project) become monitors that fail and recover after one check, with the bell and the guard.

## What is tested

- Unit tests (`go test ./internal/watchdog`, also run by the installer on your server): no repeated alerts after a restart (still down) while new outages and recoveries are reported, guards waiting for a fresh check after a restart, edits keeping the state unless the check changes; email over STARTTLS and TLS with a password (refused with an untrusted certificate before any password is sent, accepted when allowed); Telegram and Slack messages; thresholds; branches running on changes and not for the first result; a change, pause or edit cancelling a waiting run; Wait, If (all conditions), Limit (across runs, *over the limit* once per run), Repeat, turned-off steps; HTTP requests (JSON escaping, query escaping, headers, Authorization, status codes, clear error messages); email through a test SMTP server (no header injection, STARTTLS required before a password); commands as an unprivileged account with the values as environment variables; testing single steps with saved secrets; manual runs; runs kept in the history file; workflow validation (circles, unknown outputs, guards wired elsewhere, guard and restart of the same app, limits); secrets never returned, kept when left blank and removed on request; conversion of both earlier formats; guards (two monitors, pause, disk move, reboot); all check types; Website checks with every method, Basic/Bearer/header authentication, extra headers, bodies, text that must or must not appear, JSON values and certificate expiry (with a self-signed test certificate); their credentials never returned, kept on edit only for the same kind of authentication and removed when authentication is turned off; DNS record types and ping count/loss validation; webhooks for every service; 7-day history; slow checks blocking nothing.
- The [Alpine workflow](../.github/workflows/alpine.yml) on a real diskless Alpine server after a reboot: an SMB monitor (the server's own Samba share) whose workflow guards a Compose project — mount, files readable, password never returned, Docker restart policy off, project stopped and manual start refused when Samba stops, the failure branch and a *CI share is DOWN* notification, project started again when Samba returns, then the success branch: a command run as the administrator (not root) with the monitor's values, and a *CI share is UP* notification; history and runs, then pause, unmount and delete with their safeguards. It also tests a wrong share password, a custom check command and a free-space check of the boot USB.
- The page and the editor are tested in Chromium with fixture data (adding steps from the palette, by dragging and from a dropped wire; connecting; refusing circles; testing a step; saving; hidden secrets; removing wires; runs on the canvas; Run workflow with its explanation window and choice; the collapse arrow on the node list's edge; phone width; every Website-check option, a saved password staying hidden and not reused for another authentication type, nothing stale sent after switching back to GET; DNS record types; ping count), and as an Android tablet with touch only and the sidebar collapsed (full-width canvas, floating panels, finger drags and connections, the quick menu without the keyboard, tapping a wire, undo and redo). They were also checked against the agent in a local test stack, including the conversion of 11 real monitors. Still check on your own server: a Windows VM as the SMB server, SMART on your disks, and your webhook, email and HTTP services.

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
| A node shows ✗ in **Run history** | Hover it for the reason, fix the node and use **▶ Run current node** |
| *That would make a circle* | Wires cannot loop back; use **Repeat while it lasts** |
| Email: *the server does not offer STARTTLS* or *sign-in refused* | Check the port and security (587 STARTTLS, 465 TLS); Gmail and Outlook need an app password |
| HTTP request or email: *certificate is not trusted* | Tick **Accept any certificate** for a device or mail server with a self-signed certificate |
| An alert repeated after a power cut | The state is saved within 15 seconds of a change; a change in the last seconds before power was lost is sent again |
| Ping to a Windows PC fails | Windows blocks ping by default; use a TCP check on port 445 or 3389 |
| Disk health reports an error | Check `doas smartctl -H /dev/<disk>`; many USB enclosures do not pass SMART through |
| Webhook test fails | The message shows the service's answer; check the address and token |
| A command check fails but works in the terminal | It runs as the administrator account with a minimal `PATH`; use full paths and no `doas` |
