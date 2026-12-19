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

HOST = "valkyrie-console.local"
ORIGIN = "https://" + HOST
TERM_ORIGIN = ORIGIN + ":9445"
COOKIE = "__Host-valkyrie_session"
ACCOUNT = "bubun"
LIFETIME = 24 * 3600
IDLE = 8 * 3600
DASHBOARD = {"/", "/favicon.ico", "/api/services/", "/api/deployments/"}
TERMINAL = {"/", "/token", "/ws", "/favicon.ico"}
HERE = Path(__file__).resolve().parent
LOGIN = """<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Sign in · Valkyrie</title><style>
*{box-sizing:border-box}body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0b111b;color:#e7edf7;font:14px system-ui;color-scheme:dark}main{width:min(380px,calc(100% - 32px));padding:32px;background:#131d2a;border:1px solid #263344;border-radius:14px}h1{font-size:24px;margin:0 0 7px}p{color:#a9bdd1;margin:0 0 24px}label{display:block;margin:16px 0 6px}input,button{font:inherit;width:100%;min-height:42px;border:1px solid #43576c;border-radius:7px;padding:8px 12px;background:#0b111b;color:inherit}button{margin-top:24px;background:#73c8fa;color:#081526;font-weight:700;cursor:pointer}input:focus,button:focus{outline:2px solid #73c8fa} .error{color:#ffb3a9;margin:12px 0}
</style><main><h1>VALKYRIE</h1><p>Sign in with your server account.</p>ERROR<form method="post" action="/auth/login"><label for="user">Username</label><input id="user" name="username" autocomplete="username" required maxlength="64"><label for="pass">Password</label><input id="pass" name="password" type="password" autocomplete="current-password" required maxlength="512"><button type="submit">Sign in</button></form></main></html>"""
LOGIN_CSP = "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
DASH_CSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; frame-src " + TERM_ORIGIN + " https://valkyrie.local:9444; form-action 'self'; base-uri 'none'; object-src 'none'"
TERM_CSP = "frame-ancestors " + ORIGIN + "; base-uri 'none'; object-src 'none'"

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
                 terminal_socket="/run/valkyrie-terminal/ttyd.sock"):
        self.check = check
        self.dashboard = dashboard
        self.terminal_socket = terminal_socket
        self.terminal_base = "http://localhost"
        self.sessions = {}
        self.attempts = deque()
        self.auth_lock = asyncio.Lock()

    def lookup(self, request, touch=True):
        token = request.cookies.get(COOKIE, "")
        if not re.fullmatch(r"[A-Za-z0-9_-]{43}", token):
            return None
        key = digest(token)
        record = self.sessions.get(key)
        t = now()
        if not record or t >= record["expires"] or t >= record["idle"]:
            return None
        if touch:
            record["idle"] = min(record["expires"], t + IDLE)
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

    def login_page(self, message="", status=200):
        error = '<p class="error" role="alert">' + message + '</p>' if message else ""
        return web.Response(text=LOGIN.replace("ERROR", error), content_type="text/html",
            status=status, headers={"Content-Security-Policy": LOGIN_CSP})

    async def login(self, request):
        if request.method == "GET":
            if self.lookup(request):
                raise web.HTTPSeeOther("/")
            return self.login_page()
        if request.method != "POST" or request.headers.get("Origin") != ORIGIN:
            raise web.HTTPForbidden()
        if request.content_type != "application/x-www-form-urlencoded":
            raise web.HTTPUnsupportedMediaType()
        # Global rate limit, independent of spoofable client headers. No password logging.
        t = now()
        while self.attempts and t - self.attempts[0] >= 60:
            self.attempts.popleft()
        if len(self.attempts) >= 5 or self.auth_lock.locked():
            return self.login_page("Too many attempts. Wait a minute and try again.", 429)
        self.attempts.append(t)
        form = await request.post()
        user, password = form.get("username"), form.get("password")
        if not isinstance(password, str) or not isinstance(user, str):
            return self.login_page("Invalid username or password.", 401)
        data = password.encode("utf-8")
        del password, form
        if user != ACCOUNT or not 1 <= len(data) <= 512 or any(x in data for x in (b"\n", b"\r", b"\0")):
            return self.login_page("Invalid username or password.", 401)
        async with self.auth_lock:
            valid = await self.check(data)
        del data
        if not valid:
            return self.login_page("Invalid username or password.", 401)
        old = self.lookup(request, touch=False)
        if old:
            await self.revoke(old)
        if len(self.sessions) >= 32:
            await self.revoke(next(iter(self.sessions)))
        token = secrets.token_urlsafe(32)
        t = now()
        self.sessions[digest(token)] = {"expires":t + LIFETIME, "idle":t + IDLE, "sockets":set()}
        response = web.HTTPSeeOther("/")
        response.set_cookie(COOKIE, token, secure=True, httponly=True, samesite="Strict",
            path="/", max_age=LIFETIME)
        raise response

    async def logout(self, request):
        if request.method != "POST" or request.headers.get("Origin") != ORIGIN:
            raise web.HTTPForbidden()
        key = self.lookup(request, touch=False)
        if key:
            await self.revoke(key)
        response = web.HTTPSeeOther("/auth/login")
        response.set_cookie(COOKIE, "", secure=True, httponly=True, samesite="Strict",
            path="/", max_age=0)
        raise response

    async def proxy_get(self, request, terminal=False):
        client = self.tty if terminal else self.http
        base = self.terminal_base if terminal else self.dashboard
        upstream_host = HOST + ":9445" if terminal else "valkyrie.local"
        try:
            async with client.request(request.method, base + request.path,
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
                return web.Response(body=b"".join(chunks), status=response.status,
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
        if self.lookup(request, touch=False) != key or len(record["sockets"]) >= 4:
            await backend.close()
            raise web.HTTPUnauthorized()
        record["sockets"].update((browser, backend))
        try:
            await browser.prepare(request)
            async def pipe(source, dest):
                async for msg in source:
                    if self.lookup(request) != key:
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
        host = request.headers.get("Host", "").lower()
        path = request.path
        if host not in (HOST, HOST+":443", HOST+":9445"):
            raise web.HTTPMisdirectedRequest()
        terminal = host.endswith(":9445")
        if not terminal:
            if path == "/auth/login":
                return await self.login(request)
            if path == "/auth/logout":
                return await self.logout(request)
        if request.method not in ("GET", "HEAD"):
            raise web.HTTPMethodNotAllowed(request.method, ["GET","HEAD"])
        key = self.lookup(request)
        if not key:
            if not terminal and path == "/":
                raise web.HTTPSeeOther("/auth/login")
            raise web.HTTPUnauthorized(text="Sign in at " + ORIGIN + " first.")
        if not terminal:
            if path == "/auth/session":
                return web.json_response({"username":ACCOUNT})
            if path not in DASHBOARD:
                raise web.HTTPNotFound()
        else:
            if path not in TERMINAL:
                raise web.HTTPNotFound()
            if path == "/ws":
                return await self.terminal_ws(request,key)
        return await self.proxy_get(request, terminal=terminal)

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
