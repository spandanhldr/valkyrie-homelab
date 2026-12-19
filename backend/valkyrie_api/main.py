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

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse
import uvicorn

from . import agent, apps, discovery, metrics, settings

INVENTORY = {'docker': {'available': False, 'containers': []}, 'vms': None}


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
        status, data = agent.call('GET', '/v1/vms', timeout=5)
        if status == 200 and isinstance(data.get('vms'), list):
            return data
    except (OSError, ValueError, agent.http.client.HTTPException):
        pass
    return None


def refresh_inventory(stop):
    while not stop.is_set():
        INVENTORY['docker'] = docker()
        INVENTORY['vms'] = vm_status()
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
    return {"version": 2, "title": snap['title'], "system": app.state.metrics, "docker": INVENTORY['docker'],
            "vms": INVENTORY['vms'], "apps": built, "scanned_at": snap['scanned_at'], "error": snap['error'],
            "editable": True}


@app.get("/v1/deployments")
def deployments():
    return agent.require("GET", "/v1/deployments")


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
