# 14 · System agent (developers)

[Home](../README.md) · [All guides](README.md) · [← Backend API and session gateway (developers)](13-backend-api.md) · [Testing and checks (developers) →](15-testing.md)

The privileged layer of Valkyrie: a Go program (standard library only) that runs as root and does only explicitly permitted operations for the [Backend API](13-backend-api.md).

## What it does

| Area | Operations |
| --- | --- |
| Sign-in | PAM password check through `/etc/valkyrie-install/auth.py` (5 tries per minute) |
| Docker | Sanitized container inventory and stats; per container: details, logs, start/stop/restart/kill/pause/resume, edit (rebuilds the container with the new settings, restoring the old one on failure) and remove. Edit and remove need the password |
| Compose | Install a validated project to RAM, USB or a data disk; list saved projects with their containers; start, stop, remove containers, delete one or several (optionally with their volumes and images), set the restore flag; at start, wait for Docker and restore marked projects (with retries) |
| Files | List, read, upload, rename, move, copy, delete, zip anywhere on the server, done by a helper process running as the admin user (normal permissions). Root mode: password check, a token valid for 15 minutes idle / 1 hour, a second helper running as root only meanwhile; top-level folders and `/proc`, `/sys`, `/dev` guarded; every root change logged ([guide](09-file-manager.md)) |
| Terminal | A pseudo-terminal with `tmux new-session -A -s <session>` as the admin user (default `valkyrie`); list, create, rename and end that user's tmux sessions (tabs) |
| VMs | libvirt domains via `virsh` (QEMU runs as `qemu`): create, power, hardware editor applied to the domain XML (unmanaged XML kept), password-checked XML editor, nwfilter firewall, external snapshots (copies kept with the VM, restored at boot), clone, NAT network with port forwards (`VKVM-*` iptables chains), routed taps, PCI/USB device lists; ISOs on disks, RAM or the boot USB (remounted writable only while an ISO is written, files `0644` there so QEMU can read them) and moved between them in the background; console relay to libvirt's VNC socket. VMs keep running when the agent restarts |
| Disk moves | Moves everything on one data disk to another (`internal/migrate`): plan, stop what uses it, `rsync -aHAXS`, verify (optionally every byte), rewrite paths in saved Compose projects, VM folders (domain XML, snapshot XML, qcow2 backing paths with `qemu-img rebase -u`) and `shares.json`, put the old data aside in `valkyrie-old-<time>`, redefine VMs, start everything again. Undone completely if anything fails before the end; a partial copy is removed at the next start. History and old copies in `/etc/valkyrie-agent/migrations.json`. Needs the password |
| Disks | List disks from sysfs and blkid; partition tables, partitions, filesystems, resize, labels, checks, mounts kept at boot, SMART. Protected: the boot disk and disks in use by the system. Changes need the password; destructive ones also the disk name ([guide](08-disk-management.md)) |
| Shares | Samba shares from `/etc/valkyrie-shares/shares.json`: generates `/etc/samba/smb.conf` (checked with `testparm` first), share users (`valshare` group, `smbpasswd`), starts/reloads/stops `samba`, `lbu commit`; status from `smbstatus --json`. Every change needs the admin password. Folders only below `/mnt` or in the admin's home, no symlinks |
| Watchdog | Monitors (HTTP, TCP, ping, DNS, container, VM, service, free space, SMART, mount, SMB, custom command as the admin account) with thresholds, each with a workflow (nodes and wires, validated: no circles) run on failure and on success: bell, webhooks (ntfy, Discord, Slack, Telegram, Gotify, JSON), HTTP requests, SMTP email, commands as the admin account, start/stop/restart of containers, projects, VMs and services, wait, if, limit, repeat; runs cancelled by newer changes, the last 20 kept per monitor; guards that keep projects, containers and VMs stopped while a dependency is down (Compose restore, Docker start and VM autostart wait for them); SMB mounts under `/mnt/valkyrie-network`; 7-day history in RAM and on the boot USB. Root-only configuration with lbu; changes password-checked ([guide](11-watchdog.md)) |
| Updates | `apk update`, `apk upgrade --simulate`; security fixes from Alpine's secdb (matched by origin package, versions compared with `apk version -t`); installs security-only or all updates except the kernel (`apk upgrade <packages>`), `apk cache clean`, `lbu commit`; schedules for updating and for rebooting (checked every 30 s, in the server's time zone, no catch-up after more than an hour); reboot through the power controller. Settings and history in `/etc/valkyrie-agent/updates*.json`. Installing and saving schedules need the admin password |
| Notifications | `/etc/valkyrie-agent/notifications.json` (at most 200): updates, Compose restores at boot, VM autostart failures; read, delete, clear |
| Server details | `GET /v1/system/details?part=cpu|memory|storage|gpu|network`, read-only, for the Overview cards: per-core use and clocks, load, temperatures (hwmon), `/proc/meminfo` breakdown and RAM disks, mounts, per-disk speed, IOPS and busy time (`/proc/diskstats`), GPU load, VRAM, clocks, power and per-process VRAM/engine time (`/proc/<pid>/fdinfo` drm-* lines), interfaces, per-container traffic (each container's network namespace), TCP states, listening sockets and connections per process. Processes are grouped as Docker container (cgroup → container ID → name), VM (QEMU's `-name guest=`), Valkyrie, Docker engine, Libvirt, Kernel or System. Rates compare two readings (the previous request within 15 s, otherwise 0.5 s apart). Needs root because other users' I/O counters, file descriptors and fdinfo are private |
| Memory modules | `GET /v1/system/memory`, read-only: slot, type, size and configured speed of each module, from the firmware's SMBIOS table (`/sys/firmware/dmi/tables/DMI`, readable by root only; serial numbers are not returned) |
| Power | Reboot and power-off, after a password check, never during a Compose install |
| Homepage | Runs the release on the boot USB as `valhome` on `127.0.0.1:80`; takes a new one from `incoming.zip` (left by the installer), health-checks it, keeps the previous one if it fails; keeps two releases on the USB. Downloads nothing |

## Security boundary

- Socket `/run/valkyrie-agent/agent.sock` (0660, root:valapi); each connection's user is checked with `SO_PEERCRED`. Routes are registered per role: the API user gets the dashboard routes; root (for local checks) gets only health.
- Fixed routes, no query strings unless allowed, JSON bodies with unknown fields refused. No shell endpoint, no generic Docker or HTTP forwarding.
- Files resolve every path with `openat2` inside `/` (`RESOLVE_IN_ROOT`, no `/proc` magic links). The normal helper runs as the admin user, so the kernel's permissions apply. The root helper exists only while root mode is unlocked with the password, refuses changes to top-level folders and `/proc`, `/sys`, `/dev`, and every change it makes is logged. Neither deletes a folder that holds a mounted file system.
- Never expose the socket over TCP. The agent is never installed or updated by the homepage release branch.

## Source layout

| Path | Purpose |
| --- | --- |
| `cmd/valkyrie-agent/` | Program: routes (`main.go`), VMs (`vms.go`), terminal (`terminal.go`) |
| `internal/rpc`, `peer`, `auth` | HTTP over the Unix socket, peer check, PAM |
| `internal/docker`, `compose`, `power`, `state` | Docker, Compose, power, state saved to the USB |
| `internal/files`, `terminal`, `vm`, `shares`, `launcher` | Files, terminal, VMs, SMB shares, homepage launcher |
| `internal/updates`, `notify` | Alpine updates and their schedules; dashboard notifications |
| `internal/migrate` | Moving a data disk |
| `internal/sysinfo` | Live details behind the Overview cards (processes, memory, disks, GPU, network) |

## Build and test

**On a Linux development computer**, from the repository root, with Go 1.23 or newer:

```sh
cd system-agent
export CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off
go test ./...
go vet ./...
go build -trimpath -ldflags='-s -w' -o /tmp/valkyrie-agent ./cmd/valkyrie-agent
```

Expected: every package `ok`. Tests use temporary folders and fakes, not real PAM, Docker or QEMU. Never run a development build as root on the production server. The [System Agent workflow](../.github/workflows/system-agent.yml) builds and tests it and publishes nothing.

## Install or upgrade on Alpine

Choose **core** in the [installer](02-installer.md). It builds the agent on the server from the copied source after running the tests, installs `/etc/valkyrie-agent/agent` and saves it to the boot USB. Check with `doas rc-service valkyrie-agent status`. Details: [Core services: system agent and Backend API](03-core-services.md).
