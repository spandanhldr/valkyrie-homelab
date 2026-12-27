# 13 · Backend API and session gateway (developers)

[Home](../README.md) · [All guides](README.md) · [← Operations, troubleshooting and recovery](12-operations.md) · [System agent (developers) →](14-system-agent.md)

The unprivileged middle layer of Valkyrie. The browser calls this API (through the HTTPS session gateway); the API asks the [system agent](14-system-agent.md) to do host operations. Django in [homepage/](../homepage) only serves pages.

## Source layout

| Path | Purpose |
| --- | --- |
| `backend.py` | Entry point (`python3 backend.py`), serves `valkyrie_api` on `/run/valkyrie-api/api.sock` |
| `valkyrie_api/main.py` | FastAPI routes under `/v1/`: health, metrics, overview, Docker (containers: details, logs, actions, edit, remove), disks, Compose (install, status, storage, saved projects and bulk delete, ports in use), apps, files, shares, VMs (power, hardware, XML, firewall, snapshots, clone, media, jobs, console websocket), terminal websocket, power, updates (status, check, install, schedules), notifications, server details for the Overview cards (`/v1/system/details?part=`), disk moves (`/v1/migrate`, `plan`, `start`, `delete-old`); `/internal/verify` for the gateway |
| `valkyrie_api/agent.py` | Client for the agent's Unix socket (JSON calls and streaming) |
| `valkyrie_api/metrics.py` | CPU, GPU, RAM, storage and network sampling |
| `valkyrie_api/discovery.py`, `apps.py` | App discovery (local ports, containers, VM forwards) and app cards (names, logos, hidden) |
| `valkyrie_api/settings.py` | Paths, overridable with `VALKYRIE_*` environment variables for tests |
| `gateway/portal.py`, `portal-login.html` | HTTPS session gateway behind nginx (root): sign-in, sessions, pages from Django, streaming API proxy and websocket relay |
| `authentication/auth.py` | Fixed-account PAM helper, run only by the agent |
| `tests/`, `gateway/test_portal.py` | Tests |

## Security and runtime

- The API runs as the dedicated non-login user `valapi` (not in the `docker` group) and listens only on `/run/valkyrie-api/api.sock` (0600). It never runs as root and has no TCP listener.
- It cannot change the host: it can only call the agent's fixed routes. Dangerous routes (power, Compose install) carry the password to the agent, which checks it. The API stores no passwords or session tokens.
- File downloads need a single-use ticket that expires after 30 seconds; previews are served inline only for images, video and audio (never SVG).
- The gateway owns browser sessions (cookie plus per-tab proof), checks `Origin` on changes, forwards only `/__valkyrie/api/v1/…` with a short header allowlist, never forwards `/internal/…`, and fails closed if the API is down.

## Develop and test

**On a development computer** (Linux or macOS; WSL on Windows), from the repository root, with Python 3.12 or newer:

```sh
cd backend
python3 -m venv .venv
. .venv/bin/activate
python -m pip install -r requirements-dev.txt
python -m unittest discover -s tests -v
(cd gateway && python -m unittest -v test_portal)
```

Expected: `OK` for both (the Unix socket test is skipped as root). The tests use a fake agent; no real PAM, Docker or host change. The [Backend API workflow](../.github/workflows/backend.yml) runs them, checks the installer scripts and resolves the core packages on Alpine. On the server, Python packages come from Alpine (`apk`), never pip.

## Install or upgrade on Alpine

Choose **core** (API and agent) and **console** (gateway) in the [installer](02-installer.md), with `alpine/`, `backend/` and `system-agent/` from the same revision. Details and verification: [Core services: system agent and Backend API](03-core-services.md).

### Watchdog

`GET /v1/watchdog` returns the monitors (without SMB passwords, webhook addresses, email passwords or HTTP Authorization values; `has_secret` marks a saved one), counts and recent activity. `GET /v1/watchdog/targets` lists projects, containers, VMs, services, disks and mounts for the editor. `GET /v1/watchdog/history?id=<id>&range=24h|7d` returns uptime and response-time points and the monitor's events. `POST /v1/watchdog/check` `{"id"}` requests an immediate check. `POST /v1/watchdog/save` `{"monitor","old","password"}` (a monitor includes its workflow: `flow` with `nodes` and `edges`), `/v1/watchdog/test` `{"monitor","node","password"}` (runs the check once, or with `node` one action step of the workflow), `/v1/watchdog/run` `{"id","branch":"up"|"down","password"}` (runs a saved branch now), `/v1/watchdog/delete` and `/v1/watchdog/unmount` `{"id","password"}` require the administrator password, verified by the agent. The history response also lists the last 20 workflow `runs` with their steps. See [the Watchdog guide](11-watchdog.md).
