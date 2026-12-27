# 15 · Testing and checks (developers)

[Home](../README.md) · [All guides](README.md) · [← System agent (developers)](14-system-agent.md)

How Valkyrie is tested before it reaches your server, and what to check by hand. The rules every change must follow are in [AGENTS.md](../AGENTS.md).

## Before you change anything

- Back up the boot USB and important application data.
- Read the relevant guide and know which files live in RAM and which are kept on the USB or a disk.
- Keep credentials, private keys, Compose secrets, backups and runtime data out of Git.
- Update the guide in `docs/` that covers the change in the same commit.

## Test suites

| Part | Run on a development computer, from the repository root | Guide |
| --- | --- | --- |
| System agent (Go) | `cd system-agent && go vet ./... && go test -race ./...` | [14 · System agent](14-system-agent.md) |
| Backend API and gateway | `cd backend && python -m unittest discover -s tests -v` | [13 · Backend API](13-backend-api.md) |
| Dashboard pages | `cd homepage && python -m pytest -q test_homepage.py` | [04 · The dashboard](04-dashboard.md) |
| Dashboard in a real browser | `cd homepage && VALKYRIE_TEST_BROWSER=1 python -m unittest test_watchdog_browser` (needs Playwright and Chromium) | |

Expected: every suite passes. They use fakes (no real PAM, Docker, QEMU or network) and never change the computer they run on.

## Automated checks on Alpine

Every push to `master`, every pull request and once a week (Monday 03:17 UTC, to catch changes in Alpine's own packages) GitHub runs the **Alpine 3.25** workflow ([alpine.yml](../.github/workflows/alpine.yml)):

| Job | What it proves |
| --- | --- |
| Tests on Alpine packages | The agent builds with Alpine's Go exactly as the installer builds it, and every Go, Backend API, gateway and homepage test passes with Alpine's Python, FastAPI, aiohttp and Django (apk, never pip). Installer scripts pass BusyBox `sh -n` and shellcheck. Script: [.github/alpine/unit.sh](../.github/alpine/unit.sh) |
| Diskless boot, install and reboot | A QEMU/KVM machine boots the official Alpine ISO (checksum checked) from a virtual FAT USB stick and runs `setup-alpine` diskless (configuration and package cache on the USB, user `admin`). After a reboot, the one-line installer `get.sh` installs this exact commit with every component. Through the dashboard's HTTPS sign-in it then formats and mounts a data disk, installs a Compose project with *Start again after a reboot*, creates a share user and share (checked with Samba) and creates, starts and stops a VM. After another reboot it checks that the services, the mount, the Compose project (images pulled again into RAM), the share, the share user and the VM all came back, then deletes the VM. Scripts: [.github/alpine/diskless.py](../.github/alpine/diskless.py), [.github/alpine/verify.py](../.github/alpine/verify.py) |

A failed run shows the serial console in the job log; the full console is kept as the *serial-console* artifact for 14 days. Start a run by hand from the repository's **Actions** tab → *Alpine 3.25* → **Run workflow**.

### By hand on the server

## By hand on the server

After an update, check SSH, the dashboard, files, the browser terminal and a small Compose project. Check that power actions ask for the password, without confirming a shutdown unless you mean to. Reboot once and confirm that every enabled service and your data come back. The installer runs the agent's tests on the server before switching to a new build, and the dashboard keeps the last working homepage if a new one fails its health check.

Not covered by any automated check: real KVM speed, Windows installs, PCI passthrough, Wi-Fi, a physical USB stick and your router — try those on your own hardware.
