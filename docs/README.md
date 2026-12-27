# Valkyrie documentation

[Home](../README.md)

Every guide is written for beginners: it says where each step runs (the dashboard, the server over SSH, or your own computer), gives exact commands to copy, shows what you should see, and says what survives a reboot.

## Set up

| Guide | What it covers |
| --- | --- |
| [01 · Install Alpine Linux in diskless mode](01-install-alpine.md) | Prepare the boot USB, network, SSH, admin access and saved settings. |
| [02 · The Valkyrie installer](02-installer.md) | One guided install of everything on a fresh diskless Alpine; re-run to add, update or repair. |
| [03 · Core services: system agent and Backend API](03-core-services.md) | What runs as root and what does not, install, verify and troubleshoot. |

## Use

| Guide | What it covers |
| --- | --- |
| [04 · The dashboard](04-dashboard.md) | Pages, live resources, automatic app cards and dashboard settings. |
| [05 · Sign-in, Docker apps, terminal and power](05-console-and-docker-apps.md) | HTTPS sign-in and sessions, installing Compose apps, containers, terminal, updates. |
| [06 · Docker Engine](06-docker.md) | Docker on diskless Alpine: what starts at boot and what survives a reboot. |
| [07 · Virtual machines](07-virtual-machines.md) | Windows and Linux VMs on QEMU/KVM: hardware, networking, firewall, passthrough, snapshots. |
| [08 · Disk management](08-disk-management.md) | Partitions, formatting, mounting, SMART and moving everything to a new disk — with safeguards. |
| [09 · File manager](09-file-manager.md) | Browse the whole server, upload and download, and the time-limited root mode. |
| [10 · File sharing (SMB)](10-file-sharing.md) | Shares for Windows, macOS, Linux and phones, with per-user access. |
| [11 · Watchdog](11-watchdog.md) | Monitors with no-code workflows for what happens on failure and on success. |

## Look after

| Guide | What it covers |
| --- | --- |
| [12 · Operations, troubleshooting and recovery](12-operations.md) | Check services, keep changes, update safely and recover from failures. |

## For developers

| Guide | What it covers |
| --- | --- |
| [13 · Backend API and session gateway (developers)](13-backend-api.md) | How the unprivileged API and the gateway work, and how to test them. |
| [14 · System agent (developers)](14-system-agent.md) | The privileged Go agent: its security boundary, layout, build and tests. |
| [15 · Testing and checks (developers)](15-testing.md) | The test suites, the diskless Alpine install-and-reboot check in CI, and what to check by hand. |

For people and AI assistants changing the code, the rules are in [AGENTS.md](../AGENTS.md).
