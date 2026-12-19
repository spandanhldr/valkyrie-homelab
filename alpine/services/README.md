# Alpine integration · Backend API and System Agent

[Home](../../README.md) · [Alpine installer](../README.md) · [Operations](../../docs/05-operations.md)

The Django homepage remains unchanged as the frontend. The two independent source projects are [backend/](../../backend/README.md) (Python) and [system-agent/](../../system-agent/README.md) (Go). This Alpine integration folder contains only the installation and OpenRC service wiring. Both services are installed together by the optional `api` installer component because they share an internal protocol. There is no extra LAN port, new hostname, second password, or deployment key.

## Architecture and current scope

```mermaid
flowchart LR
    Browser["Browser · HTTPS 443"] --> Gateway["Existing session gateway"]
    Gateway --> Django["Django · loopback 80"]
    Gateway --> API["FastAPI · valapi"]
    API --> Agent["Go agent · root"]
    Agent --> PAM["Existing fixed-account PAM helper"]
    Agent --> Docker["Read-only Docker inventory"]
    Browser --> Installer["Trusted HTTPS Compose/power confirmation · root"]
    Installer --> Agent
    Agent --> Power["Fixed reboot / poweroff"]
    API --> Metrics["Unprivileged resource metrics"]
```

The new API supplies dashboard CPU/GPU/RAM/storage/network metrics, container identity/state/ports and password verification. The gateway still owns sessions, login throttling, logout, origin proofs and WebSocket access. The agent does **not** accept arbitrary commands, arbitrary Docker requests or filesystem paths. Docker CPU/RAM statistics are still collected by the existing launcher and merged into the inventory. Existing discovery, deployment logs, app-card editing, Compose installation, terminal, VM and Files services keep their current implementations and authentication; their sources now live under backend/. The trusted installer still authenticates each power request and checks the existing lock against deployment/restore. After upgrading both console and api, Go executes only the fixed reboot/poweroff commands, and accepts these calls only from a root Unix-socket peer. No public power endpoint was added.

| Service | Account | Internal address |
| --- | --- | --- |
| `valkyrie-api` | dedicated non-login `valapi` | `/run/valkyrie-api/api.sock` (0600) |
| `valkyrie-agent` | root | `/run/valkyrie-agent/agent.sock` (0660, root:valapi) |

The parent socket directories restrict access; the Go agent also verifies Linux peer UID. The API is not in the Docker group. Only the trusted HTTPS gateway (or root on the server) can access the API socket, and the gateway forwards only fixed read-only routes to signed-in dashboard requests. The login password is sent locally in a bounded request body for PAM verification, never as a command-line argument or saved credential. Password verification is rate-limited; an enabled API outage fails closed. There is no browser-accessible internal verification endpoint.

## Install on an existing Valkyrie host

**On your PC:** download/extract the latest master of your private repository or use your existing clone:

```sh
git pull --ff-only origin master
ssh bubun@valkyrie.local "mkdir /tmp/valkyrie-api-source"
scp -O -r alpine backend system-agent bubun@valkyrie.local:/tmp/valkyrie-api-source/
```

These commands assume you are in the repository root, your remote is named origin, and the host/user are valkyrie/bubun. Substitute your actual values. Use a fresh destination directory if it already exists. Copy all three sibling directories from the same reviewed revision; copying only `alpine/` is no longer enough to install/update `api`.

The installed server paths remain `/etc/valkyrie-api/` and `/etc/valkyrie-agent/`. Do not move those directories to match GitHub; the installer handles copying source to runtime paths. 

**On the server, through SSH (not the browser terminal):**

```sh
ssh bubun@valkyrie.local
doas sh /tmp/valkyrie-api-source/alpine/install.sh --check
doas sh /tmp/valkyrie-api-source/alpine/install.sh
```

Keep your current hostname, LAN IP and admin username. **If the API stack was working before the repository reorganization, no immediate installation is required.** The installed runtime names and locations remain the same; only source layout and future update commands changed. Answer **yes** to update `api`. To activate the Go power operation, also answer **yes** to update `console`; leave unrelated components unchanged. The installer runs console before api. The installer checks that the secure console is installed. It installs FastAPI, Uvicorn and psutil (APK packages `py3-fastapi`, `uvicorn`, `py3-psutil`) from the configured Alpine repositories, temporarily installs Go if needed, builds/tests the static executable locally with no remote modules, starts the services, checks the socket and saves them to USB. A restart of the session gateway signs browser users out; SSH remains available. It does not modify partitions, Docker data, certificates, the deployment key or terminal sessions.

For a new server, select `api` along with the prerequisites `base docker homepage console` in the guided installer; follow the existing [fresh diskless install guide](../README.md) first. The Alpine community repository must be enabled; if the installed branch lacks one of the dependencies, stop and use a supported Alpine release. Do not add edge packages to a stable branch.

## Verify after installation

**On the server, over SSH:**

```sh
doas rc-service valkyrie-agent status
doas rc-service valkyrie-api status
doas rc-service valkyrie-portal status
doas ls -ld /run/valkyrie-agent /run/valkyrie-api
doas ls -l /run/valkyrie-agent/agent.sock /run/valkyrie-api/api.sock
doas tar -tzf /media/usb/$(hostname).apkovl.tar.gz | grep -E 'valkyrie-agent/agent|valkyrie-agent/power-enabled|valkyrie-api/backend.py|runlevels/default/valkyrie-(api|agent)'
```

Expect all three services to be started, the sockets to have the owners/modes above, and archive listings for the executable, Python backend and OpenRC runlevels. Use Python (already installed) to inspect health without installing curl:

```sh
doas python3 - <<'PY'
import socket
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.settimeout(5)
s.connect('/run/valkyrie-api/api.sock')
s.sendall(b'GET /v1/health HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n')
while True:
    data = s.recv(4096)
    if not data:
        break
    print(data.decode(), end='')
PY
```

Expect HTTP 200 and `{"version":1,"ok":true,"agent":true}`. Check the root-only power endpoint without executing any power action:

```sh
doas python3 - <<'PYCODE'
import socket
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
s.settimeout(5)
s.connect('/run/valkyrie-agent/agent.sock')
s.sendall(b'GET /internal/power/health HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n')
while True:
    data = s.recv(4096)
    if not data:
        break
    print(data.decode(), end='')
PYCODE
doas ls -l /etc/valkyrie-agent/power-enabled
```

Expect HTTP 200 with `{"ok":true}` and a root-only marker file. This marker is written after health checks and committed to USB. It enables agent-backed power execution in the updated Compose service. A GET never powers the host off. Do not send a POST to this endpoint just to test it. Open and cancel the normal power confirmation in the browser; real reboot/power-off testing should be intentional. In the browser, open your existing HTTPS homepage, sign in with the existing Linux password, and check the resource and container cards. The frontend update is published by the existing Homepage workflow; older releases continue to work, and new releases still work on older installations via the legacy dashboard feed.

The authenticated browser endpoints are `/__valkyrie/api/v1/health`, `/__valkyrie/api/v1/overview`, `/__valkyrie/api/v1/metrics`, and `/__valkyrie/api/v1/docker/containers`. They require the existing session cookie **and** dashboard origin proof. Accessing these URLs directly in the browser without that proof is expected to return 401.

Once health and browser login work, reboot from SSH at a convenient time and repeat the checks. The Go executable, backend source, APK package selection and runlevels survive diskless boot via lbu. The root filesystem, Unix sockets, logs and login sessions are recreated in RAM. The compiler is removed if installed solely for this build.

## Troubleshooting and rollback

### APK dependency not found

On Alpine, the Uvicorn APK package is named `uvicorn`, not `py3-uvicorn`. If you received the old installer error, retry with the corrected source from master. For an already extracted copy, on the server through SSH (adjust the path if needed):

```sh
doas sed -i 's/py3-uvicorn/uvicorn/g' /tmp/valkyrie-api-source/alpine/services/setup-api-stack.sh
doas apk update
doas apk add py3-fastapi uvicorn py3-psutil
python3 -IB -c 'import fastapi, uvicorn, psutil; print("Dependencies OK")'
doas sh /tmp/valkyrie-api-source/alpine/install.sh
```

Expect `Dependencies OK`. Select `api` and leave other already-updated components unchanged. The installer runs the health checks, synchronizes the APK cache and saves its setup with lbu. If the corrected package names still cannot be selected, check `cat /etc/apk/repositories` and `apk policy uvicorn py3-fastapi py3-psutil`; ensure community is enabled for the same Alpine release as main. Do not mix stable and edge packages.

### Service check and recovery

Read logs over SSH:

```sh
doas tail -n 50 /var/log/valkyrie-agent.log
doas tail -n 50 /var/log/valkyrie-api.log
doas tail -n 50 /var/log/valkyrie-portal.log
```

If an API/agent failure blocks sign-in, SSH is independent. Temporarily disable the new integration; this restores the original **password-verified** gateway and legacy metrics (no authentication bypass):

```sh
doas rm -f /etc/valkyrie-api/enabled /etc/valkyrie-agent/power-enabled
doas rc-service valkyrie-portal restart
doas rc-service valkyrie-api stop
doas rc-service valkyrie-agent stop
doas rc-update del valkyrie-api default
doas rc-update del valkyrie-agent default
doas lbu exclude /etc/valkyrie-api/enabled
doas lbu exclude /etc/valkyrie-agent/power-enabled
doas lbu commit
```

Removing the power marker intentionally restores the older password-verified fixed command behavior; an ordinary enabled-agent failure never triggers that fallback. To re-enable, repeat the guided API installation, accepting the component. Never chmod the sockets to 777 or add the API user to the Docker group. Don't expose ports or Unix sockets externally.

## Development and releases

`backend/backend.py` is the FastAPI app; `backend/metrics.py` is the existing sampling logic copied into the trusted backend; `system-agent/` is a standard-library-only Go module with its executable source under `cmd/valkyrie-agent/`. The legacy metrics module remains in Django for compatibility. Update both metrics implementations until the legacy path is retired. The [Backend API workflow](../../.github/workflows/backend.yml) and [System Agent workflow](../../.github/workflows/system-agent.yml) are independent; they run tests/builds but never deploy trusted code automatically. Only the homepage is deployed automatically from the homepage release branch. Review trusted source changes and use the component installer over SSH for updates.

Tests use mock PAM/Docker behavior and existing gateway tests. They do not reboot the host or execute real power commands. A live Alpine install and restart must still be verified by the operator.

