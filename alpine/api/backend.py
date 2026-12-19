"""Unprivileged, Unix-socket-only FastAPI service. Browser auth stays at the trusted gateway."""
import asyncio
import http.client
import json
import os
import socket
import stat
from concurrent.futures import ThreadPoolExecutor
from contextlib import asynccontextmanager

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse
import uvicorn
import metrics

AGENT_SOCKET = "/run/valkyrie-agent/agent.sock"
API_SOCKET = "/run/valkyrie-api/api.sock"
PATHS = {"/v1/health", "/v1/docker/containers", "/internal/verify"}


class UnixHTTP(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(AGENT_SOCKET)


def agent(path, password=None):
    if path not in PATHS or (password is not None) != (path == "/internal/verify"):
        raise ValueError("Invalid agent operation")
    conn = UnixHTTP("localhost", timeout=15 if password is not None else 5)
    try:
        conn.request("POST" if password is not None else "GET", path, body=password)
        response = conn.getresponse()
        body = response.read(1024 * 1024 + 1)
        if len(body) > 1024 * 1024:
            raise ValueError("Agent response too large")
        data = json.loads(body)
        if not isinstance(data, dict):
            raise ValueError("Invalid response")
        return response.status, data
    finally:
        conn.close()


def docker():
    try:
        status, data = agent("/v1/docker/containers")
        if status == 200 and data.get("available") is True and isinstance(data.get("containers"), list):
            return data
    except (OSError, ValueError, http.client.HTTPException):
        pass
    return {"available": False, "containers": []}


def verify(password):
    try:
        status, data = agent("/internal/verify", password)
        return status == 200 and data.get("ok") is True
    except (OSError, ValueError, http.client.HTTPException):
        return False


@asynccontextmanager
async def lifespan(app):
    # All psutil samples use the same worker, maintaining valid delta counters.
    executor = ThreadPoolExecutor(max_workers=1)
    loop = asyncio.get_running_loop()
    app.state.metrics = None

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
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        executor.shutdown(wait=True, cancel_futures=True)


app = FastAPI(title="Valkyrie Backend API", version="1", lifespan=lifespan,
              docs_url=None, redoc_url=None, openapi_url=None)


@app.middleware("http")
async def no_cache(request, call_next):
    response = await call_next(request)
    response.headers["Cache-Control"] = "no-store"
    response.headers["X-Content-Type-Options"] = "nosniff"
    return response


@app.get("/v1/health")
def health():
    try:
        status, data = agent("/v1/health")
        ok = status == 200 and data.get("ok") is True and data.get("version") == 1
    except (OSError, ValueError, http.client.HTTPException):
        ok = False
    return JSONResponse({"version": 1, "ok": ok, "agent": ok}, status_code=200 if ok else 503)


@app.get("/v1/metrics")
async def host_metrics():
    return app.state.metrics


@app.get("/v1/docker/containers")
def containers():
    return docker()


@app.get("/v1/overview")
async def overview():
    return {"system": app.state.metrics, "docker": await asyncio.to_thread(docker)}


@app.post("/internal/verify")
async def internal_verify(request: Request):
    # Only the trusted gateway can access this socket. No browser route forwards here.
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
    if os.path.lexists(API_SOCKET):
        info = os.lstat(API_SOCKET)
        if not stat.S_ISSOCK(info.st_mode) or info.st_uid != os.geteuid():
            raise SystemExit("Unexpected API socket")
        os.unlink(API_SOCKET)
    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    sock.bind(API_SOCKET)
    os.chmod(API_SOCKET, 0o600)
    sock.listen(32)
    try:
        uvicorn.Server(uvicorn.Config(app, access_log=False, proxy_headers=False,
                                     limit_concurrency=16, timeout_keep_alive=5)).run(sockets=[sock])
    finally:
        sock.close()
        os.unlink(API_SOCKET)


if __name__ == "__main__":
    main()
