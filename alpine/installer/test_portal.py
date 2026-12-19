"""Exercise actual HTTP and WebSocket gateway with simulated PAM/upstreams."""
import asyncio
import tempfile
import unittest
from pathlib import Path
from aiohttp import web, ClientSession, WSMsgType, TCPConnector
from unittest.mock import patch
from aiohttp.test_utils import TestServer
import portal

class PortalTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.socket = str(Path(self.temp.name)/"tty.sock")
        self.upstream_headers = []
        async def fake_home(req):
            self.upstream_headers.append(dict(req.headers))
            return web.Response(text="dashboard",content_type="text/html")
        async def fake_tty(req):
            if req.path == "/ws":
                self.upstream_headers.append(dict(req.headers))
                ws = web.WebSocketResponse(protocols=("tty",))
                await ws.prepare(req)
                async for msg in ws:
                    if msg.type == WSMsgType.BINARY:
                        await ws.send_bytes(msg.data)
                return ws
            return web.Response(text="terminal")
        async def check(password):
            return password == b"test-password"
        home = web.Application()
        home.router.add_get("/{path:.*}", fake_home)
        self.home = TestServer(home)
        await self.home.start_server()
        tty = web.Application()
        tty.router.add_get("/{path:.*}",fake_tty)
        self.tty_server = TestServer(tty)
        await self.tty_server.start_server()
        self.gateway = portal.Gateway(check,str(self.home.make_url("/")).rstrip("/"),self.socket)
        self.server = TestServer(self.gateway.app())
        # Sandbox forbids AF_UNIX. Exercise identical gateway HTTP/WS behavior over
        # a test-only loopback connector; production always uses UnixConnector.
        self.gateway.terminal_base = str(self.tty_server.make_url("/")).rstrip("/")
        with patch("portal.aiohttp.UnixConnector", side_effect=lambda **kw:TCPConnector()):
            await self.server.start_server()
        self.client = ClientSession()
    async def asyncTearDown(self):
        await self.client.close()
        await self.server.close()
        await self.home.close()
        await self.tty_server.close()
        self.temp.cleanup()
    async def request(self, path, method="GET", host=portal.HOST, cookie=None, origin=None, **kw):
        headers={"Host":host}
        if cookie: headers["Cookie"]=portal.COOKIE+"="+cookie
        if origin: headers["Origin"]=origin
        return await self.client.request(method,self.server.make_url(path),headers=headers,
            allow_redirects=False,**kw)
    async def login(self):
        async with await self.request("/auth/login","POST",origin=portal.ORIGIN,
                data={"username":"bubun","password":"test-password"}) as r:
            self.assertEqual(r.status,303)
            raw=r.headers["Set-Cookie"]
            for value in ("HttpOnly","Secure","SameSite=Strict","Path=/","Max-Age=86400"):
                self.assertIn(value,raw)
            self.assertNotIn("Domain=",raw)
            return r.cookies[portal.COOKIE].value
    async def test_gate_and_forwarding(self):
        for path,status in (("/",303),("/api/services/",401),("/api/deployments/",401)):
            async with await self.request(path) as r: self.assertEqual(r.status,status)
        async with await self.request("/",host=portal.HOST+":9445") as r: self.assertEqual(r.status,401)
        async with await self.request("/auth/login","POST",data={"username":"bubun","password":"test-password"}) as r:
            self.assertEqual(r.status,403)
        async with await self.request("/auth/login","POST",origin=portal.ORIGIN,data={"username":"bubun","password":"wrong"}) as r:
            self.assertEqual(r.status,401)
        token=await self.login()
        self.assertNotIn(token,self.gateway.sessions)
        async with await self.request("/",cookie=token) as r:
            self.assertEqual(r.status,200)
            self.assertEqual(await r.text(),"dashboard")
            self.assertEqual(r.headers["Cache-Control"],"no-store")
        self.assertNotIn("Cookie",self.upstream_headers[-1])
        async with await self.request("/",host=portal.HOST+":9445",cookie=token) as r:
            self.assertEqual(await r.text(),"terminal")
        async with await self.request("/auth/logout","POST",cookie=token,origin="https://evil.local") as r:
            self.assertEqual(r.status,403)
        async with await self.request("/auth/logout","POST",cookie=token,origin=portal.ORIGIN) as r:
            self.assertEqual(r.status,303)
            self.assertIn("Max-Age=0",r.headers["Set-Cookie"])
        async with await self.request("/api/services/",cookie=token) as r: self.assertEqual(r.status,401)
    async def test_expiry_and_wrong_host(self):
        token=await self.login()
        async with await self.request("/",host="valkyrie.local",cookie=token) as r: self.assertEqual(r.status,421)
        self.gateway.sessions[portal.digest(token)]["expires"]=0
        async with await self.request("/api/services/",cookie=token) as r: self.assertEqual(r.status,401)
    async def test_websocket_signout(self):
        token=await self.login()
        headers={"Host":portal.HOST+":9445","Cookie":portal.COOKIE+"="+token,"Origin":portal.TERM_ORIGIN}
        async with self.client.ws_connect(self.server.make_url("/ws"),headers=headers,protocols=("tty",)) as ws:
            await ws.send_bytes(b"sample")
            self.assertEqual((await asyncio.wait_for(ws.receive(),3)).data,b"sample")
            self.assertNotIn("Cookie",self.upstream_headers[-1])
            async with await self.request("/auth/logout","POST",cookie=token,origin=portal.ORIGIN) as r:
                self.assertEqual(r.status,303)
            result=await asyncio.wait_for(ws.receive(),3)
            self.assertIn(result.type,(WSMsgType.CLOSE,WSMsgType.CLOSED,WSMsgType.CLOSING))
        self.assertEqual(len(self.gateway.sessions),0)
    async def test_rate_limit(self):
        for _ in range(5):
            async with await self.request("/auth/login","POST",origin=portal.ORIGIN,
                data={"username":"bubun","password":"wrong"}) as r: self.assertEqual(r.status,401)
        async with await self.request("/auth/login","POST",origin=portal.ORIGIN,
                data={"username":"bubun","password":"test-password"}) as r: self.assertEqual(r.status,429)
if __name__=="__main__":
    unittest.main()
