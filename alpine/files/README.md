# File manager

[Home](../../README.md) · [Installer](../README.md) · [Operations and recovery](../../docs/05-operations.md#file-manager)

Valkyrie's desktop-style file manager is built into the dashboard sidebar (**Files**, `https://<hostname>.local/#files`). The embedded workspace fills the available window without dashboard padding, outer borders or rounded corners. The external-arrow icon in the host toolbar opens the standalone file manager. It can also open directly at `https://<hostname>.local:9447/`. It browses the Alpine administrator's **home folder**, using the same user permissions as an SFTP login. No separate desktop environment is required.

## Which changes deploy automatically?

| Source | Deployment |
| --- | --- |
| [`homepage/files-ui.html`](../../homepage/files-ui.html) — visuals and compatible browser interactions | Homepage GitHub Actions CI/CD; automatically deployed with the normal homepage bundle |
| `backend/files/fmd.py`, `backend/files/shell.html`, `alpine/files/setup.sh` and OpenRC | Trusted service; reviewed manual installation over SSH |
| `backend/files/index.html` | Frozen, installer-owned recovery UI; not the normal frontend |

**One-time migration from the previous file manager:** follow the installer steps below once, even if the homepage release has already updated. After this migration, styling, layout, icons and compatible frontend changes no longer require running the installer. Backend routes, security changes and bridge protocol changes still do.

The service reads the compatible HTML from the homepage launcher's active, root-owned release at `/run/valkyrie-home/app/files-ui.html`, only after dropping privileges. A refresh loads the latest available workspace, with no separate service restart. The homepage launcher already saves the tested release ZIP on the boot USB and restores it at boot. If a release is missing, unreadable or incompatible, the service uses its independent installed recovery UI.

## Install or update

### 1. Prepare the server

Complete the [Alpine installation](../../docs/01-alpine-install.md) and the [Valkyrie installer](../README.md). You need working SSH, the secure HTTPS console, a saved boot configuration on USB, and your admin password. The examples use the reference server (`bubun@192.168.1.100`); substitute your own values.

### 2. Get the current installation files on your PC

For an existing clone:

```sh
cd valkyrie-homelab
git pull --ff-only origin master
ssh bubun@192.168.1.100 "mkdir /tmp/valkyrie-files-update"
scp -O -r alpine backend system-agent bubun@192.168.1.100:/tmp/valkyrie-files-update/
```

If you have no local clone, sign in to GitHub on your PC and clone your private repository first, following [the installer guide](../README.md#step-1--make-your-own-private-copy-of-this-repository). Use a new destination directory under `/tmp` if you have already transferred files there; SCP can nest a new copy inside an existing directory.

### 3. Run the installer on the server via SSH

```sh
ssh bubun@192.168.1.100
doas sh /tmp/valkyrie-files-update/alpine/install.sh
```

Accept your **existing** hostname, administrator and LAN IP. Select **files**; on an existing installation, answer **y** to *files: Update its files*. Leave unrelated components unchanged unless they are missing prerequisites. Review the plan before confirming it. If the secure console has never been installed, also select the console component and its prerequisites.

The trusted file service restarts briefly. The backend, authentication shell, recovery interface and service definition are committed to the USB boot archive. A reboot is not required. Existing home-folder contents are not moved or formatted. From then on, **homepage-only CI/CD updates the normal file manager frontend**, without updating the trusted service itself.

### 4. Verify

On the server:

```sh
doas rc-service valkyrie-files status
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep 'etc/valkyrie-files/'
ls -l /run/valkyrie-home/app/files-ui.html
doas tail -n 10 /var/log/valkyrie-home.log
```

Expected: status **started**, with `etc/valkyrie-files/fmd.py`, `etc/valkyrie-files/shell.html` and `etc/valkyrie-files/index.html` in the archive (use your hostname in the archive filename). On your PC, visit [Files](https://valkyrie.local/#files), refresh the page, and enter your Alpine password if prompted. The trusted unlock screen says that the password is checked by the installed file service and includes an **Open recovery file manager** link. Once the homepage release has arrived, the normal frontend opens. The file manager retains its own 30-minute unlock session in the browser tab. For a smoke test: create two temporary folders, upload a harmless text file, copy it from one folder to the other, verify both copies, then delete the test folders.

## Deploy future frontend changes (no installer)

1. On a development computer, change `homepage/files-ui.html`. Keep the version-1 workspace marker and bridge protocol compatible; changes limited to HTML/CSS or existing UI actions do not need a new backend.
2. Run the frontend checks described below, commit and push to `master`.
3. Open the repository's **Actions → Homepage** workflow and wait for success. The workflow tests and publishes the homepage tree to `deploy/homepage`. The existing launcher polls about every two minutes, including when the browser is closed.
4. After the log shows the new release as healthy/saved on USB, refresh the dashboard with **Ctrl+F5**. The existing 9447 service reads the new UI document when the browser loads it. No service restart or installer run is needed. During a brief deployment window, recovery UI may be shown; refresh after the release is active.
5. If the normal workspace cannot start, choose the recovery link from the trusted loading screen, or open `https://<hostname>.local:9447/recovery` directly. To roll back the released visual changes, revert their commit on `master` and let CI/CD deploy it; the trusted backend stays installed.

## Using the desktop-style workspace

| Area | How to use it |
| --- | --- |
| Places | Home and its top-level folders. Click a folder to navigate. The star beside the address bar pins the current folder as a shortcut; click it again to unpin. |
| Navigation | Back, Forward, Up and Refresh are next to the breadcrumb address bar. Click a breadcrumb or the pencil to type a home-relative path (or a full path inside your home). |
| Main pane | Icon view (default), Details and Compact views. Double-click a folder to open it, or a file to preview it. Details shows name, size and modification time. |
| Options | Filter the current folder, choose sort order, show hidden files and toggle Places or Information. View, pane and pinned-folder preferences are stored locally in this browser; no passwords are stored there. |
| Information | Shows selected file type, size, modification time, permissions and location, with Preview/Open and Download actions. With no selection it shows the folder and storage type. |
| Status | Item counts, cut/copied item count and free-space meter, including whether the storage is RAM. |
| Context menu | Right-click a file, folder or background for relevant actions. Use the toolbar if your touch device does not offer a right-click. |

### File operations

- **Select:** click, Ctrl/Cmd-click, Shift-click, or use checkboxes. Ctrl/Cmd+A selects visible items. Changing the filter clears selections no longer visible.
- **Copy and move:** select files or folders, click **Copy** or **Cut**, navigate to another folder, and click **Paste**. This uses an in-page clipboard, not the operating system clipboard. Cut retains the original until paste succeeds; Copy leaves the source intact. Same-name destination items are refused; rename first. Copy supports ordinary files and directories only, refuses symbolic links and special files, preserves the source, and creates owner-only copies (with the owner's executable bit on executable files). Copies do not preserve full metadata, ownership or timestamps. Large operations show a working indicator; leave the tab open until they finish. Copy is limited to 20,000 items and 64 nested levels per operation and keeps a 256 MiB free-space reserve. Moving may be partial if a filesystem error interrupts a multi-item move; check both folders before retrying.
- **Drag files/folders onto another folder, Places shortcut, or breadcrumb** to move them. Drag files/folders from your computer onto the page to upload, or use **Upload files** / **Upload folder**. The upload panel shows progress and allows cancellation. For existing names, **Replace** overwrites files and merges folders; **Skip** leaves those items untouched.
- **Create folders**, rename, delete (permanent, after confirmation), download individual files or folders as ZIPs. Text previews are limited to 1 MiB; images, supported audio and video open in the preview dialog. This is not a full desktop shell: there is no system-wide search, trash/recycle bin, text editor or arbitrary root filesystem access.

### Keyboard shortcuts

| Shortcut | Action |
| --- | --- |
| Alt+← / Alt+→ | Back / forward |
| Alt+↑ or Backspace | Parent folder |
| Ctrl/Cmd+L | Type folder path |
| F5 | Refresh current folder |
| Ctrl/Cmd+A | Select visible files |
| Ctrl/Cmd+C / X / V | Copy / cut / paste |
| Arrow keys, Space, Enter | Move focus, select, open |
| F2 / Delete | Rename / delete (confirmation) |
| Shift+F10 or Menu key | Context menu for the focused item |
| Esc | Clear selection and internal clipboard; closes an open context menu |

Some browser or OS shortcuts take precedence; equivalent controls are in the toolbar.

## Important: home is usually in RAM

On a diskless Valkyrie the home folder lives in RAM, like the rest of the operating system. **Files placed there are lost when the server restarts.** A yellow warning appears when the current folder is RAM-backed. Keep permanent data on a mounted SSD, and only expose directories that you intentionally make accessible within the administrator's home with appropriate permissions. A symbolic link to a disk outside home is not a way to bypass confinement. See the [storage guide](../../docs/04-docker-installer.md#make-an-existing-ssd-available).

## Security model

- The installer is the only way to update the trusted host service and authentication shell. Homepage CI/CD publishes a static workspace document, not executable host-service code. Hostname and port 9447 are unchanged. The service accepts a bounded, versioned, regular, root-owned release file and reads it only after dropping privileges.
- The service starts as root only for TLS and a small PAM password-check helper (rate-limited to five failures a minute); it permanently drops to the administrator's privileges for filesystem operations. There is no root file browser.
- All paths are checked against the home directory, including symlink targets. Copy also opens directories and files without following symlinks and refuses special files. Copy creates files exclusively, does not overwrite destinations, and checks the free-space reserve.
- The installed shell opens the released UI in a sandbox with an opaque origin, without `allow-same-origin`. The UI cannot read the shell DOM, password or session token, and its direct network fetches are blocked by Content Security Policy. The shell passes a dedicated message channel restricted to existing home-scoped file APIs, with limits on request and upload concurrency; the release cannot request password checks, arbitrary network calls or host commands through that channel. File uploads are forwarded by the shell with progress/cancellation. Downloads and supported media use single-use 30-second tickets bound to the current file session.
- The unlock token is held in memory on the server and session storage of the trusted shell in this tab for up to 30 minutes. The shell revokes it on lock and disconnects the workspace; existing tickets from that session stop working. UI preferences and relative pinned paths are saved through a bounded preferences message; clipboard state is held only in the workspace.
- **Trust your release source:** the workspace can read and change the admin's home files while you have unlocked it, so compromised UI code could still abuse those granted file operations. Review changes, protect your private repository and deploy branch, and never type your Alpine password into the file workspace itself. Use only the installed unlock screen. The recovery UI is independently installed and retains its previous login behavior.
- TLS, Host/Origin checks and frame restrictions remain in place. Verify the console certificate before entering the password. Keep the management ports on your trusted LAN; never expose this service directly to the internet.

## Troubleshooting

| Problem | Check |
| --- | --- |
| Still seeing the old layout | For the one-time migration, update `files` using current master. After migration, check **Actions → Homepage**, the launcher log, and `ls -l /run/valkyrie-home/app/files-ui.html`. Reload after the release is healthy. Verify the file is root-owned and readable. |
| Workspace not starting | Use the trusted loading screen's Retry or Recovery link (direct: `https://<hostname>.local:9447/recovery`). Ensure the compatible version-1 UI file exists in the current homepage release. |
| Sidebar page empty | Open the direct HTTPS address, verify the certificate, run `doas rc-service valkyrie-files status` and `doas tail -n 50 /var/log/valkyrie-files.log`. A console installed before the file manager existed is refreshed when you install `files`. |
| Permission denied / path outside home | The administrator cannot access that path; use SSH to manage privileged files instead. |
| Not enough space | Check the storage meter. Free RAM disk space or use a properly mounted persistent data folder; the reserve protects the host. |
| Destination already exists | Rename the source or pick a different destination. Upload has an explicit Replace option; copy and move do not silently overwrite. |
| Files gone after reboot | Expected for RAM-backed folders; see above. |

## Development checks

On a development machine from the repository root:

```sh
cd backend/files
python3 -m unittest -v test_fmd
node --test test_ui.js test_shell.js
cd ../../homepage
node --test test_files_ui.js
python3 -m unittest -v test_files_ui
```

The unit tests exercise paths, copy/move safeguards, sandbox response headers, release validation and session revocation. The simulated browser tests cover the trusted message bridge (including rejection of non-file APIs), uploads, migration fallback and the released UI controller. The homepage workflow discovers `test_files_ui.py` and tests the compatible frontend before publishing. They do not replace a live browser and reboot test on the actual Alpine host.

