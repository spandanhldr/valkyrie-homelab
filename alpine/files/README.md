# File manager

[Home](../../README.md) · [Installer](../README.md)

A browser file manager in the dashboard sidebar (**Files**, `https://<hostname>.local/#files`, or directly `https://<hostname>.local:9447/`). It shows the admin user's **home folder** with the same permissions as an SFTP login.

- Browse folders, sort by name, size or date, filter, show hidden files.
- **Upload by drag and drop**: drag files *or whole folders* from your computer anywhere onto the page; the folder structure is recreated. The **Upload files** and **Upload folder** buttons do the same. A panel shows progress per file and in total; uploads can be cancelled.
- If an item already exists you choose **Replace** (files are overwritten, folders merged) or **Skip**.
- New folder, rename (<kbd>F2</kbd>), delete (<kbd>Delete</kbd>, permanent, after confirmation), select several with <kbd>Shift</kbd>/<kbd>Ctrl</kbd>-click or the checkboxes.
- **Move**: drag items onto a folder in the list or onto a part of the path at the top.
- **Download** files, or folders as a `.zip`; preview text files, images, audio and video.

## Install

The file manager is the installer component `files`; it needs the secure console. **On the server, over SSH**, with the current `alpine/` folder copied over:

```sh
doas sh ~/alpine/install.sh
```

Answer `y` to **files**. Expected result: `doas rc-service valkyrie-files status` shows *started* and the dashboard sidebar has **Files**. Unlock it with the admin user's Alpine password; it stays unlocked in that browser tab for 30 minutes.

## Important: the home folder is in RAM

On a diskless Valkyrie the home folder lives in RAM, like the rest of the operating system. **Files you put there are lost when the server restarts.** The file manager shows a yellow warning when the folder you are viewing is in RAM. Use it for temporary files (for example staging an ISO before moving it with `doas mv`), and keep files you need on the SSD.

## Security model

- Trusted service installed only by the installer, never by homepage CI/CD; every session starts with the Alpine password.
- **Runs as the admin user, not root.** It starts as root only to load the TLS certificate and to start a tiny helper whose single job is checking the password with PAM (rate-limited to five failures a minute). The web server then permanently switches to the admin user, so it can do exactly what an SFTP login can and no more.
- All paths are confined to the home folder: `..`, absolute paths and symbolic links that lead outside home are refused, including during folder uploads.
- Downloads use single-use links valid for 30 seconds; the session token is never put in a URL.
- Requests must come from the server's own address (`Host` and `Origin` checks); the page may only be framed by the dashboard.

## Troubleshooting

| Problem | Check |
| --- | --- |
| Sidebar page empty | `doas rc-service valkyrie-files status`, `doas tail /var/log/valkyrie-files.log`. A console installed before the file manager existed is refreshed automatically when you install `files`. |
| "Permission denied" | The admin user cannot write there (for example a root-owned folder you linked into home). |
| "Not enough space" | Home is in RAM: free memory limits uploads. Delete files or stop VMs/containers. |
| Upload says "Already exists" | Upload again and choose **Replace**, or rename the file first. |
| Files gone after reboot | Expected for a RAM home folder; see above. |

Unit tests (development machine): `cd alpine/files && python3 -m unittest test_fmd`.
