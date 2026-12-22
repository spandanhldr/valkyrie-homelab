"""Gateway tests: sessions, proofs, origins, streaming and websockets (no real PAM)."""
import os
import unittest
from unittest.mock import patch

# Any name works; the gateway takes them from /etc/valkyrie/valkyrie.conf on a server.
os.environ.setdefault("VALKYRIE_HOSTNAME", "valkyrie")
os.environ.setdefault("VALKYRIE_ADMIN", "alice")

from aiohttp import ClientSession, TCPConnector, web, WSMsgType
from aiohttp.test_utils import TestServer

import portal

P = portal.PREFIX


class GatewayTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.seen, self.page_headers, self.api_transports = [], [], []

        async def fake_home(req):
            self.page_headers.append(dict(req.headers))
            if req.path == "/novnc/core/rfb.js":
                return web.Response(text="export default 1", content_type="text/javascript")
            if req.path in ("/", "/files/", "/vms/", "/favicon.ico"):
                return web.Response(text="page " + req.path, content_type="text/html")
            return web.Response(status=404)

        async def fake_api(req):
            self.api_transports.append(req.transport)
            if req.headers.get("Upgrade", "").lower() == "websocket":
                ws = web.WebSocketResponse(protocols=("binary",))
                await ws.prepare(req)
                self.seen.append(("WS", req.path_qs, dict(req.headers), b""))
                async for msg in ws:
                    if msg.type == WSMsgType.BINARY:
                        await ws.send_bytes(b"echo:" + msg.data)
                return ws
            body = await req.read()
            self.seen.append((req.method, req.path_qs, dict(req.headers), body))
            if req.path == "/internal/verify":
                return web.json_response({"ok": body == b"test-password"})
            if req.path == "/v1/interrupted":
                # The upstream may have processed a mutation before losing
                # its connection. The proxy must not blindly send it again.
                req.transport.close()
                return web.Response()
            if req.path == "/v1/big":
                resp = web.StreamResponse(headers={"Content-Type": "application/octet-stream",
                                                   "Content-Disposition": "attachment", "Set-Cookie": "x=1"})
                await resp.prepare(req)
                for _ in range(40):
                    await resp.write(b"x" * 65536)
                return resp
            return web.json_response({"ok": True, "len": len(body)}, status=201 if req.method == "POST" else 200)

        home = web.Application()
        home.router.add_get("/{path:.*}", fake_home)
        self.home = TestServer(home)
        await self.home.start_server()
        api = web.Application(client_max_size=64 * 1024 * 1024)
        api.router.add_route("*", "/{path:.*}", fake_api)
        self.apisrv = TestServer(api)
        await self.apisrv.start_server()
        self.gateway = portal.Gateway(str(self.home.make_url("/")).rstrip("/"))
        self.gateway.api_base = str(self.apisrv.make_url("/")).rstrip("/")
        self.server = TestServer(self.gateway.app())
        # The sandbox forbids AF_UNIX here; production always uses the private socket.
        with patch("portal.aiohttp.UnixConnector", side_effect=lambda path, **kw: TCPConnector(**kw)):
            await self.server.start_server()
        self.client = ClientSession()

    async def asyncTearDown(self):
        await self.client.close()
        await self.server.close()
        await self.home.close()
        await self.apisrv.close()

    def url(self, path):
        return str(self.server.make_url("/")).rstrip("/") + path

    async def req(self, path, method="GET", cookie=None, proof=None, origin=None, host=portal.HOST, **kw):
        headers = {"Host": host, **kw.pop("headers", {})}
        if cookie:
            headers["Cookie"] = portal.COOKIE + "=" + cookie
        if proof:
            headers["X-Valkyrie-Proof"] = proof
        if origin:
            headers["Origin"] = origin
        return await self.client.request(method, self.url(path), headers=headers, allow_redirects=False, **kw)

    async def status(self, expected, *args, **kw):
        async with await self.req(*args, **kw) as r:
            self.assertEqual(r.status, expected, await r.text())
            return await r.text()

    async def login(self, password="test-password"):
        async with await self.req(P + "login", "POST", origin=portal.ORIGIN,
                                  data={"username": "alice", "password": password}) as r:
            if r.status != 200:
                return None, None
            raw = r.headers["Set-Cookie"]
            for value in ("HttpOnly", "Secure", "SameSite=Strict", "Path=" + P, "Max-Age=86400"):
                self.assertIn(value, raw)
            return r.cookies[portal.COOKIE].value, (await r.json())["proof"]

    async def test_public_surface(self):
        body = await self.status(200, "/")
        self.assertIn("Sign in with your server account", body)
        await self.status(200, "/favicon.ico")
        for path in (P + "dashboard", P + "dashboard/files", P + "api/v1/overview", P + "novnc/core/rfb.js", "/api/services/"):
            await self.status(401, path)
        await self.status(421, "/", host="evil.example")
        await self.status(421, "/", host=portal.HOST + ":9445")

    async def test_login_uses_api_and_fails_closed(self):
        self.assertEqual(await self.login("wrong"), (None, None))
        self.assertEqual(self.seen[-1][1], "/internal/verify")
        self.gateway.api_base = "http://127.0.0.1:1"  # API down
        self.assertEqual(await self.login(), (None, None))
        await self.status(403, P + "login", "POST", origin="https://evil.example", data={"username": "alice", "password": "x"})

    async def test_rate_limit(self):
        for _ in range(5):
            await self.login("wrong")
        await self.status(429, P + "login", "POST", origin=portal.ORIGIN, data={"username": "alice", "password": "test-password"})

    async def test_cookie_and_proof_split(self):
        self.gateway.api_base = self.gateway.api_base  # verify works
        cookie, proof = await self.login()
        await self.status(401, P + "dashboard", cookie=cookie)
        await self.status(401, P + "dashboard", cookie=cookie, proof="x" * 43)
        await self.status(401, P + "dashboard", proof=proof)
        self.assertEqual(await self.status(200, P + "dashboard", cookie=cookie, proof=proof), "page /")
        self.assertEqual(await self.status(200, P + "dashboard/vms", cookie=cookie, proof=proof), "page /vms/")
        self.assertNotIn("Cookie", self.page_headers[-1])
        self.assertNotIn("X-Valkyrie-Proof", self.page_headers[-1])
        # Scripts are loaded with the cookie only.
        await self.status(200, P + "novnc/core/rfb.js", cookie=cookie)
        await self.status(401, P + "novnc/../dashboard", cookie=cookie)  # normalised to the dashboard: needs the proof
        await self.status(401, P + "logout", "POST", cookie=cookie, origin=portal.ORIGIN)
        await self.status(200, P + "logout", "POST", cookie=cookie, proof=proof, origin=portal.ORIGIN)
        await self.status(401, P + "dashboard", cookie=cookie, proof=proof)

    async def test_api_proxy(self):
        cookie, proof = await self.login()
        await self.status(200, P + "api/v1/overview?x=1", cookie=cookie, proof=proof, headers={"X-Evil": "1", "Authorization": "x"})
        method, path, headers, _ = self.seen[-1]
        self.assertEqual((method, path), ("GET", "/v1/overview?x=1"))
        for h in ("Cookie", "X-Valkyrie-Proof", "X-Evil", "Authorization"):
            self.assertNotIn(h, headers)
        await self.status(401, P + "api/v1/apps", "POST", cookie=cookie, origin=portal.ORIGIN, json={})
        await self.status(403, P + "api/v1/apps", "POST", cookie=cookie, proof=proof, origin="https://valkyrie.local:9443", json={})
        await self.status(403, P + "api/v1/apps", "POST", cookie=cookie, proof=proof, json={})
        big = b"y" * (5 * 1024 * 1024)  # far above the gateway's 8 KB form limit: streamed
        await self.status(201, P + "api/v1/files/upload", "POST", cookie=cookie, proof=proof, origin=portal.ORIGIN,
                          data=big, headers={"Content-Type": "application/octet-stream"})
        self.assertEqual(len(self.seen[-1][3]), len(big))
        async with await self.req(P + "api/v1/big", cookie=cookie, proof=proof) as r:
            self.assertEqual(len(await r.read()), 40 * 65536)
            self.assertEqual(r.headers["Content-Disposition"], "attachment")
            self.assertNotIn("x=1", r.headers.getall("Set-Cookie", []))
        for bad in ("api/v1/../internal/verify", "api/v1/a//b", "api/v2/x", "api/v1/%2e%2e/x", "api/v1/.hidden",
                    "api/v1", "api/internal/verify"):
            async with await self.req(P + bad, cookie=cookie, proof=proof) as r:
                self.assertIn(r.status, (401, 404), bad)
        await self.status(404, P + "api/v1/x", "OPTIONS", cookie=cookie, proof=proof, origin=portal.ORIGIN)
        # Downloads: the one cookie-only API route (the API requires a ticket).
        await self.status(200, P + "api/v1/files/download?ticket=abc", cookie=cookie)
        self.assertEqual(self.seen[-1][1], "/v1/files/download?ticket=abc")
        await self.status(401, P + "api/v1/files/download?ticket=abc")
        await self.status(401, P + "api/v1/files/list", cookie=cookie)

    async def test_api_uses_fresh_connections_and_does_not_retry_mutations(self):
        cookie, proof = await self.login()
        await self.status(200, P + "api/v1/overview", cookie=cookie, proof=proof)
        await self.status(201, P + "api/v1/vms/civm/stop", "POST",
                          cookie=cookie, proof=proof, origin=portal.ORIGIN, json={})
        # No idle transport from the earlier response can be reused at the
        # upstream keep-alive expiry boundary.
        self.assertEqual(len(self.api_transports), 3)
        self.assertEqual(len(set(self.api_transports)), 3)
        await self.status(503, P + "api/v1/interrupted", "POST",
                          cookie=cookie, proof=proof, origin=portal.ORIGIN, json={})
        self.assertEqual(sum(path == "/v1/interrupted" for _, path, _, _ in self.seen), 1)
        # An interrupted operation does not invalidate the browser session.
        await self.status(200, P + "api/v1/overview", cookie=cookie, proof=proof)

    async def test_websockets(self):
        cookie, proof = await self.login()
        url = self.url(P + "api/v1/terminal?cols=80&rows=24")
        hdr = {"Host": portal.HOST, "Cookie": portal.COOKIE + "=" + cookie}
        with self.assertRaises(Exception):
            await self.client.ws_connect(url, headers={**hdr, "Origin": portal.ORIGIN}, protocols=("binary", "valkyrie." + "x" * 43))
        with self.assertRaises(Exception):
            await self.client.ws_connect(url, headers={**hdr, "Origin": "https://evil.example"}, protocols=("binary", "valkyrie." + proof))
        ws = await self.client.ws_connect(url, headers={**hdr, "Origin": portal.ORIGIN}, protocols=("binary", "valkyrie." + proof))
        self.assertEqual(ws.protocol, "binary")
        await ws.send_bytes(b"RFB")
        self.assertEqual((await ws.receive()).data, b"echo:RFB")
        kind, path, headers, _ = self.seen[-1]
        self.assertEqual((kind, path), ("WS", "/v1/terminal?cols=80&rows=24"))
        self.assertNotIn(proof, headers.get("Sec-WebSocket-Protocol", ""))
        # Signing out closes open sockets.
        await self.status(200, P + "logout", "POST", cookie=cookie, proof=proof, origin=portal.ORIGIN)
        msg = await ws.receive()
        self.assertIn(msg.type, (WSMsgType.CLOSE, WSMsgType.CLOSED, WSMsgType.CLOSING))


if __name__ == "__main__":
    unittest.main()
