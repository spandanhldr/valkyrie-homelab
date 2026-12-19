"""Trusted, local-only session gateway. Never installed by homepage CI/CD."""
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

HOST = "valkyrie.local"
ORIGIN = "https://" + HOST
TERM_ORIGIN = ORIGIN + ":9445"
# The cookie's path limits incidental delivery to other apps. It is NOT a security
# boundary between ports. Every protected resource also requires an origin proof.
PREFIX = "/__valkyrie/"
COOKIE = "__Secure-valkyrie_session_v2"
ACCOUNT = "bubun"
LIFETIME = 24 * 3600
IDLE = 8 * 3600
TICKET_LIFETIME = 30
PROOF_RE = re.compile(r"[A-Za-z0-9_-]{43}")
# Django serves pages only. Every data call goes to the Backend API.
DASHBOARD = {"dashboard": "/", "dashboard/files": "/files/", "dashboard/vms": "/vms/"}
ASSET_PATH = re.compile(r"(?:novnc|static)/(?:[A-Za-z0-9_-][A-Za-z0-9_.-]{0,80}/){0,6}[A-Za-z0-9_-][A-Za-z0-9_.-]{0,80}")
API_ENABLED = Path("/etc/valkyrie-api/enabled")
API_SOCKET = "/run/valkyrie-api/api.sock"
# /__valkyrie/api/v1/<path> -> Backend API /v1/<path>. The API keeps its own exact routes;
# the gateway only checks the session, the per-tab proof and the origin, and streams.
API_PATH = re.compile(r"v1(?:/[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,127}){1,8}")
API_METHODS = ("GET", "HEAD", "POST", "PUT", "PATCH", "DELETE")
API_REQUEST_HEADERS = ("Content-Type", "Content-Length", "X-Valkyrie-Name", "X-Valkyrie-Path")
API_RESPONSE_HEADERS = ("Content-Type", "Content-Length", "Content-Disposition", "Last-Modified")
HERE = Path(__file__).resolve().parent
LOGIN = (HERE / "portal-login.html").read_text()
TERMINAL_LOGIN = (HERE / "portal-terminal.html").read_text()
TERMINAL_SHIM = (HERE / "portal-terminal-shim.js").read_text()
BRIDGE = (HERE / "portal-bridge.html").read_text()
LOGIN_CSP = "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
DASH_CSP = "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; frame-ancestors 'none'; frame-src " + TERM_ORIGIN + " https://valkyrie.local:9444 https://valkyrie.local:9446 https://valkyrie.local:9447; form-action 'self'; base-uri 'none'; object-src 'none'"
BRIDGE_CSP = "default-src 'none'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors " + ORIGIN + " " + TERM_ORIGIN + "; base-uri 'none'; form-action 'none'"
TERM_CSP = "default-src 'none'; script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; worker-src 'self' blob:; frame-ancestors " + ORIGIN + "; frame-src " + ORIGIN + "; base-uri 'none'; object-src 'none'; connect-src 'self' wss://valkyrie.local:9445; form-action 'none'"

def now():
    return time.monotonic()

def digest(token):
    return hashlib.sha256(token.encode("ascii")).hexdigest()

async def authenticate(password):
    """Use the existing fixed-user PAM helper; no shell/argv/env passwords."""
    try:
        proc = await asyncio.create_subprocess_exec(
            "/usr/bin/python3", "-IB", "/etc/valkyrie-install/auth.py",
            stdin=asyncio.subprocess.PIPE, stdout=asyncio.subprocess.DEVNULL,
            stderr=asyncio.subprocess.DEVNULL)
    except OSError:
        return False
    try:
        await asyncio.wait_for(proc.communicate(password + b"\n"), 12)
        return proc.returncode == 0
    except (asyncio.TimeoutError, OSError):
        if proc.returncode is None:
            proc.kill()
        await proc.wait()
        return False
    finally:
        if proc.returncode is None:
            proc.kill()
            await proc.wait()

class Gateway:
    def __init__(self, check=authenticate, dashboard="http://127.0.0.1:80",
                 terminal_socket="/run/valkyrie-terminal/ttyd.sock",
                 api_enabled=API_ENABLED, api_socket=API_SOCKET):
        self.check = check
        self.api_enabled = Path(api_enabled)
        self.api_socket = api_socket
        self.dashboard = dashboard
        self.terminal_socket = terminal_socket
        self.terminal_base = "http://localhost"
        self.api_base = "http://localhost"
        self.sessions = {}
        self.attempts = deque()
        self.auth_lock = asyncio.Lock()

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

    def lookup(self, request, terminal=False, websocket=False, touch=True):
        key, record = self.cookie_record(request)
        if not record:
            return None
        if websocket:
            protocols = [p.strip() for p in request.headers.get("Sec-WebSocket-Protocol","").split(",")]
            proofs = [p[len("valkyrie."):] for p in protocols if p.startswith("valkyrie.")]
            token = proofs[0] if len(proofs) == 1 else ""
        else:
            token = request.headers.get("X-Valkyrie-Proof", "")
        if not PROOF_RE.fullmatch(token):
            return None
        candidate = digest(token)
        if terminal:
            if not any(secrets.compare_digest(candidate,p) for p in record["terminal_proofs"]):
                return None
        elif not secrets.compare_digest(candidate,record["dashboard_proof"]):
            return None
        if touch:
            record["idle"] = min(record["expires"], now()+IDLE)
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
        timeout = aiohttp.ClientTimeout(total=20, connect=3)
        self.http = aiohttp.ClientSession(timeout=timeout,
            cookie_jar=aiohttp.DummyCookieJar(), trust_env=False)
        self.tty = aiohttp.ClientSession(
            connector=aiohttp.UnixConnector(path=self.terminal_socket),
            timeout=timeout, cookie_jar=aiohttp.DummyCookieJar(), trust_env=False)
        # Uploads and downloads can be large and slow: no total limit, but a read deadline.
        self.api = aiohttp.ClientSession(
            connector=aiohttp.UnixConnector(path=self.api_socket),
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
            await self.tty.close()
            await self.api.close()

    async def verify_login(self, password):
        if not self.api_enabled.is_file():
            return await self.check(password)
        # Enabled but unavailable must fail closed; never bypass the authentication agent.
        try:
            async with self.api.post("http://localhost/internal/verify", data=password,
                                     allow_redirects=False) as response:
                return response.status == 200 and (await response.json()).get("ok") is True
        except (aiohttp.ClientError, asyncio.TimeoutError, ValueError, AttributeError):
            return False

    async def proxy_api(self, request, sub):
        """Stream one signed-in request to the Backend API and its reply back."""
        if not self.api_enabled.is_file():
            return web.json_response({"ok": False, "error": "The Backend API is not installed. "
                "Run alpine/install.sh and select the api component."}, status=503)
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
        """Relay a dashboard websocket (VM console, terminal) to the Backend API."""
        if not self.api_enabled.is_file() or not API_PATH.fullmatch(sub):
            raise web.HTTPNotFound()
        if request.headers.get("Origin") != ORIGIN:
            raise web.HTTPForbidden()
        record = self.sessions.get(key)
        if not record or len(record["sockets"]) >= 16:
            raise web.HTTPForbidden()
        offered = [p.strip() for p in request.headers.get("Sec-WebSocket-Protocol", "").split(",") if p.strip()]
        protocols = [p for p in offered if not p.startswith("valkyrie.") and re.fullmatch(r"[A-Za-z0-9._-]{1,40}", p)][:4]
        try:
            backend = await self.api.ws_connect(self.api_base + "/" + sub, protocols=protocols,
                                                max_msg_size=4 * 1024 * 1024, autoping=True)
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

    def login_page(self):
        return web.Response(text=LOGIN, content_type="text/html",
            headers={"Content-Security-Policy":DASH_CSP})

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
        if not isinstance(password,str) or not isinstance(user,str):
            raise web.HTTPUnauthorized()
        data = password.encode("utf-8")
        del password, form
        if user != ACCOUNT or not 1 <= len(data) <= 512 or any(x in data for x in (b"\n",b"\r",b"\0")):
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
        self.sessions[digest(token)] = {"expires":t+LIFETIME,"idle":t+IDLE,"sockets":set(),
            "dashboard_proof":digest(proof),"tickets":{},"terminal_proofs":deque(maxlen=32)}
        response = web.json_response({"proof":proof})
        response.set_cookie(COOKIE,token,secure=True,httponly=True,samesite="Strict",
            path=PREFIX,max_age=LIFETIME)
        return response

    async def logout(self, request):
        if request.method != "POST" or request.headers.get("Origin") != ORIGIN:
            raise web.HTTPForbidden()
        key = self.lookup(request,touch=False)
        if not key:
            raise web.HTTPUnauthorized()
        await self.revoke(key)
        response = web.json_response({"signed_out":True})
        response.set_cookie(COOKIE,"",secure=True,httponly=True,samesite="Strict",
            path=PREFIX,max_age=0)
        return response

    async def ticket(self,request):
        if request.method != "POST" or request.headers.get("Origin") != ORIGIN:
            raise web.HTTPForbidden()
        key = self.lookup(request)
        if not key:
            raise web.HTTPUnauthorized()
        record = self.sessions[key]
        t = now()
        tickets = record["tickets"] = {k:v for k,v in record["tickets"].items() if v>t}
        if len(tickets)>=8:
            raise web.HTTPTooManyRequests()
        token = secrets.token_urlsafe(32)
        tickets[digest(token)] = t+TICKET_LIFETIME
        return web.json_response({"ticket":token})

    async def exchange(self,request):
        if request.method != "POST" or request.headers.get("Origin") != TERM_ORIGIN:
            raise web.HTTPForbidden()
        if request.content_type != "application/json":
            raise web.HTTPUnsupportedMediaType()
        key, record = self.cookie_record(request)
        if not record:
            raise web.HTTPUnauthorized()
        try:
            data = await request.json()
            token = data.get("ticket","") if isinstance(data,dict) else ""
        except (ValueError,TypeError):
            raise web.HTTPBadRequest()
        if not isinstance(token,str) or not PROOF_RE.fullmatch(token):
            raise web.HTTPUnauthorized()
        # Revalidate after reading the request body; consume the ticket atomically.
        if self.cookie_record(request)[0] != key:
            raise web.HTTPUnauthorized()
        expires = record["tickets"].pop(digest(token),0)
        if expires <= now():
            raise web.HTTPUnauthorized()
        proof = secrets.token_urlsafe(32)
        record["terminal_proofs"].append(digest(proof))
        record["idle"] = min(record["expires"],now()+IDLE)
        return web.json_response({"proof":proof})

    async def proxy_get(self, request, path, terminal=False):
        client = self.tty if terminal else self.http
        base = self.terminal_base if terminal else self.dashboard
        upstream_host = HOST + ":9445" if terminal else "valkyrie.local"
        try:
            async with client.request(request.method, base + path,
                headers={"Host": upstream_host}, allow_redirects=False) as response:
                if response.status not in (200, 404, 503):
                    raise web.HTTPBadGateway()
                chunks = []
                total = 0
                async for chunk in response.content.iter_chunked(65536):
                    total += len(chunk)
                    if total > 8 * 1024 * 1024:
                        raise web.HTTPBadGateway()
                    chunks.append(chunk)
                if total > 8 * 1024 * 1024:
                    raise web.HTTPBadGateway()
                body=b"".join(chunks)
                if terminal and path=="/" and response.status==200 and request.method=="GET":
                    # ttyd 1.7.x serves self-contained HTML. Install the origin proof
                    # shim before its bundled JS; fail closed if its HTML changes.
                    html=body.decode("utf-8")
                    html,n=re.subn(r"(<head(?:\s[^>]*)?>)",lambda m:m.group(1)+"<script>"+TERMINAL_SHIM+"</script>",html,count=1,flags=re.I)
                    if n!=1:
                        raise web.HTTPBadGateway(text="Unsupported ttyd client HTML.")
                    body=html.encode("utf-8")
                return web.Response(body=body, status=response.status,
                    headers={"Content-Type":response.headers.get("Content-Type","application/octet-stream"),
                             "Content-Security-Policy": TERM_CSP if terminal else DASH_CSP})
        except (aiohttp.ClientError, asyncio.TimeoutError):
            raise web.HTTPServiceUnavailable(text="Local service unavailable. Check OpenRC.")

    async def terminal_ws(self, request, key):
        if request.headers.get("Origin") != TERM_ORIGIN:
            raise web.HTTPForbidden()
        record = self.sessions.get(key)
        if not record or len(record["sockets"]) >= 4:
            raise web.HTTPForbidden()
        # ttyd accepts the tty subprotocol. Send no browser cookies, auth or arbitrary headers.
        try:
            backend = await self.tty.ws_connect(self.terminal_base + "/ws", protocols=("tty",),
                headers={"Host": HOST + ":9445", "Origin": TERM_ORIGIN},
                max_msg_size=1024*1024)
        except (aiohttp.ClientError, asyncio.TimeoutError):
            raise web.HTTPServiceUnavailable(text="Terminal unavailable.")
        browser = web.WebSocketResponse(protocols=("tty",), max_msg_size=1024*1024, heartbeat=30)
        if self.lookup(request, terminal=True, websocket=True, touch=False) != key or len(record["sockets"]) >= 4:
            await backend.close()
            raise web.HTTPUnauthorized()
        record["sockets"].update((browser, backend))
        try:
            await browser.prepare(request)
            async def pipe(source, dest):
                async for msg in source:
                    if self.lookup(request, terminal=True, websocket=True) != key:
                        break
                    if msg.type == WSMsgType.BINARY:
                        await dest.send_bytes(msg.data)
                    elif msg.type == WSMsgType.TEXT:
                        await dest.send_str(msg.data)
                    else:
                        break
            tasks = [asyncio.create_task(pipe(browser,backend)), asyncio.create_task(pipe(backend,browser))]
            try:
                await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
            finally:
                for task in tasks:
                    task.cancel()
                await asyncio.gather(*tasks, return_exceptions=True)
        finally:
            record["sockets"].difference_update((browser,backend))
            await backend.close()
            await browser.close()
        return browser

    async def route(self, request):
        host = request.headers.get("Host","").lower()
        path = request.path
        if host not in (HOST,HOST+":443",HOST+":9445"):
            raise web.HTTPMisdirectedRequest()
        terminal = host.endswith(":9445")
        if path=="/" and request.method in ("GET","HEAD"):
            if terminal:
                return web.Response(text=TERMINAL_LOGIN,content_type="text/html",
                    headers={"Content-Security-Policy":TERM_CSP})
            return self.login_page()
        # The favicon is public but contains no private dashboard or shell data.
        if not terminal and path=="/favicon.ico" and request.method in ("GET","HEAD"):
            return await self.proxy_get(request,"/favicon.ico")
        if not path.startswith(PREFIX):
            raise web.HTTPUnauthorized()
        action=path[len(PREFIX):]
        if terminal and action=="terminal/exchange":
            return await self.exchange(request)
        if not terminal:
            if action=="terminal-bridge" and request.method in ("GET","HEAD"):
                return web.Response(text=BRIDGE,content_type="text/html",headers={"Content-Security-Policy":BRIDGE_CSP})
            if action=="login":
                return await self.login(request)
            if action=="logout":
                return await self.logout(request)
            if action=="terminal-ticket":
                return await self.ticket(request)
            # Browser libraries (noVNC, xterm.js) load as scripts, which cannot send the proof header.
            if ASSET_PATH.fullmatch(action) and ".." not in action and request.method in ("GET", "HEAD"):
                if not self.cookie_record(request)[1]:
                    raise web.HTTPUnauthorized()
                return await self.proxy_get(request, "/" + action)
            # Browser downloads are navigations without the proof header. The API accepts
            # them only with a 30-second single-use ticket minted by a proofed request.
            if action == "api/v1/files/download" and request.method in ("GET", "HEAD"):
                if not self.cookie_record(request)[1]:
                    raise web.HTTPUnauthorized()
                return await self.proxy_api(request, "v1/files/download")
            if action.startswith("api/v1/") and request.headers.get("Upgrade", "").lower() == "websocket":
                key = self.lookup(request, websocket=True, touch=False)
                if not key:
                    raise web.HTTPUnauthorized()
                return await self.proxy_api_ws(request, key, action[len("api/"):])
            if action.startswith("api/v1/"):
                if not self.lookup(request):
                    raise web.HTTPUnauthorized()
                return await self.proxy_api(request, action[len("api/"):])
        if request.method not in ("GET","HEAD"):
            raise web.HTTPMethodNotAllowed(request.method,["GET","HEAD"])
        key=self.lookup(request,terminal=terminal,websocket=terminal and action=="ws")
        if not key:
            raise web.HTTPUnauthorized()
        if terminal:
            if action=="ws":
                return await self.terminal_ws(request,key)
            if action=="terminal/document":
                return await self.proxy_get(request,"/",terminal=True)
            if action=="token":
                return await self.proxy_get(request,"/token",terminal=True)
        else:
            if action=="session":
                return web.json_response({"username":ACCOUNT})
            if action in DASHBOARD:
                return await self.proxy_get(request,DASHBOARD[action])
        raise web.HTTPNotFound()

    def app(self):
        app = web.Application(client_max_size=8192)
        app.cleanup_ctx.append(self.lifecycle)
        async def headers(request, response):
            response.headers["Cache-Control"] = "no-store"
            response.headers["X-Content-Type-Options"] = "nosniff"
            response.headers["Referrer-Policy"] = "same-origin"
            response.headers.setdefault("Content-Security-Policy",LOGIN_CSP)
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
    os.chown(path,0,grp.getgrnam("nginx").gr_gid)
    os.chmod(path,0o660)
    web.run_app(Gateway().app(),sock=sock,print=None,access_log=None)

