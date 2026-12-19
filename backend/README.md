# Valkyrie Backend API

[Home](../README.md) · [System Agent](../system-agent/README.md) · [Install on Alpine](../alpine/services/README.md)

An independent, unprivileged Python/FastAPI backend. Django remains the homepage frontend. This service samples system resources, reads Docker inventory through the Go agent, and relays internal password verification to the agent. The trusted HTTPS gateway owns browser sessions and origin proof checks. Existing terminal, Files, virtual machine, Compose and power services have not yet been migrated.

## Source layout

| Path | Purpose |
| --- | --- |
| `backend.py` | FastAPI application, versioned read endpoints and internal PAM verification bridge |
| `metrics.py` | CPU, GPU, RAM, storage and network sampling |
| `requirements.txt` | Runtime dependencies for development/CI |
| `requirements-dev.txt` | Test dependencies |
| `tests/` | API contract, outage and Unix socket tests |

## Security and runtime

The installed service runs as dedicated non-login user `valapi`, not in the Docker group. It listens solely on `/run/valkyrie-api/api.sock` (0600), with a protected parent directory. The HTTPS gateway forwards only explicitly allowed authenticated dashboard reads; the password verification route is not browser-accessible. No passwords or session tokens are persisted by this backend. An enabled agent outage fails authentication closed.

Keep the private socket and endpoint contract aligned with [the independent Go agent](../system-agent/README.md). Do not add a TCP listener or a generic agent proxy. Never run the backend as root.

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

The API tests use mocked agent calls. The live Unix socket test needs a non-root Linux/Unix environment; it is skipped when the environment prohibits Unix sockets. No real host login or Docker operation is performed.

The [Backend API workflow](../.github/workflows/backend.yml) tests this project independently of Go builds. The Homepage workflow remains the only automatic host deployment. Python dependency installation on Alpine is via APK packages, not the development requirements file.

## Install or upgrade on Alpine

Follow [the Alpine integration guide](../alpine/services/README.md). Copy `alpine/`, `backend/` and `system-agent/` alongside each other from the same reviewed revision and select `api`. Runtime source is copied to `/etc/valkyrie-api/` and persisted using lbu. Check `doas rc-service valkyrie-api status` over SSH. The source relocation alone does not require a reinstall of an already working service.

