"""Valkyrie Backend API (FastAPI, runs as valapi).

Browser requests arrive only through the signed-in HTTPS gateway, which forwards
/__valkyrie/api/v1/* here as /v1/*. Anything privileged is asked of the system agent.
Routes under /internal/ are never forwarded by the gateway.
"""
import asyncio
import json
import os
import socket
import stat
import threading
from concurrent.futures import ThreadPoolExecutor
from contextlib import asynccontextmanager

import mimetypes
import secrets
import time
from urllib.parse import quote

from fastapi import FastAPI, Request, WebSocket, WebSocketDisconnect
from fastapi.responses import JSONResponse, StreamingResponse
import uvicorn

from . import agent, apps, discovery, metrics, settings

INVENTORY = {'docker': {'available': False, 'containers': []}, 'vms': None, 'shares': None, 'memory': None}


def docker():
    try:
        status, data = agent.call('GET', '/v1/docker/containers', timeout=8)
        if status == 200 and data.get('available') is True and isinstance(data.get('containers'), list):
            return data
    except (OSError, ValueError, agent.http.client.HTTPException):
        pass
    return {'available': False, 'containers': []}


def vm_status():
    try:
        status, data = agent.call('GET', '/v1/vms', timeout=8)
        if status == 200 and isinstance(data.get('vms'), list):
            return {'fresh': True, 'vms': data['vms']}
    except (OSError, ValueError, agent.http.client.HTTPException):
        pass
    return None


def share_summary():
    """Shares for the overview: names, paths and connected clients (no user list)."""
    try:
        status, data = agent.call('GET', '/v1/shares', timeout=10)
    except (OSError, ValueError, agent.http.client.HTTPException):
        return None
    if status != 200 or not isinstance(data.get('shares'), list):
        return None
    clients = data.get('clients') or {}
    return {'installed': bool(data.get('installed')), 'running': bool(data.get('running')), 'host': data.get('host', ''),
            'sessions': len(data.get('sessions') or []),
            'shares': [{'name': x.get('name'), 'path': x.get('path'), 'guest': bool(x.get('guest')),
                        'users': len(x.get('access') or {}), 'clients': int(clients.get(x.get('name'), 0) or 0)}
                       for x in data['shares'] if isinstance(x, dict)]}


def memory_modules():
    """Type and speed of the installed memory; None while the agent does not answer (or is too old)."""
    try:
        status, data = agent.call('GET', '/v1/system/memory', timeout=5)
        if status != 200:
            return None
        speed, modules = data.get('speed'), data.get('modules')
        return {'speed': speed if type(speed) is int and 0 < speed < 1_000_000 else None,
                'types': sorted({str(m['type'])[:10] for m in modules if m.get('type')}), 'modules': len(modules)}
    except (OSError, ValueError, KeyError, TypeError, AttributeError, agent.http.client.HTTPException):
        return None


def refresh_inventory(stop):
    n = 0
    while not stop.is_set():
        INVENTORY['docker'] = docker()
        INVENTORY['vms'] = vm_status()
        if n % 3 == 0:
            INVENTORY['shares'] = share_summary()
            if INVENTORY['memory'] is None:  # cannot change while the server runs: asked once
                INVENTORY['memory'] = memory_modules()
        n += 1
        stop.wait(5)


@asynccontextmanager
async def lifespan(app):
    settings.STATE.mkdir(mode=0o700, exist_ok=True)
    # All psutil samples use the same worker, keeping delta counters valid.
    executor = ThreadPoolExecutor(max_workers=1)
    loop = asyncio.get_running_loop()
    app.state.metrics = None
    stop = threading.Event()
    threads = [threading.Thread(target=refresh_inventory, args=(stop,), daemon=True),
               threading.Thread(target=discovery.run, args=(stop, lambda: INVENTORY['docker'], lambda: INVENTORY['vms']), daemon=True)]
    for t in threads:
        t.start()

    async def sample():
        while True:
            try:
                app.state.metrics = await loop.run_in_executor(executor, metrics.system)
            except Exception:
                app.state.metrics = None
            await asyncio.sleep(2)

    task = asyncio.create_task(sample())
    try:
        yield
    finally:
        stop.set()
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        executor.shutdown(wait=True, cancel_futures=True)
        await agent.close()


app = FastAPI(title="Valkyrie Backend API", version="2", lifespan=lifespan,
              docs_url=None, redoc_url=None, openapi_url=None)


@app.middleware("http")
async def no_cache(request, call_next):
    response = await call_next(request)
    response.headers["Cache-Control"] = "no-store"
    response.headers["X-Content-Type-Options"] = "nosniff"
    return response


@app.exception_handler(agent.AgentError)
async def agent_error(request, exc):
    return JSONResponse({"ok": False, "error": exc.message}, status_code=exc.status)


try:
    import aiohttp

    @app.exception_handler(aiohttp.ClientError)
    async def agent_stream_error(request, exc):
        return JSONResponse({"ok": False, "error": "The Valkyrie system agent is not running. "
                             "Check `doas rc-service valkyrie-agent status`."}, status_code=503)
except ImportError:  # pragma: no cover
    pass


def fail(status, message):
    return JSONResponse({"ok": False, "error": message}, status_code=status)


async def read_json(request, limit):
    body = bytearray()
    async for chunk in request.stream():
        body.extend(chunk)
        if len(body) > limit:
            raise ValueError("Request too large.")
    try:
        data = json.loads(body)
    except ValueError:
        raise ValueError("Expected JSON.")
    if not isinstance(data, dict):
        raise ValueError("Expected a JSON object.")
    return data


# ------------------------------------------------------------- read-only ---
@app.get("/v1/health")
def health():
    try:
        status, data = agent.call("GET", "/v1/health", timeout=5)
        ok = status == 200 and data.get("ok") is True
    except (OSError, ValueError, agent.http.client.HTTPException):
        ok = False
    return JSONResponse({"version": 2, "ok": ok, "agent": ok}, status_code=200 if ok else 503)


@app.get("/v1/metrics")
async def host_metrics():
    return app.state.metrics


@app.get("/v1/docker/containers")
def containers():
    return INVENTORY['docker']


@app.get("/v1/overview")
async def overview():
    snap = discovery.snapshot()
    built, _ = await asyncio.to_thread(apps.build, snap['services'], INVENTORY['docker'], INVENTORY['vms'])
    system = app.state.metrics
    if system and system.get('memory') and INVENTORY['memory']:
        system = {**system, 'memory': {**system['memory'], 'installed': INVENTORY['memory']}}
    return {"version": 2, "title": snap['title'], "system": system, "docker": INVENTORY['docker'],
            "vms": INVENTORY['vms'], "shares": INVENTORY['shares'], "apps": built, "scanned_at": snap['scanned_at'], "error": snap['error'],
            "editable": True}


# ------------------------------------------------------------- app cards ---
@app.get("/v1/apps/logos")
def logos():
    _, found = apps.build(discovery.snapshot()['services'], INVENTORY['docker'], INVENTORY['vms'])
    return {"logos": found}


@app.get("/v1/apps/icons")
def icons(q: str = ""):
    return {"icons": apps.search(q[:40]), "library": bool(apps.icon_index())}


@app.post("/v1/apps")
async def edit_app(request: Request):
    try:
        data = await read_json(request, 400 * 1024)
        await asyncio.to_thread(apps.update, data)
    except (ValueError, TypeError) as exc:
        return fail(400, str(exc) or "Invalid request.")
    except OSError:
        return fail(500, "Could not save the change.")
    return {"ok": True}


@app.post("/v1/apps/remove")
async def remove_app(request: Request):
    """Remove the card of an app that is not running; answers when the next scan has dropped it."""
    try:
        data = await read_json(request, 4096)
        after = discovery.SCAN_STARTED[0]
        await asyncio.to_thread(apps.remove, data.get("key"), INVENTORY['docker'], INVENTORY['vms'])
    except (ValueError, TypeError, AttributeError) as exc:
        return fail(400, str(exc) or "Invalid request.")
    except OSError:
        return fail(500, "Could not save the change.")
    await asyncio.to_thread(discovery.wait_for_scan, after)
    return {"ok": True}


@app.post("/v1/apps/rescan")
async def rescan_apps():
    """The refresh button of Apps: look for apps now and answer when that scan has finished."""
    after = discovery.SCAN_STARTED[0]
    discovery.rescan_now()
    finished = await asyncio.to_thread(discovery.wait_for_scan, after)
    return {"ok": True, "finished": finished}


# ------------------------------------------------------ dashboard settings ---
@app.get("/v1/settings/dashboard")
def dashboard_settings():
    return discovery.public_settings()


@app.post("/v1/settings/dashboard")
async def save_dashboard_settings(request: Request):
    """Settings from Apps → Settings. Stored in the API's state (kept on the boot USB)."""
    try:
        data = await read_json(request, 256 * 1024)
        if data.get("reset") is True:
            await asyncio.to_thread(discovery.reset_settings)
        else:
            await asyncio.to_thread(discovery.save_settings, data.get("settings"))
    except (ValueError, TypeError, AttributeError) as exc:
        return fail(400, str(exc) or "Invalid settings.")
    except OSError:
        return fail(500, "Could not save the settings.")
    # Answer once a scan that started after the change has finished, so the dashboard shows it.
    await asyncio.to_thread(discovery.wait_for_scan, discovery.SCAN_STARTED[0])
    return {"ok": True, "settings": discovery.public_settings()}


# ------------------------------------------------------------ containers ---
import re as _re
CONTAINER_NAME = _re.compile(r"^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$")
CONTAINER_ACTIONS = {"start", "stop", "restart", "kill", "pause", "unpause"}


def container_path(name, suffix=""):
    if not CONTAINER_NAME.fullmatch(name):
        raise agent.AgentError(400, "Invalid container name.")
    return "/v1/docker/containers/" + name + suffix


@app.get("/v1/docker/containers/{name}")
def container_detail(name: str):
    return agent.require("GET", container_path(name), timeout=15)


@app.get("/v1/docker/containers/{name}/logs")
def container_logs(name: str, tail: int = 500, since: str = ""):
    if not 1 <= tail <= 5000 or len(since) > 40 or not _re.fullmatch(r"[0-9T:.+Z-]*", since):
        return fail(400, "Invalid request.")
    query = "?tail=%d" % tail + ("&since=" + quote(since, safe="") if since else "")
    return agent.require("GET", container_path(name, "/logs") + query, timeout=20, limit=16 << 20)


@app.post("/v1/docker/containers/{name}/{action}")
async def container_change(name: str, action: str, request: Request):
    """start/stop/restart/kill/pause/unpause need the session only; edit and remove carry
    the password, which the agent checks."""
    try:
        data = await read_json(request, 512 * 1024)
    except ValueError as exc:
        return fail(400, str(exc))
    if action in CONTAINER_ACTIONS:
        result = await asyncio.to_thread(agent.require, "POST", container_path(name, "/action"), {"action": action}, timeout=70)
    elif action == "update":
        if not isinstance(data.get("spec"), dict) or not isinstance(data.get("password"), str):
            return fail(400, "Send the new settings and your password.")
        body = {"spec": data["spec"], "pull": bool(data.get("pull")), "password": data["password"]}
        result = await asyncio.to_thread(agent.require, "POST", container_path(name, "/update"), body, timeout=60)
    elif action == "remove":
        if not isinstance(data.get("password"), str):
            return fail(400, "Enter your password.")
        body = {"volumes": bool(data.get("volumes")), "password": data["password"]}
        result = await asyncio.to_thread(agent.require, "POST", container_path(name, "/remove"), body, timeout=30)
    else:
        return fail(404, "Unknown action.")
    INVENTORY['docker'] = await asyncio.to_thread(docker)  # show the change at once
    return result


@app.post("/v1/docker/bulk")
async def container_bulk(request: Request):
    """One action on several containers; removal carries the password (checked once)."""
    try:
        data = await read_json(request, 16 * 1024)
    except ValueError as exc:
        return fail(400, str(exc))
    names, action = data.get("names"), data.get("action")
    if (not isinstance(names, list) or not 1 <= len(names) <= 100
            or not all(isinstance(n, str) and CONTAINER_NAME.fullmatch(n) for n in names)
            or action not in CONTAINER_ACTIONS | {"remove"}):
        return fail(400, "Choose containers and an action.")
    body = {"names": names, "action": action, "volumes": bool(data.get("volumes"))}
    if action == "remove":
        if not isinstance(data.get("password"), str):
            return fail(400, "Enter your password.")
        body["password"] = data["password"]
    result = await asyncio.to_thread(agent.require, "POST", "/v1/docker/bulk", body, timeout=30)
    INVENTORY['docker'] = await asyncio.to_thread(docker)
    return result


@app.get("/v1/docker/job")
def container_job():
    job = agent.require("GET", "/v1/docker/job")
    if not job.get("running"):
        INVENTORY['docker'] = docker()  # the edit or removal has finished: list it at once
    return job


@app.get("/v1/docker/networks")
def container_networks():
    return agent.require("GET", "/v1/docker/networks", timeout=15)


# ----------------------------------------------------------------- disks ---
DISK_NAME = _re.compile(r"^(sd[a-z]{1,3}|vd[a-z]{1,3}|xvd[a-z]{1,3}|hd[a-z]|nvme[0-9]{1,3}n[0-9]{1,3}|mmcblk[0-9]{1,3}|loop[0-9]{1,3})$")
DISK_FIELDS = {"kind": str, "device": str, "table": str, "start": int, "size": int, "fstype": str, "label": str,
               "dir": str, "persist": bool, "read_only": bool, "repair": bool, "forget": bool, "confirm": str, "password": str,
               "part_type": str, "name": str, "role": str, "boot": bool, "attrs": list}


@app.get("/v1/disks")
def disk_list():
    return agent.require("GET", "/v1/disks", timeout=60)


@app.get("/v1/disks/job")
def disk_job():
    return agent.require("GET", "/v1/disks/job")


DISK_ID = __import__("re").compile(r"disk:[a-z0-9][a-z0-9_-]{0,31}")


@app.get("/v1/migrate")
def migrate_status():
    return agent.require("GET", "/v1/migrate")


@app.get("/v1/migrate/plan")
def migrate_plan(source: str = "", target: str = ""):
    """What moving every file from one data disk to another would do (nothing changes)."""
    if not DISK_ID.fullmatch(source) or not DISK_ID.fullmatch(target):
        return fail(400, "Choose two data disks.")
    return agent.require("GET", "/v1/migrate/plan?source=" + quote(source) + "&target=" + quote(target), timeout=120)


@app.post("/v1/migrate/{action}")
async def migrate_action(action: str, request: Request):
    fields = {"start": {"source": str, "target": str, "checksum": bool, "accept": bool, "password": str},
              "delete-old": {"id": str, "password": str}}.get(action)
    if fields is None:
        return fail(404, "Unknown action.")
    try:
        data = await read_json(request, 4096)
    except ValueError as exc:
        return fail(400, str(exc))
    body = {}
    for key, kind in fields.items():
        if not isinstance(data.get(key), kind):
            return fail(400, "Invalid " + key + ".")
        body[key] = data[key]
    return await asyncio.to_thread(agent.require, "POST", "/v1/migrate/" + action, body, timeout=120)


@app.get("/v1/disks/{name}/smart")
def disk_smart(name: str):
    if not DISK_NAME.fullmatch(name):
        return fail(400, "Unknown disk.")
    return agent.require("GET", "/v1/disks/" + name + "/smart", timeout=40, limit=4 << 20)


@app.post("/v1/disks/op")
async def disk_op(request: Request):
    """Every disk change carries the password; the agent re-checks all safeguards."""
    try:
        data = await read_json(request, 4096)
    except ValueError as exc:
        return fail(400, str(exc))
    body = {}
    for key, kind in DISK_FIELDS.items():
        if key in data:
            value = data[key]
            if kind is int and (isinstance(value, bool) or not isinstance(value, int)):
                return fail(400, "Invalid " + key + ".")
            if kind is not int and not isinstance(value, kind):
                return fail(400, "Invalid " + key + ".")
            if kind is list and (len(value) > 8 or not all(isinstance(x, str) and len(x) <= 40 for x in value)):
                return fail(400, "Invalid " + key + ".")
            body[key] = value
    if not isinstance(body.get("password"), str):
        return fail(400, "Enter your password.")
    return await asyncio.to_thread(agent.require, "POST", "/v1/disks/op", body, timeout=120)


# ----------------------------------------------------------------- power ---
@app.post("/v1/power")
async def power(request: Request):
    """Reboot or power off. The agent verifies the password itself before acting."""
    try:
        data = await read_json(request, 2048)
    except ValueError as exc:
        return fail(400, str(exc))
    action, password = data.get("action"), data.get("password")
    if action not in ("reboot", "poweroff") or not isinstance(password, str):
        return fail(400, "Choose reboot or power off and enter your password.")
    await asyncio.to_thread(agent.require, "POST", "/v1/power", {"action": action, "password": password}, timeout=30)
    return {"ok": True}


# --------------------------------------------------------------- compose ---
@app.get("/v1/compose/storage")
def compose_storage():
    return agent.require("GET", "/v1/compose/storage")


def used_ports():
    """Ports already taken on this server, for the install dialog's conflict warnings:
    listening sockets, ports Docker publishes (by container) and VM port forwards."""
    import psutil
    seen = {}
    try:
        conns = psutil.net_connections(kind='inet')
    except (OSError, psutil.Error):
        conns = []
    for c in conns:
        if not c.laddr:
            continue
        if c.type == socket.SOCK_STREAM:
            if c.status != psutil.CONN_LISTEN:
                continue
            proto = 'tcp'
        else:
            if c.raddr or c.laddr.port >= 32768:  # client sockets, ephemeral ports
                continue
            proto = 'udp'
        seen.setdefault((c.laddr.port, proto), {'port': c.laddr.port, 'proto': proto, 'by': '', 'project': ''})
    for ct in (INVENTORY.get('docker') or {}).get('containers', []):
        for p in ct.get('ports', []):
            if isinstance(p.get('host'), int) and p.get('host') > 0:
                proto = p.get('proto') if p.get('proto') in ('tcp', 'udp') else 'tcp'
                seen[(p['host'], proto)] = {'port': p['host'], 'proto': proto, 'by': str(ct.get('name', '')),
                                            'project': str(ct.get('project') or '')}
    for vm in (INVENTORY.get('vms') or {}).get('vms', []):
        for f in (vm.get('network') or {}).get('forwards', []):
            if isinstance(f.get('host'), int):
                proto = f.get('proto') if f.get('proto') in ('tcp', 'udp') else 'tcp'
                seen[(f['host'], proto)] = {'port': f['host'], 'proto': proto, 'by': 'VM ' + str(vm.get('name', '')), 'project': ''}
    return sorted(seen.values(), key=lambda x: (x['port'], x['proto']))


@app.get("/v1/compose/ports")
def compose_ports():
    """Ports and container names already taken, for the install dialog's checks."""
    names = [{'name': str(c.get('name', '')), 'project': str(c.get('project') or '')}
             for c in (INVENTORY.get('docker') or {}).get('containers', []) if c.get('name')]
    return {'ports': used_ports(), 'containers': names}


@app.get("/v1/compose/status")
def compose_status():
    return agent.require("GET", "/v1/compose/status")


@app.post("/v1/compose/deploy")
async def compose_deploy(request: Request):
    """Upload a Compose file. The agent checks the password and runs docker compose."""
    try:
        data = await read_json(request, 300 * 1024)
    except ValueError as exc:
        return fail(400, str(exc))
    body = {"project": data.get("project"), "storage": data.get("storage"), "restore": bool(data.get("restore")),
            "yaml": data.get("yaml"), "password": data.get("password")}
    if not all(isinstance(body[k], str) for k in ("project", "storage", "yaml", "password")):
        return fail(400, "Choose a project name, storage and Compose file, and enter your password.")
    await asyncio.to_thread(agent.require, "POST", "/v1/compose/deploy", body, timeout=30)
    return {"ok": True}


@app.get("/v1/compose/projects")
def compose_projects():
    return agent.require("GET", "/v1/compose/projects", timeout=20)


COMPOSE_ACTIONS = ("start", "stop", "down", "restore-on", "restore-off", "delete")


@app.post("/v1/compose/projects/action")
async def compose_project_action(request: Request):
    """start, down and delete need the password (checked by the agent). delete also takes
    a list of projects ("projects") and "purge" (remove their volumes and images too)."""
    try:
        data = await read_json(request, 16384)
    except ValueError as exc:
        return fail(400, str(exc))
    action = data.get("action")
    if action not in COMPOSE_ACTIONS:
        return fail(400, "Invalid request.")
    many = data.get("projects")
    if many is not None:
        if action != "delete" or not isinstance(many, list) or not 1 <= len(many) <= 50 or not all(
                isinstance(x, dict) and isinstance(x.get("project"), str) and isinstance(x.get("storage"), str) for x in many):
            return fail(400, "Invalid request.")
        body = {"action": action, "projects": [{"project": x["project"], "storage": x["storage"]} for x in many]}
    else:
        body = {"project": data.get("project"), "storage": data.get("storage"), "action": action}
        if not all(isinstance(v, str) for v in body.values()):
            return fail(400, "Invalid request.")
    if action == "delete":
        body["purge"] = data.get("purge") is True
    if action in ("start", "down", "delete"):
        if not isinstance(data.get("password"), str) or not data["password"]:
            return fail(400, "Enter your password.")
        body["password"] = data["password"]
    result = await asyncio.to_thread(agent.require, "POST", "/v1/compose/projects/action", body, timeout=30)
    INVENTORY['docker'] = await asyncio.to_thread(docker)
    return result


# ----------------------------------------------------------------- files ---
FILE_OPS = {"list", "mkdir", "rename", "delete", "move", "copy", "exists", "preview"}
TICKETS = {}  # one-time download links: ticket -> (path, kind, name, inline, expiry)
MEDIA = ("image/", "video/", "audio/")


ROOT_TOKEN = _re.compile(r"^[A-Za-z0-9_-]{20,100}$")


def root_target(token):
    """("/v1/files/", {}) normally; the root helper's prefix and header with a root token.
    The agent checks the token; an invalid one gets 423 (root mode locked)."""
    if token is None or token == "":
        return "/v1/files/", {}
    if not isinstance(token, str) or not ROOT_TOKEN.fullmatch(token):
        raise ValueError("Invalid root token.")
    return "/v1/files/root/", {"X-Valkyrie-Root": token}


@app.post("/v1/files/root/unlock")
async def files_root_unlock(request: Request):
    try:
        data = await read_json(request, 4096)
    except ValueError as exc:
        return fail(400, str(exc))
    if not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter your password.")
    return await asyncio.to_thread(agent.require, "POST", "/v1/files/root/unlock", {"password": data["password"]}, timeout=20)


@app.post("/v1/files/root/lock")
async def files_root_lock():
    return await asyncio.to_thread(agent.require, "POST", "/v1/files/root/lock", {}, timeout=10)


@app.post("/v1/files/root/status")
async def files_root_status(request: Request):
    try:
        data = await read_json(request, 1024)
        _, headers = root_target(data.get("root"))
    except ValueError as exc:
        return fail(400, str(exc))
    return await asyncio.to_thread(agent.require, "GET", "/v1/files/root/status", headers=headers, timeout=10)


@app.post("/v1/files/{op}")
async def file_op(op: str, request: Request):
    if op == "ticket":
        return await file_ticket(request)
    if op not in FILE_OPS:
        return fail(404, "Unknown action.")
    try:
        data = await read_json(request, 1 << 20)
        prefix, headers = root_target(data.pop("root", None))
    except ValueError as exc:
        return fail(400, str(exc))
    return await asyncio.to_thread(agent.require, "POST", prefix + op, data, headers=headers, timeout=600)


async def file_ticket(request):
    """Downloads are plain browser navigations, which cannot carry the dashboard proof.
    The page asks for a 30-second single-use ticket first (with the proof)."""
    try:
        data = await read_json(request, 8192)
    except ValueError as exc:
        return fail(400, str(exc))
    path = data.get("path")
    if not isinstance(path, str):
        return fail(400, "Invalid path.")
    try:
        prefix, headers = root_target(data.get("root"))
    except ValueError as exc:
        return fail(400, str(exc))
    info = await asyncio.to_thread(agent.require, "POST", prefix + "stat", {"path": path}, headers=headers)
    now = time.monotonic()
    for t, v in list(TICKETS.items()):
        if v[4] < now:
            del TICKETS[t]
    if len(TICKETS) > 64:
        TICKETS.pop(next(iter(TICKETS)))
    ticket = secrets.token_urlsafe(24)
    TICKETS[ticket] = (path, info.get("kind"), info.get("name") or "download", bool(data.get("inline")), now + 30,
                       prefix, headers)
    return {"ticket": ticket}


@app.get("/v1/files/download")
async def file_download(ticket: str = ""):
    entry = TICKETS.pop(ticket, None)
    if not entry or entry[4] < time.monotonic():
        return fail(401, "Download link expired. Try again.")
    path, kind, name, inline, _, prefix, headers = entry
    op = "zip" if kind == "dir" else "read"
    s = await agent.session()
    upstream = await s.get("http://agent" + prefix + op, params={"path": path}, headers=headers)
    if upstream.status != 200:
        body = await upstream.read()
        upstream.release()
        try:
            return fail(upstream.status, json.loads(body).get("error") or "Download failed.")
        except ValueError:
            return fail(502, "Download failed.")
    headers = {}
    if op == "zip":
        mime, disposition = "application/zip", "attachment"
        name += ".zip"
    else:
        guessed = mimetypes.guess_type(name)[0] or "application/octet-stream"
        safe = inline and guessed.startswith(MEDIA) and guessed != "image/svg+xml"
        mime, disposition = (guessed, "inline") if safe else ("application/octet-stream", "attachment")
        if upstream.headers.get("Content-Length"):
            headers["Content-Length"] = upstream.headers["Content-Length"]
    headers["Content-Disposition"] = f"{disposition}; filename*=UTF-8''{quote(name)}"

    async def body():
        try:
            async for chunk in upstream.content.iter_chunked(1 << 16):
                yield chunk
        finally:
            upstream.release()
    return StreamingResponse(body(), media_type=mime, headers=headers)


@app.put("/v1/files/upload")
async def file_upload(request: Request, dir: str = "", name: str = "", replace: str = "0", mtime: str = "",
                      root: str = ""):
    length = request.headers.get("content-length", "")
    if not length.isdigit():
        return fail(411, "Length required.")
    try:
        prefix, extra = root_target(root)
    except ValueError as exc:
        return fail(400, str(exc))
    params = {"dir": dir, "name": name, "replace": "1" if replace == "1" else "0"}
    if mtime.isdigit():
        params["mtime"] = mtime
    s = await agent.session()
    async with s.put("http://agent" + prefix + "upload", params=params, data=request.stream(),
                     headers={"Content-Length": length, "Content-Type": "application/octet-stream", **extra}) as r:
        try:
            data = await r.json(content_type=None)
        except ValueError:
            data = {}
        if r.status != 200:
            return fail(r.status, data.get("error") or "Upload failed.")
    return {"ok": True}


# ------------------------------------------------------------------- VMs ---
VM_NAME = __import__("re").compile(r"[a-z0-9][a-z0-9-]{0,30}")
VM_POWER = {"start", "shutdown", "reboot", "stop", "reset", "pause", "resume"}
# Actions with a JSON body, and their size limits. The agent validates every field.
VM_BODY = {"delete": 1024, "hardware": 256 * 1024, "xml": (1 << 20) + 8192, "firewall": 128 * 1024,
           "snapshots": 4096, "media": 1024, "clone": 1024}
VM_SECTIONS = {"hardware", "xml", "firewall", "snapshots"}


@app.get("/v1/vms")
def vms():
    return agent.require("GET", "/v1/vms", timeout=15)


@app.post("/v1/vms")
async def vm_create(request: Request):
    try:
        data = await read_json(request, 65536)
    except ValueError as exc:
        return fail(400, str(exc))
    await asyncio.to_thread(agent.require, "POST", "/v1/vms", data, timeout=120)
    return {"ok": True}


@app.get("/v1/vms/job")
def vm_job():
    return agent.require("GET", "/v1/vms/job", timeout=10)


@app.get("/v1/vms/{name}/{section}")
def vm_section(name: str, section: str):
    if not VM_NAME.fullmatch(name) or section not in VM_SECTIONS:
        return fail(404, "Unknown section.")
    return agent.require("GET", f"/v1/vms/{name}/{section}", timeout=30)


@app.post("/v1/vms/{name}/{action}")
async def vm_action(name: str, action: str, request: Request):
    if not VM_NAME.fullmatch(name) or (action not in VM_POWER and action not in VM_BODY):
        return fail(404, "Unknown action.")
    try:
        data = await read_json(request, VM_BODY[action]) if action in VM_BODY else {}
    except ValueError as exc:
        return fail(400, str(exc))
    timeout = 150 if action in ("start", "hardware", "xml") else 60
    result = await asyncio.to_thread(agent.require, "POST", f"/v1/vms/{name}/{action}", data, timeout=timeout)
    INVENTORY['vms'] = await asyncio.to_thread(vm_status)
    return result


@app.post("/v1/isos/{action}")
async def iso_action(action: str, request: Request):
    if action not in ("check", "delete", "move"):
        return fail(404, "Unknown action.")
    try:
        data = await read_json(request, 4096)
    except ValueError as exc:
        return fail(400, str(exc))
    return await asyncio.to_thread(agent.require, "POST", "/v1/isos/" + action, data)


@app.put("/v1/isos/upload")
async def iso_upload(request: Request, store: str = "", name: str = ""):
    length = request.headers.get("content-length", "")
    if not length.isdigit():
        return fail(411, "Length required.")
    s = await agent.session()
    async with s.put("http://agent/v1/isos/upload", params={"store": store, "name": name}, data=request.stream(),
                     headers={"Content-Length": length, "Content-Type": "application/octet-stream"}) as r:
        data = await r.json(content_type=None)
        if r.status != 200:
            return fail(r.status, data.get("error") or "Upload failed.")
    return {"ok": True}


@app.websocket("/v1/vms/{name}/console")
async def vm_console(ws: WebSocket, name: str):
    """noVNC speaks websocket; the agent gives a raw VNC byte stream. Relay both ways."""
    if not VM_NAME.fullmatch(name):
        await ws.close(code=1008)
        return
    try:
        reader, writer = await asyncio.open_unix_connection(settings.AGENT_SOCKET)
    except OSError:
        await ws.close(code=1011)
        return
    try:
        writer.write(f"GET /v1/vms/{name}/vnc HTTP/1.1\r\nHost: agent\r\nConnection: Upgrade\r\nUpgrade: vnc\r\n\r\n".encode())
        await writer.drain()
        head = await asyncio.wait_for(reader.readuntil(b"\r\n\r\n"), 10)
        if not head.startswith(b"HTTP/1.1 101"):
            await ws.close(code=1011, reason="Console unavailable. Start the VM first.")
            return
        protocols = ws.scope.get("subprotocols") or []
        await ws.accept(subprotocol="binary" if "binary" in protocols else None)

        async def to_vm():
            while True:
                msg = await ws.receive()
                if msg["type"] == "websocket.disconnect":
                    return
                data = msg.get("bytes") or (msg.get("text") or "").encode()
                writer.write(data)
                await writer.drain()

        async def to_browser():
            while True:
                data = await reader.read(262144)
                if not data:
                    return
                await ws.send_bytes(data)

        tasks = [asyncio.create_task(to_vm()), asyncio.create_task(to_browser())]
        await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
        for t in tasks:
            t.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
    except (OSError, asyncio.TimeoutError, asyncio.IncompleteReadError, WebSocketDisconnect):
        pass
    finally:
        writer.close()
        try:
            await ws.close()
        except RuntimeError:
            pass


# --------------------------------------------------------------- updates ---
# Alpine package updates and the dashboard's notifications (the bell). The agent checks
# the values; installing and changing schedules need the password.

def _sched(x):
    if not isinstance(x, dict):
        return None
    days = x.get("days", [])
    if not isinstance(days, list) or not all(isinstance(d, int) and not isinstance(d, bool) for d in days):
        return None
    md = x.get("month_day", 1)
    if not isinstance(x.get("freq"), str) or not isinstance(x.get("time"), str) or not isinstance(md, int) or isinstance(md, bool):
        return None
    return {"freq": x["freq"], "days": days, "month_day": md, "time": x["time"]}


@app.get("/v1/updates")
def updates_status():
    return agent.require("GET", "/v1/updates", timeout=15)


@app.post("/v1/updates/check")
def updates_check():
    return agent.require("POST", "/v1/updates/check", {}, timeout=15)


@app.post("/v1/updates/run")
async def updates_run(request: Request):
    try:
        data = await read_json(request, 4096)
    except ValueError as exc:
        return fail(400, str(exc))
    if data.get("mode") not in ("security", "full") or not isinstance(data.get("reboot"), bool):
        return fail(400, "Invalid request.")
    if not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter your password.")
    body = {"mode": data["mode"], "reboot": data["reboot"], "password": data["password"]}
    return await asyncio.to_thread(agent.require, "POST", "/v1/updates/run", body, timeout=30)


@app.post("/v1/updates/settings")
async def updates_settings(request: Request):
    try:
        data = await read_json(request, 8192)
    except ValueError as exc:
        return fail(400, str(exc))
    s = data.get("settings")
    if not isinstance(s, dict) or not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter your password.")
    bools = ("check", "auto", "reboot_after")
    auto_at, reboot_at = _sched(s.get("auto_at")), _sched(s.get("reboot_at"))
    if not all(isinstance(s.get(k), bool) for k in bools) or auto_at is None or reboot_at is None \
            or not isinstance(s.get("auto_mode"), str) or not isinstance(s.get("reboot_mode"), str):
        return fail(400, "Invalid request.")
    settings = {k: s[k] for k in bools}
    settings.update(auto_mode=s["auto_mode"], reboot_mode=s["reboot_mode"], auto_at=auto_at, reboot_at=reboot_at)
    return await asyncio.to_thread(agent.require, "POST", "/v1/updates/settings",
                                   {"settings": settings, "password": data["password"]}, timeout=90)


@app.get("/v1/system/details")
def system_details(part: str = ""):
    """Live details behind the Overview cards: cpu, memory, storage, gpu, network."""
    if part not in ("cpu", "memory", "storage", "gpu", "network"):
        return fail(400, "Invalid request.")
    return agent.require("GET", "/v1/system/details?part=" + part, timeout=15)


@app.get("/v1/notifications")
def notifications():
    return agent.require("GET", "/v1/notifications", timeout=10)


@app.post("/v1/notifications")
async def notifications_act(request: Request):
    try:
        data = await read_json(request, 256)
    except ValueError as exc:
        return fail(400, str(exc))
    if data.get("action") not in ("read", "delete", "clear") or not isinstance(data.get("id", 0), int) or isinstance(data.get("id"), bool):
        return fail(400, "Invalid request.")
    return agent.require("POST", "/v1/notifications", {"action": data["action"], "id": data.get("id", 0)}, timeout=10)


# ---------------------------------------------------------------- shares ---
SHARE_MODES = ("rw", "ro")


@app.get("/v1/shares")
def shares_status():
    return agent.require("GET", "/v1/shares", timeout=15)


def _share_body(data):
    share = data.get("share")
    if not isinstance(share, dict) or set(share) - {"name", "path", "comment", "access", "guest", "hidden"}:
        raise ValueError("Invalid share.")
    access = share.get("access") or {}
    if (not isinstance(share.get("name"), str) or not isinstance(share.get("path"), str)
            or not isinstance(share.get("comment", ""), str) or not isinstance(access, dict) or len(access) > 100
            or not all(isinstance(k, str) and v in SHARE_MODES for k, v in access.items())
            or not isinstance(share.get("guest", False), bool) or not isinstance(share.get("hidden", False), bool)):
        raise ValueError("Invalid share.")
    old = data.get("old", "")
    if not isinstance(old, str):
        raise ValueError("Invalid share.")
    return {"share": {"name": share["name"], "path": share["path"], "comment": share.get("comment", ""), "access": access,
                      "guest": share.get("guest", False), "hidden": share.get("hidden", False)}, "old": old}


async def _shares_call(path, body):
    result = await asyncio.to_thread(agent.require, "POST", path, body, timeout=90)
    INVENTORY['shares'] = await asyncio.to_thread(share_summary)
    return result


@app.post("/v1/shares/save")
async def shares_save(request: Request):
    try:
        data = await read_json(request, 16 * 1024)
        body = _share_body(data)
    except ValueError as exc:
        return fail(400, str(exc))
    if not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter your password.")
    body["password"] = data["password"]
    return await _shares_call("/v1/shares/save", body)


@app.post("/v1/shares/delete")
async def shares_delete(request: Request):
    try:
        data = await read_json(request, 4096)
    except ValueError as exc:
        return fail(400, str(exc))
    if not isinstance(data.get("name"), str) or not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter your password.")
    return await _shares_call("/v1/shares/delete", {"name": data["name"], "password": data["password"]})


@app.post("/v1/shares/users")
async def shares_users(request: Request):
    try:
        data = await read_json(request, 4096)
    except ValueError as exc:
        return fail(400, str(exc))
    action, name, secret = data.get("action"), data.get("name"), data.get("secret", "")
    if action not in ("create", "password", "delete") or not isinstance(name, str) or not isinstance(secret, str):
        return fail(400, "Invalid request.")
    if not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter your password.")
    return await _shares_call("/v1/shares/users", {"action": action, "name": name, "secret": secret,
                                                    "password": data["password"]})


# -------------------------------------------------------------- terminal ---
# Tabs are the administrator's tmux sessions (one tmux server per account).
SESSION_NAME = _re.compile(r"^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$")


@app.get("/v1/terminal/sessions")
def terminal_sessions():
    return agent.require("GET", "/v1/terminal/sessions", timeout=15)


@app.post("/v1/terminal/sessions")
async def terminal_session_create(request: Request):
    try:
        data = await read_json(request, 1024)
    except ValueError as exc:
        return fail(400, str(exc))
    name = data.get("name") or ""
    if not isinstance(name, str) or (name and not SESSION_NAME.fullmatch(name)):
        return fail(400, "Use 1-32 letters, digits, - or _ (starting with a letter or digit).")
    return await asyncio.to_thread(agent.require, "POST", "/v1/terminal/sessions", {"name": name}, timeout=15)


@app.post("/v1/terminal/sessions/{name}/rename")
async def terminal_session_rename(name: str, request: Request):
    try:
        data = await read_json(request, 1024)
    except ValueError as exc:
        return fail(400, str(exc))
    to = data.get("name")
    if not SESSION_NAME.fullmatch(name) or not isinstance(to, str) or not SESSION_NAME.fullmatch(to):
        return fail(400, "Use 1-32 letters, digits, - or _ (starting with a letter or digit).")
    return await asyncio.to_thread(agent.require, "POST", f"/v1/terminal/sessions/{name}/rename", {"name": to}, timeout=15)


@app.post("/v1/terminal/sessions/{name}/close")
async def terminal_session_close(name: str):
    if not SESSION_NAME.fullmatch(name):
        return fail(400, "Invalid session name.")
    return await asyncio.to_thread(agent.require, "POST", f"/v1/terminal/sessions/{name}/close", {}, timeout=15)


@app.websocket("/v1/terminal")
async def terminal(ws: WebSocket, cols: int = 100, rows: int = 30, session: str = ""):
    """Browser terminal: binary/text frames are keystrokes, {"type":"resize"} resizes.
    The agent runs the administrator's tmux session in a PTY."""
    try:
        reader, writer = await asyncio.open_unix_connection(settings.AGENT_SOCKET)
    except OSError:
        await ws.close(code=1011)
        return
    try:
        cols, rows = max(2, min(cols, 1000)), max(2, min(rows, 500))
        if session and not SESSION_NAME.fullmatch(session):
            await ws.close(code=1008, reason="Invalid session name.")
            return
        extra = f"&session={session}" if session else ""
        writer.write(f"GET /v1/terminal?cols={cols}&rows={rows}{extra} HTTP/1.1\r\nHost: agent\r\n"
                     "Connection: Upgrade\r\nUpgrade: valkyrie-pty\r\n\r\n".encode())
        await writer.drain()
        head = await asyncio.wait_for(reader.readuntil(b"\r\n\r\n"), 10)
        if not head.startswith(b"HTTP/1.1 101"):
            await ws.close(code=1011, reason="Terminal unavailable.")
            return
        protocols = ws.scope.get("subprotocols") or []
        await ws.accept(subprotocol="valkyrie-terminal" if "valkyrie-terminal" in protocols else None)

        def frame(kind, payload):
            return bytes([kind]) + len(payload).to_bytes(2, "big") + payload

        async def keys():
            while True:
                msg = await ws.receive()
                if msg["type"] == "websocket.disconnect":
                    return
                if msg.get("bytes") is not None:
                    data = msg["bytes"]
                    for i in range(0, len(data), 65535):
                        writer.write(frame(0, data[i:i + 65535]))
                elif msg.get("text"):
                    try:
                        m = json.loads(msg["text"])
                        if m.get("type") == "resize":
                            c, r = int(m["cols"]), int(m["rows"])
                            if 2 <= c <= 1000 and 2 <= r <= 500:
                                writer.write(frame(1, c.to_bytes(2, "big") + r.to_bytes(2, "big")))
                    except (ValueError, KeyError, TypeError, AttributeError):
                        pass
                await writer.drain()

        async def screen():
            while True:
                data = await reader.read(65536)
                if not data:
                    return
                await ws.send_bytes(data)

        tasks = [asyncio.create_task(keys()), asyncio.create_task(screen())]
        await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
        for t in tasks:
            t.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
    except (OSError, asyncio.TimeoutError, asyncio.IncompleteReadError, WebSocketDisconnect):
        pass
    finally:
        writer.close()
        try:
            await ws.close()
        except RuntimeError:
            pass


# -------------------------------------------------------------- internal ---
def verify(password):
    try:
        status, data = agent.call("POST", "/internal/verify", raw=password, timeout=15)
        return status == 200 and data.get("ok") is True
    except (OSError, ValueError, agent.http.client.HTTPException):
        return False


@app.post("/internal/verify")
async def internal_verify(request: Request):
    # Only the trusted gateway can reach this socket, and it never forwards /internal/.
    password = bytearray()
    try:
        async for chunk in request.stream():
            if len(password) + len(chunk) > 512:
                return JSONResponse({"ok": False}, status_code=400)
            password.extend(chunk)
        if not password or any(c in password for c in (0, 10, 13)):
            return {"ok": False}
        return {"ok": await asyncio.to_thread(verify, bytes(password))}
    finally:
        password[:] = b"\0" * len(password)


def main():
    if os.geteuid() == 0:
        raise SystemExit("Backend must not run as root")
    os.umask(0o077)
    path = settings.API_SOCKET
    if os.path.lexists(path):
        info = os.lstat(path)
        if not stat.S_ISSOCK(info.st_mode) or info.st_uid != os.geteuid():
            raise SystemExit("Unexpected API socket")
        os.unlink(path)
    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    sock.bind(path)
    os.chmod(path, 0o600)
    sock.listen(64)
    try:
        uvicorn.Server(uvicorn.Config(app, access_log=False, proxy_headers=False,
                                      limit_concurrency=64, timeout_keep_alive=5)).run(sockets=[sock])
    finally:
        sock.close()
        os.unlink(path)


# --------------------------------------------------------------- watchdog ---
@app.get("/v1/watchdog")
def watchdog_status():
    return agent.require("GET", "/v1/watchdog", timeout=15)


@app.get("/v1/watchdog/targets")
def watchdog_targets():
    return agent.require("GET", "/v1/watchdog/targets", timeout=30)


@app.get("/v1/watchdog/history")
def watchdog_history(id: str = "", range: str = "24h"):
    if not _re.fullmatch(r"[a-z0-9][a-z0-9_-]{0,47}", id) or range not in ("24h", "7d"):
        return fail(400, "Choose a monitor and a range of 24h or 7d.")
    return agent.require("GET", "/v1/watchdog/history?id=" + id + "&range=" + range, timeout=15)


@app.post("/v1/watchdog/save")
async def watchdog_save(request: Request):
    try:
        data = await read_json(request, 262144)
    except ValueError as exc:
        return fail(400, str(exc))
    if not isinstance(data.get("monitor"), dict) or not isinstance(data.get("old"), str) or not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter a monitor and your administrator password.")
    return await asyncio.to_thread(agent.require, "POST", "/v1/watchdog/save", {"monitor": data["monitor"], "old": data["old"], "password": data["password"]}, timeout=90)


@app.post("/v1/watchdog/test")
async def watchdog_test(request: Request):
    """Runs a check once, one action node of the editor's workflow (node: its ID), or the whole
    workflow once (flow: auto = check first, up or down = that branch) and returns its run."""
    try:
        data = await read_json(request, 262144)
    except ValueError as exc:
        return fail(400, str(exc))
    node, flow = data.get("node", ""), data.get("flow", "")
    if not isinstance(data.get("monitor"), dict) or not isinstance(node, str) or len(node) > 24 or flow not in ("", "auto", "up", "down") \
            or not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter a monitor and your administrator password.")
    body = {"monitor": data["monitor"], "node": node, "password": data["password"], **({"flow": flow} if flow else {})}
    return await asyncio.to_thread(agent.require, "POST", "/v1/watchdog/test", body, timeout=660)


@app.post("/v1/watchdog/run")
async def watchdog_run(request: Request):
    """Runs a saved monitor's success (up) or failure (down) branch now."""
    try:
        data = await read_json(request, 2048)
    except ValueError as exc:
        return fail(400, str(exc))
    if not isinstance(data.get("id"), str) or data.get("branch") not in ("up", "down") or not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Choose a monitor, the success or failure branch, and enter your administrator password.")
    return await asyncio.to_thread(agent.require, "POST", "/v1/watchdog/run", {"id": data["id"], "branch": data["branch"], "password": data["password"]}, timeout=60)


@app.post("/v1/watchdog/delete")
async def watchdog_delete(request: Request):
    try:
        data = await read_json(request, 2048)
    except ValueError as exc:
        return fail(400, str(exc))
    if not isinstance(data.get("id"), str) or not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter a monitor ID and your administrator password.")
    return await asyncio.to_thread(agent.require, "POST", "/v1/watchdog/delete", {"id": data["id"], "password": data["password"]}, timeout=90)


@app.post("/v1/watchdog/check")
async def watchdog_check(request: Request):
    try:
        data = await read_json(request, 512)
    except ValueError as exc:
        return fail(400, str(exc))
    if not isinstance(data.get("id"), str):
        return fail(400, "Enter a monitor ID.")
    return await asyncio.to_thread(agent.require, "POST", "/v1/watchdog/check", {"id": data["id"]}, timeout=15)


@app.post("/v1/watchdog/unmount")
async def watchdog_unmount(request: Request):
    try:
        data = await read_json(request, 2048)
    except ValueError as exc:
        return fail(400, str(exc))
    if not isinstance(data.get("id"), str) or not isinstance(data.get("password"), str) or not data["password"]:
        return fail(400, "Enter a monitor ID and your administrator password.")
    return await asyncio.to_thread(agent.require, "POST", "/v1/watchdog/unmount", {"id": data["id"], "password": data["password"]}, timeout=90)
