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

### Screenshots in the documentation

The pictures in [docs/images](images/) are made by [take_screenshots.py](../.github/screenshots/take_screenshots.py), on a development computer, against a **test** server that runs the latest code (install the current homepage there first):

```sh
pip install playwright pillow && python -m playwright install chromium
python .github/screenshots/take_screenshots.py --url https://valkyrie.local --user admin
```

It asks for the password, signs in, and shows example data (apps, VMs, monitors) through the real dashboard, so nothing from the test server's own disks, files or accounts appears. The account always shows as **admin**, and the script stops without saving if the real login name is visible on a page. Expected: five lines `wrote …/docs/images/<name>.png`. Open the pictures before committing them. Make them again whenever a pictured page changes.

### The film and the banner on the front page

The film ([valkyrie.mp4](images/valkyrie.mp4), 34 seconds) shows the same example data. Its picture is [film.html](../.github/video/film.html) and its music is made by [music.py](../.github/video/music.py): no recordings, samples or stock material. On a development computer, with ffmpeg and the Inter font installed:

```sh
pip install playwright pillow numpy scipy fonttools && python -m playwright install chromium
python .github/screenshots/take_screenshots.py --url https://valkyrie.local --user admin --film /tmp/film
python .github/video/render.py /tmp/film --work /tmp/film-check --still 6 11 15 19 33
python .github/video/render.py /tmp/film
```

The first run of `render.py` only saves single moments in `/tmp/film-check` to look at; the second takes a few minutes and writes `docs/images/valkyrie.mp4` and the moving preview `valkyrie-preview.webp`. Keep the film under 10 MB, GitHub's limit for a video added in its editor. GitHub does not play a video of this size from the repository, so the preview on the front page links to the copy that jsDelivr, a public mirror of GitHub repositories, serves; after a new film is pushed, the mirror can show the old one for some hours.

`python .github/video/banner.py` makes `docs/images/banner.svg`. Its words are drawn as shapes, so they look the same on every computer; change them in that script, not in the picture.

## By hand on the server

After an update, check SSH, the dashboard, files, the browser terminal and a small Compose project. Check that power actions ask for the password, without confirming a shutdown unless you mean to. Reboot once and confirm that every enabled service and your data come back. The installer runs the agent's tests on the server before switching to a new build, and the dashboard keeps the last working homepage if a new one fails its health check.

Not covered by any automated check: real KVM speed, Windows installs, PCI passthrough, Wi-Fi, a physical USB stick and your router — try those on your own hardware.
