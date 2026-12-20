# 07 · File manager

[Home](../README.md) · [Previous: Disk management](06-disk-management.md) · [Next: File sharing](08-file-sharing.md) · [Console](../alpine/console/README.md)

Open **Files** in the dashboard sidebar (`https://<hostname>.local/#files`). It works like a desktop file manager (Linux Mint's Nemo, Windows Explorer) on the whole server.

It needs the **core** component from the same revision or newer. On an older core the page keeps to your home folder and says so; update core over SSH with the installer (tick the *update* line for **core**; with `--plain`, *Update its files*).

## Browsing

- It opens in your home folder (`/home/<admin>`). **Up** (Alt+↑ or Backspace), the path bar and **Places** go anywhere on the server: `/`, `/etc`, `/mnt/<disk>`, `/media/usb`.
- **Places**: *Home* and its folders, *File system* (`/`), every folder under `/mnt` (your data disks), and *Boot USB* (`/media/usb`). Pin any other folder with the star.
- **Path bar**: click the pencil (or press Ctrl+L) and type `/etc/ssh`, `~/Documents` (in your home) or a path relative to the current folder (`..`, `sub/folder`).
- The address in the browser follows the folder (`#files/%2Fetc%2Fssh`), so reloads and bookmarks return to it. Older bookmarks from the home-only version still open the same folder in your home.
- **Downloading a folder** gives a `.zip` (stored, not compressed). Symbolic links, special files, anything you may not read and folders nested more than 64 deep are left out; when anything was, the zip ends with `NOT-INCLUDED.txt` listing each item and why. Use **Open as root** to include files only root may read.

## Who you are, and what you may change

Normally every action runs as **your admin user** (for example admin), exactly as over SSH: Linux's own permissions decide. You can read most system files but cannot change them; *New folder*, *Upload*, *Paste* are greyed out where you may not write, and a refused action says *Permission denied*.

Deleting a folder that contains a **mounted disk** (or any mounted file system) is always refused, so `/mnt` or a disk's mount folder can never be emptied by accident. Unmount the disk on the **Disks** page first.

## Open as root

For system files (for example `/etc` or files Docker created as root), right-click:

- a **folder** → **Open as root**, or
- an empty part of a folder (or a Place) → **Open this folder as root**.

Enter **your own** password (the admin user's Alpine password; root has no password of its own here). Then:

- A red **Root mode** bar shows over the files, with the time it ends. Every action now runs as **root**: no permission checks, and files you create belong to root.
- It ends after **15 minutes without use**, after **one hour** at the latest, when you choose **Lock** (or *Leave root mode* in the right-click menu), or when you close or reload the page. Another browser tab is not in root mode; unlocking somewhere else ends the earlier root session.
- Even as root, Valkyrie does not delete, rename or move the **top-level folders** of `/` (`/etc`, `/usr`, `/home`, …; their contents are allowed), and never writes to `/proc`, `/sys` or `/dev`.
- Every change made as root is written to the agent log with its path, for example:

  ```sh
  doas grep 'files root' /var/log/valkyrie-agent.log
  ```

  Expected lines: `files: root mode unlocked (ends by 13:49 at the latest)`, `files root: mkdir /etc/default name=example`, `files: root mode locked (…)`.

> [!WARNING]
> Root can break the server: a wrong change in `/etc`, `/boot` or `/media/usb` can stop it from booting. Prefer your own account, and keep root mode short.

## Sharing a folder on the network

Right-click a folder → **Share on the network…** opens the Shares page with the folder filled in; shared folders show a green **SHARED** badge. See [08 · File sharing](08-file-sharing.md).

## RAM, the boot USB and lbu

Alpine runs from RAM. The yellow notice says when the current folder is in RAM:

- In your **home folder**, files are lost at restart. Keep data on a disk (`/mnt/<disk>`) or the boot USB.
- In **system folders** such as `/etc`, changes are lost at restart unless saved to the boot USB. After changing configuration as root, save it over SSH:

  ```sh
  doas lbu status      # lists what changed
  doas lbu commit      # saves /etc (and other included paths) to the boot USB
  ```

## How it works

| Layer | What it does |
| --- | --- |
| Page | Paths are relative to `/`. In root mode it keeps a random token in memory only and sends it with each action. |
| Backend API | Passes each action to the system agent; with a token, to the root helper's routes with the token in a header. |
| System agent (root) | Starts a helper as the admin user (`valkyrie-agent files-worker`). Root mode: checks the password with PAM (5 tries per minute), issues the token (15 minutes idle, 1 hour maximum), starts a second helper as root (`files-worker-root`) and stops it again when root mode ends. Logs every root change. |
| Helpers | Resolve every path with `openat2` inside `/` (no `/proc` magic links), refuse to delete mounted file systems; the root helper also guards top-level folders and `/proc`, `/sys`, `/dev`. |

## Troubleshooting

| Problem | Check |
| --- | --- |
| *Permission denied* | You are not allowed as your user. Use **Open as root**, or change the owner over SSH. |
| *Root mode has ended* | It timed out or was locked. Open as root again; the last action was not done. |
| *Incorrect password, or too many attempts* | Use the admin user's Alpine password; after 5 tries wait a minute. |
| *holds a mounted file system* | Unmount the disk on the Disks page, then delete. |
| Only the home folder is shown, with a message about the core update | The server runs an older core: update it with the installer. |
| Anything else | `doas tail -n 50 /var/log/valkyrie-agent.log` |
