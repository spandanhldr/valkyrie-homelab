# Valkyrie Backend API

[Home](../README.md) · [System Agent](../system-agent/README.md) · [Install on Alpine](../alpine/services/README.md)

An independent, unprivileged Python/FastAPI backend. Django remains the homepage frontend. This service samples system resources, reads Docker inventory through the Go agent, and relays internal password verification to the agent. The trusted HTTPS gateway owns browser sessions and origin proof checks. Trusted host application sources are also grouped here by purpose. They are independently installed and run with their existing service identities, not imported into the unprivileged FastAPI process. Fixed power execution has moved to the Go agent when both console and API are upgraded; other privileged operations retain their existing services.

## Source layout

| Path | Purpose |
| --- | --- |
| `backend.py` | FastAPI application, versioned read endpoints and internal PAM verification bridge |
| `metrics.py` | CPU, GPU, RAM, storage and network sampling |
| `requirements.txt` | Runtime dependencies for development/CI |
| `requirements-dev.txt` | Test dependencies |
| `tests/` | API contract, outage and Unix socket tests |
| `authentication/` | Fixed-account PAM helper |
| `gateway/` | Trusted HTTPS login, session/terminal bridge and installed login pages |
| `launcher/` | Root-owned deployment launcher, metadata and pinned GitHub host key; starts Django as an unprivileged account |
| `docker/` | Trusted Compose installer, restore, password-confirmed power UI and agent client |
| `files/` | Home-scoped file service, recovery UI and trusted authentication shell |
| `terminal/` | Native terminal connector and tests |
| `virtualization/` | QEMU/KVM manager and recovery/management UI |

## Security and runtime

The installed service runs as dedicated non-login user `valapi`, not in the Docker group. It listens solely on `/run/valkyrie-api/api.sock` (0600), with a protected parent directory. The HTTPS gateway forwards only explicitly allowed authenticated dashboard reads; the password verification route is not browser-accessible. No passwords or session tokens are persisted by this backend. An enabled agent outage fails authentication closed.

Keep the private socket and endpoint contract aligned with [the independent Go agent](../system-agent/README.md). Do not add a TCP listener or a generic agent proxy. Never run the FastAPI process as root. The agent rejects power requests from its UID, even if forged HTTP headers claim root. Trusted legacy scripts preserve their existing permission boundaries; the homepage CI/CD cannot install them.

## Develop and test

**On a development computer**, from the repository root, using Python 3.12 or newer:

```sh
cd backend
python -m venv .venv
```

Activate the environment:

- Linux/macOS: `source .venv/bin/activate`
- Windows PowerShell: `.\.venv\Scripts\Activate.ps1`

Then:

```sh
python -m pip install -r requirements-dev.txt
python -m unittest discover -s tests -v
```

Other backend components can be tested separately (from the repository root, with the environment active and Node.js installed):

```sh
python -m pip install aiohttp
(cd backend/gateway && python -m unittest -v test_portal && node --test test_portal_client.js)
(cd backend/docker && python -m unittest -v test_controls)
(cd backend/files && python -m unittest -v test_fmd && node --test test_ui.js test_shell.js)
(cd backend/virtualization && python -m unittest -v test_vmd)
(cd backend/terminal && python -m unittest -v test_terminal_connector)
sh alpine/services/test-source-layout.sh
```

These commands are for a Linux/macOS shell; on Windows, run each test from its listed directory or use WSL.

The API tests use mocked agent calls. The live Unix socket test needs a non-root Linux/Unix environment; it is skipped when the environment prohibits Unix sockets. No real host login or Docker operation is performed.

The [Backend API workflow](../.github/workflows/backend.yml) tests this project independently of Go builds. The Homepage workflow remains the only automatic host deployment. Python dependency installation on Alpine is via APK packages, not the development requirements file.

## Install or upgrade on Alpine

Follow [the Alpine integration guide](../alpine/services/README.md). Copy `alpine/`, `backend/` and `system-agent/` alongside each other from the same reviewed revision and select `api`. Runtime source is copied to `/etc/valkyrie-api/` and persisted using lbu. Check `doas rc-service valkyrie-api status` over SSH. The source relocation alone does not require a reinstall of an already working service. Select both `console` and `api` to activate the agent-backed power actions. See the [component guide](../alpine/services/README.md).


