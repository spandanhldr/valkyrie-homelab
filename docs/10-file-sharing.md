# 10 · File sharing (SMB)

[Home](../README.md) · [All guides](README.md) · [← File manager](09-file-manager.md) · [Watchdog →](11-watchdog.md)

The **Shares** page (`https://<hostname>.local/#shares`) shares folders with other computers on your home network over **SMB**, the same protocol Windows, macOS, Linux, Android and iOS file apps use. Each share has its own users and passwords, separate from your admin account.

## 1. Install the shares component

Run once over SSH, on the server. The installer needs the **core** component (it adds it if it is missing).

```sh
wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
```

In the component list, tick **shares**. If core, homepage and console are already installed from an older revision, also tick their *update* line in the same run: the Shares page and the Backend API routes come with them.

Or, with a copy of the repository already on the server:

```sh
doas sh /tmp/valkyrie-source/alpine/install.sh
```

What it does ([alpine/shares/setup.sh](../alpine/shares/setup.sh)):

- installs `samba` and `samba-common-tools` (cached on the boot USB so they come back after a reboot);
- creates the `valshare` group that holds share users;
- runs only `smbd` (no NetBIOS, no `nmbd`), and announces the server to Macs with Avahi (`_smb._tcp`);
- saves the Samba password database (`/var/lib/samba/private`) with `lbu`.

Samba stays **stopped** until you create the first share, and stops again when the last share is deleted.

Check it worked:

```sh
which smbd testparm smbstatus        # all three print a path
getent group valshare                # valshare:x:…
grep samba /etc/conf.d/samba         # daemon_list="smbd"
```

## 2. Create a share user

On **Shares**, choose **New share user**:

| Field | Example | Notes |
| --- | --- | --- |
| User name | `family` | Lowercase letters, digits, `-` or `_`. |
| Share password | at least 8 characters | Typed on the other computers when they connect. |
| Your password | the admin user's Alpine password | Confirms the change. |

A share user is a Linux account with no home, no shell and no password of its own: it **cannot sign in** to the server over SSH or the dashboard. It only exists so Samba can check its share password.

**Change password** and **Delete** are in the user list. A user that is the only person on a share cannot be deleted; give someone else access or delete the share first. Deleting a user never touches files.

## 3. Share a folder

Either:

- in **Files**, right-click a folder → **Share on the network…** (or right-click empty space → **Share this folder on the network…**), or
- on **Shares**, choose **New share** and type the folder.

| Field | Example | Notes |
| --- | --- | --- |
| Share name | `media` | What people type after the server name. Up to 32 characters: letters, digits, space, `_ . -`. |
| Folder | `/mnt/ssd/media` | Must already exist. Only folders **below `/mnt`** (your data disks) or in **your home folder**. |
| Description | `Films and music` | Optional. |
| Who may connect | `family` → *Read & write* | Per user: *No access*, *Read-only*, *Read & write*. |
| Guests may read | off | Anyone on the LAN can open and copy the files, with no password. Never write access. |
| Hidden | off | Not listed when someone browses the server; open it by its address. |

Shared folders get a green **SHARED** badge in Files. **Open in Files** on a share card jumps to its folder.

> [!NOTE]
> Your home folder is in RAM on diskless Alpine: files written there over the network are lost at restart. Share folders on a data disk.

## 4. Connect from another computer

Each share card shows its addresses with a **Copy** button. With the hostname `valkyrie`:

| On | Do |
| --- | --- |
| Windows | File Explorer address bar: `\\valkyrie.local\media`. To keep it: right-click **This PC** → **Map network drive**. |
| macOS | Finder → **Go → Connect to Server** (⌘K): `smb://valkyrie.local/media`. The server also appears under **Network**. |
| Linux | File manager address bar: `smb://valkyrie.local/media`, or `smbclient //valkyrie.local/media -U family`. |
| Android / iOS | Any SMB-capable file app (iOS Files → **Connect to Server**) with `smb://valkyrie.local/media`. |

Sign in with the **share user** and its share password, not your admin account. If `.local` names do not resolve on a device, use the current IP from your router instead (for example `\\192.168.1.100\media`).

Check from a Linux machine on the LAN:

```sh
smbclient -L valkyrie.local -U family                       # lists the shares family may see
smbclient //valkyrie.local/media -U family -c 'ls'          # lists the folder
```

## 5. Overview and live status

- **Shares** lists every share, its users and access, how many computers are connected, and a **Connected now** table (share, user, computer, SMB version).
- The **Overview** shows a *Shares* panel next to VMs and containers whenever at least one share exists, with connection counts. It refreshes about every 15 seconds.

## Security

| Rule | Why |
| --- | --- |
| Only your LAN may connect | `hosts allow` is the server's current LAN subnet, the IPv6 networks on the same interface (link-local `fe80::/10` and the router's prefixes) plus `127.0.0.1 ::1`; `hosts deny` is every other IPv4 and IPv6 address (`0.0.0.0/0 ::/0`: before, any IPv6 client was let in). The agent refreshes the managed Samba ACL when the subnet changes; with no LAN address it allows localhost only. Never forward port 445 from the Internet. |
| SMB 2.1 or newer only, port 445 only | SMB1 and NetBIOS (137–139) are off. |
| Links are not followed | `follow symlinks = no`, `wide links = no`: a share cannot reach outside its folder. A symlinked share folder is refused. |
| Files belong to your admin user | Every share uses `force user` = your admin user, so files written over the network stay yours in Files and over SSH. Share users still only get the access you chose. |
| Users only see their shares | `access based share enum = yes`. |
| Changes need your password | Every create, edit or delete asks for the admin password (5 tries a minute). |
| The config is checked first | The agent writes `smb.conf` to a temporary file and runs `testparm`; a bad config never replaces the running one. |

## How it works

| Layer | What it does |
| --- | --- |
| Dashboard [`views/shares.html`](../homepage/templates/views/shares.html) | The page. Calls `/__valkyrie/api/v1/shares…` with the tab's session. |
| Backend API [`main.py`](../backend/valkyrie_api/main.py) | `GET /v1/shares`, `POST /v1/shares/save`, `/delete`, `/users`: checks the shape and forwards to the agent. Keeps a short summary (names, paths, counts; no user names) for the Overview. |
| System agent [`internal/shares`](../system-agent/internal/shares/shares.go) | Root. Owns `/etc/valkyrie-shares/shares.json` (the source of truth), generates `/etc/samba/smb.conf`, creates share users (`adduser`, `addgroup … valshare`, `smbpasswd -a -s`), starts, reloads or stops `samba`, and runs `lbu commit`. |

Do not edit `/etc/samba/smb.conf` by hand: the agent rewrites it on every change. Change shares on the page instead.

## Troubleshooting

| Problem | Check |
| --- | --- |
| *File sharing is not installed on this server yet* | Run the installer and tick **shares** (step 1). |
| The page says it needs the latest core update | Re-run the installer and tick the *update* line for **core** (and homepage). |
| Windows says the password is wrong | Use the share user, not the admin. On Windows you may need to type it as `valkyrie\family`. Reset it with **Change password**. |
| Windows cannot find `\\valkyrie.local` | Try `\\192.168.1.100\media`. Windows needs no SMB1 or "network discovery" for a typed address. |
| A device outside your LAN subnet cannot connect | By design. Connect it to the home network (or a VPN that gives it a LAN address). |
| Samba state | `doas rc-service samba status`, `doas smbstatus`, `doas testparm -s` (shows the generated config), log `/var/log/samba/`. |
| Shares are gone after a reboot | The agent saves with `lbu commit`. Check `doas lbu status` is empty and that `/etc/valkyrie-shares` and `/var/lib/samba/private` are in `doas lbu include -l` or under `/etc`. |
