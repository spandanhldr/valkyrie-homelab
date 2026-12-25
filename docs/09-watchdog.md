# 09 · Watchdog and dependent Docker projects

[Home](../README.md) · [Previous: File sharing](08-file-sharing.md)

The Watchdog page at `https://valkyrie.local/#watchdog` monitors services independently of your browser. Checks run in the local system agent and survive reboots. Rules are **monitor only** or manage one saved persistent Compose project. No arbitrary scripts or commands are allowed.

## Install or update

On **Valkyrie, over SSH**, fetch the latest source with the existing installer:

```sh
wget -qO- https://raw.githubusercontent.com/spandanhldr/valkyrie-homelab/master/get.sh | doas sh
```

Select the **Core** and **Homepage** updates. Core installs `cifs-utils` and `samba-client` from Alpine stable repositories; the kernel must have CIFS support. Verify on Valkyrie:

```sh
doas rc-service valkyrie-agent status
doas rc-service valkyrie-api status
command -v mount.cifs
command -v smbclient
```

Expected: both services started and both commands present. Sign in from your client browser, open **Watchdog** in the sidebar and see the empty state or saved rules. The page refreshes every four seconds; checks run at the configured interval even if the browser is closed.

## Configure a rule

Select **New watchdog**, give it a display name and a unique lower-case rule ID, then choose one dependency:

| Type | Healthy when | Recovery |
| --- | --- | --- |
| SMB share | TCP 445 answers, authenticated SMB3 directory listing succeeds, and the CIFS mount is present and accessible | Automatically mounts at `/mnt/valkyrie-network/<rule ID>` when absent; never hides a nonempty local directory or forcibly unmounts a share |
| TCP | A TCP connection to the entered host and port opens | Monitor only, or guard a saved Compose project |
| HTTP / HTTPS | GET returns HTTP 2xx with no redirects; TLS certificates are verified | Monitor only, or guard a saved Compose project |
| Existing filesystem mount | The exact host path is mounted and readable | Monitor only, or guard a saved Compose project; mount the filesystem separately |

The default check interval is 30 seconds (10–3600 allowed). The agent reports dependency status, check timestamp, action, and recent activity. The bell notifies when dependencies become unavailable and recover. Use **Check now** to request an immediate check, **Edit** to change the rule, **Pause** for maintenance (stops a guarded project), **Resume** to resume, and **Delete** to release a project from watchdog control. For automatic SMB mounts, pause and stop all consumers before using **Unmount** or changing the connection. An unmount is never forced.

## Example: Jellyfin with storage in a Windows VM

1. On the Windows VM, create an SMB share (e.g. `Media`) and a dedicated password-protected Windows user with read-only share and NTFS permissions. Give the VM a stable reachable IPv4 address or hostname; enable Windows File and Printer Sharing on the trusted network. Enable the VM's disk-backed Autostart in Valkyrie. Do not open SMB to the internet.
2. In Valkyrie's **Watchdog**, create an SMB rule, e.g. name `Windows media`, ID `media`, server `192.168.1.50` (**example only; use your VM address**), share `Media`, Windows username and password, UID/GID 1000 (adjust for your container), read-only checked. Select **Monitor only** initially and save with your Valkyrie administrator password.
3. Wait for Healthy and Mounted. Copy the displayed host mount path `/mnt/valkyrie-network/media`. Verify over SSH if needed:

   ```sh
   doas grep ' /mnt/valkyrie-network/media ' /proc/mounts
   doas ls /mnt/valkyrie-network/media
   ```

   Expected: a `cifs` mount and the media files. If it fails, check VM IP, Windows permissions/firewall, kernel CIFS and the Watchdog error. Do not deploy against an empty mount folder.
4. Deploy Jellyfin to a persistent SSD using the Docker installer. Set the host folder to `/mnt/valkyrie-network/media`, the container directory to `/media`, and read-only checked. Leave `/config` on the SSD and keep `/dev/dri:/dev/dri` for AMD VA-API.
5. Edit the SMB watchdog and choose the existing Jellyfin saved project as its recovery target. Save. The agent disables existing Docker auto-restart policies and skips ordinary Compose restore for the guarded project; subsequent guarded Compose starts use a generated `restart: "no"` override without changing the saved YAML.
6. Test with a noncritical library: stop the Windows VM or its SMB service. After the check runs Jellyfin should stop and the rule read Unavailable. Start Windows again; after a successful SMB check Jellyfin should start. Test a full reboot only after confirming the usual Windows VM autostart configuration.

## What is tested

The [Alpine workflow](../.github/workflows/alpine.yml) runs this on a real diskless Alpine server after a reboot: an SMB rule guarding a Compose project, using the server's own Samba share. It checks the CIFS mount and the files read through it, that the password is never returned, and that Docker's restart policy is off. It then stops Samba and checks that the project stops, that a manual start is refused and that a notification is shown. It starts Samba and checks that the Watchdog starts the project again. Finally it checks that an unmount is refused while the rule is active and that a delete is refused while the share is mounted, then pauses, unmounts and deletes the rule. Unit tests cover validation, the password never being returned, start and stop decisions, and that slow checks block nothing. A Windows VM as the SMB server still needs a check on your server.

## Behavior and limitations

- Guarding is at the **saved Compose project** level, not arbitrary host services or individual unmanaged containers. One rule per target is allowed; create separate rules for separate projects. Monitor-only rules can be used without Docker. Do not use the guarded application's own HTTP endpoint as its dependency (it would never start).
- The watchdog stops active containers when a dependency is unavailable or paused. Once healthy, it starts the project if none of its containers are active. It does not replace Docker's service-level healthchecks or repair a partial multi-container failure. Images may need pulling after a diskless reboot. A normal Compose restore for *unguarded* projects runs first.
- Every rule is checked on its own: a slow or hanging dependency (up to 20 seconds per check) never delays the other rules, and editing, pausing or deleting rules does not wait for checks. A check result for a rule changed in the meantime is discarded; starting and stopping projects and mounting shares stay one at a time.
- SMB shares are mounted with the kernel's default caching (`cache=strict`, coherent with other SMB clients), which streams large media files much faster than `cache=none`. Whether the share is reachable is decided by the authenticated listing, not by cached data. A share mounted by an earlier version keeps `cache=none` until you pause the rule, unmount it and resume (check with `grep valkyrie-network /proc/mounts`).
- There is a polling window between an outage and detection; a stuck kernel CIFS operation or Docker daemon may delay recovery. Existing CIFS mounts are allowed to reconnect; automatic forced unmount is deliberately avoided. Disable Jellyfin's automatic **Clean up collections and playlists** task as another safeguard. Back up its database and playlists.
- The rule uses the exact stored project and storage. Detach the guard (edit to Monitor only) before moving the project's disk; attach again afterwards. Direct administrative Docker commands or container edits can bypass watchdog policy; pause the rule before maintenance and avoid changing restart policies manually.
- SMB credentials are stored in the root-only `/etc/valkyrie-agent/watchdog.json` (mode 0600) and saved by `lbu commit`. They are not returned by the API or stored in the Git repository. The boot USB and its backup contain these secrets; protect them like other system credentials. Share access uses a temporary root-only credential file under `/run`. Activity is in memory for the session and transitions are logged to `/var/log/valkyrie-agent.log`; settings, not the activity buffer, persist.

Troubleshooting over SSH:

```sh
doas tail -n 80 /var/log/valkyrie-agent.log
doas docker compose ls -a
doas lbu status
```

If saving reports that `lbu commit` failed, fix the boot USB and run `doas lbu commit`. Do not reboot with unsaved rules. To change an SMB connection, pause, wait for the project to stop, stop other consumers, unmount via Watchdog and then edit the connection or delete the old rule.
