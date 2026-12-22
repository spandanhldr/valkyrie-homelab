"""Valkyrie HTTPS session gateway (behind nginx on port 443). Never part of a homepage release.

Browser -> this gateway -> Django (pages, loopback port 80)
                        -> Backend API (FastAPI, /run/valkyrie-api/api.sock) -> system agent

The gateway owns browser sessions: a path-scoped HttpOnly cookie plus a per-tab proof held
in the dashboard's localStorage (sent as X-Valkyrie-Proof, or as a websocket subprotocol).
It checks the session, the proof and the origin, then streams requests. The password is
verified by the system agent (PAM) through the Backend API.
"""
import asyncio
import hashlib
import os
import re
import secrets
import socket
import time
from collections import deque
from pathlib import Path

import aiohttp
from aiohttp import web, WSMsgType

SETTINGS = "/etc/valkyrie/valkyrie.conf"


def load_settings(path=SETTINGS):
    """This server's hostname and admin account, from the installer's settings file
    (KEY=value, never executed). VALKYRIE_HOSTNAME / VALKYRIE_ADMIN override it (tests)."""
    found = {}
    try:
        text = Path(path).read_text(encoding="utf-8")
    except OSError:
        text = ""
    for line in text.splitlines():
        m = re.fullmatch(r"\s*(VALKYRIE_[A-Z]+)\s*=\s*[\"']?([^\"']*)[\"']?\s*", line)
        if m:
            found[m.group(1)] = m.group(2)
    host = os.environ.get("VALKYRIE_HOSTNAME") or found.get("VALKYRIE_HOSTNAME", "")
    admin = os.environ.get("VALKYRIE_ADMIN") or found.get("VALKYRIE_ADMIN", "")
    if not re.fullmatch(r"[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?", host):
        raise SystemExit(f"VALKYRIE_HOSTNAME missing or invalid in {path}; run the installer.")
    if not re.fullmatch(r"[a-z_][a-z0-9_-]{0,31}", admin) or admin == "root":
        raise SystemExit(f"VALKYRIE_ADMIN missing or invalid in {path}; run the installer.")
    return host + ".local", admin


HOST, ACCOUNT = load_settings()
ORIGIN = "https://" + HOST
PREFIX = "/__valkyrie/"
COOKIE = "__Secure-valkyrie_session_v2"
LIFETIME = 24 * 3600
IDLE = 8 * 3600
PROOF_RE = re.compile(r"[A-Za-z0-9_-]{43}")
# Django pages (served into the signed-in dashboard document and its same-origin frames).
DASHBOARD = {"dashboard": "/", "dashboard/files": "/files/", "dashboard/vms": "/vms/"}
# Browser libraries (noVNC, xterm.js) are loaded as scripts, which cannot send the proof.
ASSET_PATH = re.compile(r"(?:novnc|static)/(?:[A-Za-z0-9_-][A-Za-z0-9_.-]{0,80}/){0,6}[A-Za-z0-9_-][A-Za-z0-9_.-]{0,80}")
API_SOCKET = "/run/valkyrie-api/api.sock"
# /__valkyrie/api/v1/<path> -> Backend API /v1/<path>. The API keeps its own exact routes.
API_PATH = re.compile(r"v1(?:/[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}){1,8}")
API_METHODS = ("GET", "HEAD", "POST", "PUT", "PATCH", "DELETE")
API_REQUEST_HEADERS = ("Content-Type", "Content-Length")
API_RESPONSE_HEADERS = ("Content-Type", "Content-Length", "Content-Disposition", "Last-Modified")
# Browser navigations (downloads) cannot send the proof; the API requires a one-time ticket.
COOKIE_ONLY_API = {"v1/files/download"}
HERE = Path(__file__).resolve().parent
LOGIN = (HERE / "portal-login.html").read_text()
DASH_CSP = ("default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; "
            "img-src 'self' data: blob:; media-src 'self' blob:; font-src 'self' data:; connect-src 'self'; "
            "frame-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'; object-src 'none'")


def now():
    return time.monotonic()


def digest(token):
    return hashlib.sha256(token.encode("ascii")).hexdigest()


class Gateway:
    def __init__(self, dashboard="http://127.0.0.1:80", api_socket=API_SOCKET):
        self.dashboard = dashboard
        self.api_socket = api_socket
        self.api_base = "http://localhost"
        self.sessions = {}
        self.attempts = deque()
        self.auth_lock = asyncio.Lock()

    # ------------------------------------------------------------ sessions ---
    def cookie_record(self, request):
        token = request.cookies.get(COOKIE, "")
        if not PROOF_RE.fullmatch(token):
            return None, None
        key = digest(token)
        record = self.sessions.get(key)
        t = now()
        if not record or t >= record["expires"] or t >= record["idle"]:
            return None, None
        return key, record

    def lookup(self, request, websocket=False, touch=True):
        key, record = self.cookie_record(request)
        if not record:
            return None
        if websocket:
            protocols = [p.strip() for p in request.headers.get("Sec-WebSocket-Protocol", "").split(",")]
            proofs = [p[len("valkyrie."):] for p in protocols if p.startswith("valkyrie.")]
            token = proofs[0] if len(proofs) == 1 else ""
        else:
            token = request.headers.get("X-Valkyrie-Proof", "")
        if not PROOF_RE.fullmatch(token) or not secrets.compare_digest(digest(token), record["proof"]):
            return None
        if touch:
            record["idle"] = min(record["expires"], now() + IDLE)
        return key

    async def revoke(self, key):
        record = self.sessions.pop(key, None)
        if record:
            for ws in list(record["sockets"]):
                try:
                    await ws.close(code=1008, message=b"Session ended")
                except (OSError, RuntimeError):
                    pass

    async def reap(self):
        while True:
            await asyncio.sleep(5)
            t = now()
            for key, record in list(self.sessions.items()):
                if t >= record["expires"] or t >= record["idle"]:
                    await self.revoke(key)

    async def lifecycle(self, app):
        self.http = aiohttp.ClientSession(timeout=aiohttp.ClientTimeout(total=20, connect=3),
                                          cookie_jar=aiohttp.DummyCookieJar(), trust_env=False)
        # Uploads and downloads can be large and slow: no total limit, but a read deadline.
        # The loopback Unix socket is cheap to connect to. Do not pool idle API
        # connections: Uvicorn can close one as its keep-alive expires (e.g. after
        # a five-second poll interval). Reusing that socket races the close and
        # can lose a POST. Never retry a mutation whose outcome is unknown.
        self.api = aiohttp.ClientSession(
            connector=aiohttp.UnixConnector(path=self.api_socket, force_close=True),
            timeout=aiohttp.ClientTimeout(total=None, connect=3, sock_read=600),
            cookie_jar=aiohttp.DummyCookieJar(), trust_env=False, auto_decompress=False)
        task = asyncio.create_task(self.reap())
        try:
            yield
        finally:
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
            for key in list(self.sessions):
                await self.revoke(key)
            await self.http.close()
            await self.api.close()

    async def verify_login(self, password):
        """PAM through the Backend API and system agent. An outage fails closed."""
        try:
            async with self.api.post(self.api_base + "/internal/verify", data=password,
                                     allow_redirects=False) as response:
                return response.status == 200 and (await response.json()).get("ok") is True
        except (aiohttp.ClientError, asyncio.TimeoutError, ValueError, AttributeError):
            return False

    async def login(self, request):
        if request.method != "POST" or request.headers.get("Origin") != ORIGIN:
            raise web.HTTPForbidden()
        if request.content_type != "application/x-www-form-urlencoded":
            raise web.HTTPUnsupportedMediaType()
        t = now()
        while self.attempts and t - self.attempts[0] >= 60:
            self.attempts.popleft()
        if len(self.attempts) >= 5 or self.auth_lock.locked():
            raise web.HTTPTooManyRequests()
        self.attempts.append(t)
        form = await request.post()
        user, password = form.get("username"), form.get("password")
        if not isinstance(password, str) or not isinstance(user, str):
            raise web.HTTPUnauthorized()
        data = password.encode("utf-8")
        del password, form
        if user != ACCOUNT or not 1 <= len(data) <= 512 or any(x in data for x in (b"\n", b"\r", b"\0")):
            raise web.HTTPUnauthorized()
        async with self.auth_lock:
            valid = await self.verify_login(data)
        del data
        if not valid:
            raise web.HTTPUnauthorized()
        old, _ = self.cookie_record(request)
        if old:
            await self.revoke(old)
        if len(self.sessions) >= 32:
            await self.revoke(next(iter(self.sessions)))
        token, proof = secrets.token_urlsafe(32), secrets.token_urlsafe(32)
        t = now()
        self.sessions[digest(token)] = {"expires": t + LIFETIME, "idle": t + IDLE, "sockets": set(), "proof": digest(proof)}
        response = web.json_response({"proof": proof})
        response.set_cookie(COOKIE, token, secure=True, httponly=True, samesite="Strict", path=PREFIX, max_age=LIFETIME)
        return response

    async def logout(self, request):
        if request.method != "POST" or request.headers.get("Origin") != ORIGIN:
            raise web.HTTPForbidden()
        key = self.lookup(request, touch=False)
        if not key:
            raise web.HTTPUnauthorized()
        await self.revoke(key)
        response = web.json_response({"signed_out": True})
        response.set_cookie(COOKIE, "", secure=True, httponly=True, samesite="Strict", path=PREFIX, max_age=0)
        return response

    # -------------------------------------------------------------- proxies ---
    async def page(self, request, path):
        """A Django page or browser library (bounded, read-only)."""
        try:
            async with self.http.request(request.method, self.dashboard + path,
                                         headers={"Host": HOST}, allow_redirects=False) as response:
                if response.status not in (200, 404):
                    raise web.HTTPBadGateway()
                body = bytearray()
                async for chunk in response.content.iter_chunked(65536):
                    body.extend(chunk)
                    if len(body) > 8 * 1024 * 1024:
                        raise web.HTTPBadGateway()
                headers = {"Content-Type": response.headers.get("Content-Type", "application/octet-stream"),
                           "Content-Security-Policy": DASH_CSP}
                if path.startswith(("/novnc/", "/static/")) and response.status == 200:
                    headers["Cache-Control"] = "private, max-age=3600"
                return web.Response(body=bytes(body), status=response.status, headers=headers)
        except (aiohttp.ClientError, asyncio.TimeoutError):
            raise web.HTTPServiceUnavailable(text="Dashboard unavailable. Check `doas rc-service valkyrie-agent status`.")

    async def proxy_api(self, request, sub):
        """Stream one signed-in request to the Backend API and its reply back."""
        if not API_PATH.fullmatch(sub) or request.method not in API_METHODS or len(request.query_string) > 2048:
            raise web.HTTPNotFound()
        if request.method not in ("GET", "HEAD") and request.headers.get("Origin") != ORIGIN:
            raise web.HTTPForbidden()
        headers = {h: request.headers[h] for h in API_REQUEST_HEADERS if h in request.headers}
        target = self.api_base + "/" + sub + ("?" + request.query_string if request.query_string else "")
        body = request.content if request.method not in ("GET", "HEAD") else None
        try:
            async with self.api.request(request.method, target, data=body, headers=headers,
                                        allow_redirects=False) as response:
                out = web.StreamResponse(status=response.status, headers={
                    h: response.headers[h] for h in API_RESPONSE_HEADERS if h in response.headers})
                await out.prepare(request)
                async for chunk in response.content.iter_chunked(65536):
                    await out.write(chunk)
                await out.write_eof()
                return out
        except (aiohttp.ClientError, asyncio.TimeoutError):
            raise web.HTTPServiceUnavailable(text="Backend API unavailable. Check `doas rc-service valkyrie-api status`.")

    async def proxy_api_ws(self, request, key, sub):
        """Relay a dashboard websocket (terminal, VM console) to the Backend API."""
        if not API_PATH.fullmatch(sub) or len(request.query_string) > 256:
            raise web.HTTPNotFound()
        if request.headers.get("Origin") != ORIGIN:
            raise web.HTTPForbidden()
        record = self.sessions.get(key)
        if not record or len(record["sockets"]) >= 16:
            raise web.HTTPForbidden()
        offered = [p.strip() for p in request.headers.get("Sec-WebSocket-Protocol", "").split(",") if p.strip()]
        protocols = [p for p in offered if not p.startswith("valkyrie.") and re.fullmatch(r"[A-Za-z0-9._-]{1,40}", p)][:4]
        target = self.api_base + "/" + sub + ("?" + request.query_string if request.query_string else "")
        try:
            backend = await self.api.ws_connect(target, protocols=protocols, max_msg_size=4 * 1024 * 1024)
        except (aiohttp.ClientError, asyncio.TimeoutError):
            raise web.HTTPServiceUnavailable(text="Backend API unavailable.")
        chosen = backend.protocol
        browser = web.WebSocketResponse(protocols=(chosen,) if chosen else (), max_msg_size=4 * 1024 * 1024, heartbeat=30)
        record["sockets"].update((browser, backend))
        try:
            await browser.prepare(request)

            async def pipe(source, dest):
                async for msg in source:
                    if self.lookup(request, websocket=True) != key:
                        break
                    if msg.type == WSMsgType.BINARY:
                        await dest.send_bytes(msg.data)
                    elif msg.type == WSMsgType.TEXT:
                        await dest.send_str(msg.data)
                    else:
                        break
            tasks = [asyncio.create_task(pipe(browser, backend)), asyncio.create_task(pipe(backend, browser))]
            try:
                await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
            finally:
                for task in tasks:
                    task.cancel()
                await asyncio.gather(*tasks, return_exceptions=True)
        finally:
            record["sockets"].difference_update((browser, backend))
            await backend.close()
            await browser.close()
        return browser

    # -------------------------------------------------------------- routing ---
    async def route(self, request):
        if request.headers.get("Host", "").lower() not in (HOST, HOST + ":443"):
            raise web.HTTPMisdirectedRequest()
        path, method = request.path, request.method
        if path == "/" and method in ("GET", "HEAD"):
            return web.Response(text=LOGIN, content_type="text/html", headers={"Content-Security-Policy": DASH_CSP})
        if path == "/favicon.ico" and method in ("GET", "HEAD"):
            return await self.page(request, "/favicon.ico")
        if not path.startswith(PREFIX):
            raise web.HTTPUnauthorized()
        action = path[len(PREFIX):]
        if action == "login":
            return await self.login(request)
        if action == "logout":
            return await self.logout(request)
        if ASSET_PATH.fullmatch(action) and ".." not in action and method in ("GET", "HEAD"):
            if not self.cookie_record(request)[1]:
                raise web.HTTPUnauthorized()
            return await self.page(request, "/" + action)
        if action.startswith("api/"):
            sub = action[len("api/"):]
            if sub in COOKIE_ONLY_API and method in ("GET", "HEAD"):
                if not self.cookie_record(request)[1]:
                    raise web.HTTPUnauthorized()
                return await self.proxy_api(request, sub)
            if request.headers.get("Upgrade", "").lower() == "websocket":
                key = self.lookup(request, websocket=True, touch=False)
                if not key:
                    raise web.HTTPUnauthorized()
                return await self.proxy_api_ws(request, key, sub)
            if not self.lookup(request):
                raise web.HTTPUnauthorized()
            return await self.proxy_api(request, sub)
        if method not in ("GET", "HEAD"):
            raise web.HTTPMethodNotAllowed(method, ["GET", "HEAD"])
        if not self.lookup(request):
            raise web.HTTPUnauthorized()
        if action == "session":
            return web.json_response({"username": ACCOUNT})
        if action in DASHBOARD:
            return await self.page(request, DASHBOARD[action])
        raise web.HTTPNotFound()

    def app(self):
        app = web.Application(client_max_size=8192)
        app.cleanup_ctx.append(self.lifecycle)

        async def headers(request, response):
            response.headers["Cache-Control"] = response.headers.get("Cache-Control", "no-store")
            response.headers["X-Content-Type-Options"] = "nosniff"
            response.headers["Referrer-Policy"] = "same-origin"
            response.headers.setdefault("Content-Security-Policy", DASH_CSP)
        app.on_response_prepare.append(headers)
        app.router.add_route("*", "/{path:.*}", self.route)
        return app


if __name__ == "__main__":
    path = "/run/valkyrie-portal/gateway.sock"
    if os.path.exists(path):
        os.unlink(path)
    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    sock.bind(path)
    import grp
    os.chown(path, 0, grp.getgrnam("nginx").gr_gid)
    os.chmod(path, 0o660)
    web.run_app(Gateway().app(), sock=sock, print=None, access_log=None)
