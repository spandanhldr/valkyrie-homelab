# File manager

[Home](../../README.md) · [Installer](../README.md) · [Operations and recovery](../../docs/05-operations.md#file-manager)

Valkyrie's desktop-style file manager is built into the dashboard sidebar (**Files**, `https://<hostname>.local/#files`). The embedded workspace fills the available window without dashboard padding, outer borders or rounded corners. The external-arrow icon in the host toolbar opens the standalone file manager. It can also open directly at `https://<hostname>.local:9447/`. It browses the Alpine administrator's **home folder**, using the same user permissions as an SFTP login. No separate desktop environment is required.

## Install or update

### 1. Prepare the server

Complete the [Alpine installation](../../docs/01-alpine-install.md) and the [Valkyrie installer](../README.md). You need working SSH, the secure HTTPS console, a saved boot configuration on USB, and your admin password. The examples use the reference server (`bubun@192.168.1.100`); substitute your own values.

### 2. Get the current installation files on your PC

For an existing clone:

```sh
cd valkyrie-homelab
git pull --ff-only origin master
scp -O -r alpine bubun@192.168.1.100:/tmp/valkyrie-files-update
```

If you have no local clone, sign in to GitHub on your PC and clone your private repository first, following [the installer guide](../README.md#step-1--make-your-own-private-copy-of-this-repository). Use a new destination directory under `/tmp` if you have already transferred files there; SCP can nest a new copy inside an existing directory.

### 3. Run the installer on the server via SSH

```sh
ssh bubun@192.168.1.100
doas sh /tmp/valkyrie-files-update/install.sh
```

Accept your **existing** hostname, administrator and LAN IP. Select **files**; on an existing installation, answer **y** to *files: Update its files*. Leave unrelated components unchanged unless they are missing prerequisites. Review the plan before confirming it. If the secure console has never been installed, also select the console component and its prerequisites.

The trusted file service restarts briefly; installed files, including the interface, are committed to the USB boot archive by the installer. A reboot is not required. Existing home-folder contents are not moved or formatted. Homepage-only CI/CD does **not** update the file manager service.

### 4. Verify

On the server:

```sh
doas rc-service valkyrie-files status
doas tar -tzf /media/usb/valkyrie.apkovl.tar.gz | grep 'etc/valkyrie-files/'
```

Expected: status **started**, with `etc/valkyrie-files/fmd.py` and `etc/valkyrie-files/index.html` in the archive (use your hostname in the archive filename). On your PC, visit [Files](https://valkyrie.local/#files), refresh the page, and enter your Alpine password if prompted. The file manager has its own 30-minute unlock token in the browser tab. For a smoke test: create two temporary folders, upload a harmless text file, copy it from one folder to the other, verify both copies, then delete the test folders.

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

- The installer is the only way to update this trusted host service; homepage CI/CD is unprivileged. The actual hostname and port 9447 are unchanged.
- The service starts as root only for TLS and a small PAM password-check helper (rate-limited to five failures a minute); it permanently drops to the administrator's privileges for filesystem operations. There is no root file browser.
- All paths are checked against the home directory, including symlink targets. Copy also opens directories and files without following symlinks and refuses special files. Copy creates files exclusively, does not overwrite destinations, and checks the free-space reserve.
- The unlock token is held in memory on the server and session storage in this tab for 30 minutes; downloads use single-use tickets valid for 30 seconds. The token is never in a URL. The file clipboard is held in page memory and cleared on lock; only UI preferences and pinned relative paths are saved locally.
- TLS, Host/Origin checks and frame restrictions remain in place. Verify the console certificate before entering the password. Keep the management ports on your trusted LAN; never expose this service directly to the internet.

## Troubleshooting

| Problem | Check |
| --- | --- |
| Still seeing the old layout | Update the `files` component using the latest **master** checkout (not the old RAM copy). Reload the page. |
| Sidebar page empty | Open the direct HTTPS address, verify the certificate, run `doas rc-service valkyrie-files status` and `doas tail -n 50 /var/log/valkyrie-files.log`. A console installed before the file manager existed is refreshed when you install `files`. |
| Permission denied / path outside home | The administrator cannot access that path; use SSH to manage privileged files instead. |
| Not enough space | Check the storage meter. Free RAM disk space or use a properly mounted persistent data folder; the reserve protects the host. |
| Destination already exists | Rename the source or pick a different destination. Upload has an explicit Replace option; copy and move do not silently overwrite. |
| Files gone after reboot | Expected for RAM-backed folders; see above. |

## Development checks

On a development machine from the repository root:

```sh
cd alpine/files
python3 -m unittest -v test_fmd
node --test test_ui.js
```

The unit tests exercise paths and copy/move safeguards with temporary directories; the UI tests use a simulated browser model for navigation and selection. They do not replace a live browser and reboot test on the actual Alpine host.
