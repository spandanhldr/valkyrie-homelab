"""Test origin-bound two-part sessions, trusted bridge, and WebSocket revocation."""
import asyncio
import unittest
from aiohttp import web, ClientSession, WSMsgType, TCPConnector, WSServerHandshakeError
from aiohttp.test_utils import TestServer
from unittest.mock import patch
import portal

P = portal.PREFIX

class PortalTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.upstream_headers=[]
        async def fake_home(req):
            self.upstream_headers.append(dict(req.headers))
            return web.Response(text="private dashboard",content_type="text/html")
        async def fake_tty(req):
            self.upstream_headers.append(dict(req.headers))
            if req.path=="/ws":
                ws=web.WebSocketResponse(protocols=("tty",))
                await ws.prepare(req)
                async for msg in ws:
                    if msg.type==WSMsgType.BINARY: await ws.send_bytes(msg.data)
                return ws
            if req.path=="/token": return web.json_response({"token":""})
            return web.Response(text="<!doctype html><html><head><title>private terminal</title></head><body>ttyd</body></html>",content_type="text/html")
        async def check(password): return password==b"test-password"
        self.edits=[]
        async def fake_edit(req):
            self.edits.append((req.headers.get("X-Valkyrie-Edit"),await req.read()))
            return web.json_response({"ok":True})
        async def fake_icons(req):
            self.edits.append((req.headers.get("X-Valkyrie-Edit"),req.query.get("q")))
            return web.json_response({"icons":[]})
        home=web.Application();home.router.add_post("/api/apps/",fake_edit);home.router.add_get("/api/icons/",fake_icons)
        home.router.add_get("/{path:.*}",fake_home)
        self.home=TestServer(home);await self.home.start_server()
        tty=web.Application();tty.router.add_get("/{path:.*}",fake_tty)
        self.tty=TestServer(tty);await self.tty.start_server()
        import tempfile,os
        self.tokdir=tempfile.TemporaryDirectory()
        self.tokfile=os.path.join(self.tokdir.name,"edit-token")
        self.gateway=portal.Gateway(check,str(self.home.make_url("/")).rstrip("/"),edit_token_file=self.tokfile, api_enabled=self.tokdir.name+"/enabled")
        self.server=TestServer(self.gateway.app())
        # Test environment forbids AF_UNIX. The substitution is test-only;
        # production always uses the private Unix socket connector.
        self.gateway.terminal_base=str(self.tty.make_url("/")).rstrip("/")
        with patch("portal.aiohttp.UnixConnector",side_effect=lambda **kw:TCPConnector()):
            await self.server.start_server()
        self.client=ClientSession()
    async def asyncTearDown(self):
        await self.client.close();await self.server.close();await self.home.close();await self.tty.close();self.tokdir.cleanup()
    async def req(self,path,method="GET",host=portal.HOST,cookie=None,proof=None,origin=None,**kw):
        headers={"Host":host,**kw.pop("headers",{})}
        if cookie: headers["Cookie"]=portal.COOKIE+"="+cookie
        if proof: headers["X-Valkyrie-Proof"]=proof
        if origin: headers["Origin"]=origin
        return await self.client.request(method,self.server.make_url(path) if "?" not in path else str(self.server.make_url("/")).rstrip("/")+path,headers=headers,allow_redirects=False,**kw)
    async def status(self,expected,*args,**kwargs):
        async with await self.req(*args,**kwargs) as r:
            self.assertEqual(r.status,expected,await r.text())
            return await r.text()
    async def login(self,cookie=None):
        async with await self.req(P+"login","POST",origin=portal.ORIGIN,cookie=cookie,
                data={"username":"bubun","password":"test-password"}) as r:
            self.assertEqual(r.status,200)
            raw=r.headers["Set-Cookie"]
            for value in ("HttpOnly","Secure","SameSite=Strict","Path="+P,"Max-Age=86400"):
                self.assertIn(value,raw)
            self.assertNotIn("Domain=",raw)
            return r.cookies[portal.COOKIE].value,(await r.json())["proof"]
    async def mint(self,cookie,proof):
        async with await self.req(P+"terminal-ticket","POST",cookie=cookie,proof=proof,origin=portal.ORIGIN) as r:
            self.assertEqual(r.status,200);return (await r.json())["ticket"]
    async def exchange(self,cookie,ticket):
        async with await self.req(P+"terminal/exchange","POST",host=portal.HOST+":9445",cookie=cookie,origin=portal.TERM_ORIGIN,json={"ticket":ticket}) as r:
            self.assertEqual(r.status,200);return (await r.json())["proof"]
    async def test_root_is_public_login_only(self):
        body=await self.status(200,"/")
        self.assertIn("Sign in with your server account",body)
        self.assertNotIn("private dashboard",body)
        body=await self.status(200,"/",host=portal.HOST+":9445")
        self.assertIn("Connecting to your authenticated terminal",body)
        self.assertNotIn("private terminal",body)
        await self.status(401,"/api/services/")
        await self.status(401,P+"dashboard")
        await self.status(401,P+"api/services/")
        await self.status(401,P+"terminal/document",host=portal.HOST+":9445")
    async def test_backend_routes_require_dashboard_proof(self):
        cookie, proof = await self.login()
        await self.status(401, P+"api/v1/overview")
        await self.status(401, P+"api/v1/overview", cookie=cookie)
        await self.status(404, P+"api/v1/overview", cookie=cookie, proof=proof)
        await self.status(404, P+"internal/verify", cookie=cookie, proof=proof)
        from pathlib import Path
        Path(self.gateway.api_enabled).touch()
        # A down configured backend cannot silently fall back to direct PAM.
        with patch.object(self.gateway, "api", self.gateway.http):
            await self.status(401, P+"login", "POST", origin=portal.ORIGIN,
                              data={"username":"bubun","password":"test-password"})
        with patch.object(self.gateway, "proxy_api", side_effect=web.HTTPServiceUnavailable()) as proxy:
            await self.status(503, P+"api/v1/overview", cookie=cookie, proof=proof)
            self.assertEqual(proxy.call_args.args[1], "/v1/overview")

    async def test_cookie_theft_and_proof_split(self):
        cookie,proof=await self.login()
        record=self.gateway.sessions[portal.digest(cookie)]
        self.assertNotIn(cookie,self.gateway.sessions)
        self.assertNotEqual(proof,record["dashboard_proof"])
        # A different HTTPS app could obtain a path-matching cookie. It can't
        # read the 443-origin proof, even if it spoofs the Origin server-side.
        await self.status(401,P+"dashboard",cookie=cookie)
        await self.status(401,P+"api/services/",cookie=cookie,proof="x"*43)
        await self.status(401,P+"dashboard",proof=proof)
        await self.status(401,P+"terminal-ticket","POST",cookie=cookie,origin=portal.ORIGIN)
        await self.status(401,P+"logout","POST",cookie=cookie,origin=portal.ORIGIN)
        await self.status(403,P+"terminal-ticket","POST",cookie=cookie,proof=proof,origin="https://valkyrie.local:9443")
        await self.status(200,P+"dashboard",cookie=cookie,proof=proof)
        self.assertNotIn("Cookie",self.upstream_headers[-1])
        self.assertNotIn("X-Valkyrie-Proof",self.upstream_headers[-1])
        await self.status(200,P+"api/services/",cookie=cookie,proof=proof)
        await self.status(401,P+"terminal/document",host=portal.HOST+":9445",cookie=cookie,proof=proof)
    async def test_exchange_ticket_bound_single_use_and_expiry(self):
        cookie,proof=await self.login()
        ticket=await self.mint(cookie,proof)
        other,other_proof=await self.login()
        await self.status(401,P+"terminal/exchange","POST",host=portal.HOST+":9445",cookie=other,origin=portal.TERM_ORIGIN,json={"ticket":ticket})
        await self.status(403,P+"terminal/exchange","POST",host=portal.HOST+":9445",cookie=cookie,origin=portal.ORIGIN,json={"ticket":ticket})
        term=await self.exchange(cookie,ticket)
        await self.status(401,P+"terminal/exchange","POST",host=portal.HOST+":9445",cookie=cookie,origin=portal.TERM_ORIGIN,json={"ticket":ticket})
        body=await self.status(200,P+"terminal/document",host=portal.HOST+":9445",cookie=cookie,proof=term)
        self.assertIn("window.WebSocket=class",body)
        self.assertNotIn(term,body)
        self.assertNotIn("Cookie",self.upstream_headers[-1])
        await self.status(401,P+"dashboard",cookie=cookie,proof=term)
        ticket=await self.mint(other,other_proof)
        self.gateway.sessions[portal.digest(other)]["tickets"][portal.digest(ticket)]=0
        await self.status(401,P+"terminal/exchange","POST",host=portal.HOST+":9445",cookie=other,origin=portal.TERM_ORIGIN,json={"ticket":ticket})
    async def test_websocket_requires_terminal_proof_and_revokes(self):
        cookie,proof=await self.login()
        term=await self.exchange(cookie,await self.mint(cookie,proof))
        headers={"Host":portal.HOST+":9445","Cookie":portal.COOKIE+"="+cookie,"Origin":portal.TERM_ORIGIN}
        for protocols in (("tty",),("tty","valkyrie."+proof)):
            with self.assertRaises(WSServerHandshakeError) as e:
                await self.client.ws_connect(self.server.make_url(P+"ws"),headers=headers,protocols=protocols)
            self.assertEqual(e.exception.status,401)
        wrong=dict(headers,Origin="https://valkyrie.local:9443")
        with self.assertRaises(WSServerHandshakeError) as e:
            await self.client.ws_connect(self.server.make_url(P+"ws"),headers=wrong,protocols=("tty","valkyrie."+term))
        self.assertEqual(e.exception.status,403)
        async with self.client.ws_connect(self.server.make_url(P+"ws"),headers=headers,protocols=("tty","valkyrie."+term)) as ws:
            self.assertEqual(ws.protocol,"tty")
            await ws.send_bytes(b"sample")
            self.assertEqual((await asyncio.wait_for(ws.receive(),3)).data,b"sample")
            self.assertNotIn("Cookie",self.upstream_headers[-1])
            self.assertEqual(self.upstream_headers[-1]["Sec-WebSocket-Protocol"],"tty")
            await self.status(200,P+"logout","POST",cookie=cookie,proof=proof,origin=portal.ORIGIN)
            result=await asyncio.wait_for(ws.receive(),3)
            self.assertIn(result.type,(WSMsgType.CLOSE,WSMsgType.CLOSED,WSMsgType.CLOSING))
        await self.status(401,P+"terminal/document",host=portal.HOST+":9445",cookie=cookie,proof=term)
    async def test_expiry_login_restrict_origin_and_rate_limit(self):
        await self.status(403,P+"login","POST",origin="https://valkyrie.local:9443",data={"username":"bubun","password":"test-password"})
        cookie,proof=await self.login()
        self.gateway.sessions[portal.digest(cookie)]["expires"]=0
        await self.status(401,P+"dashboard",cookie=cookie,proof=proof)
        await self.status(421,"/",host="valkyrie-console.local")
        for _ in range(4):
            await self.status(401,P+"login","POST",origin=portal.ORIGIN,data={"username":"bubun","password":"wrong"})
        await self.status(429,P+"login","POST",origin=portal.ORIGIN,data={"username":"bubun","password":"test-password"})
    async def test_bridge_public_script_has_restricted_ancestor_and_no_data(self):
        async with await self.req(P+"terminal-bridge") as r:
            self.assertEqual(r.status,200)
            self.assertIn("frame-ancestors https://valkyrie.local https://valkyrie.local:9445;",r.headers["Content-Security-Policy"])
            body=await r.text()
            self.assertIn("event.origin!==terminalOrigin",body)
            self.assertIn("event.source!==parent",body)
            self.assertNotIn("Access-Control-Allow-Origin",r.headers)
    async def test_app_edits_need_session_proof_origin_and_launcher_token(self):
        body=b'{"key":"c:jellyfin","title":"Movies"}'
        json_hdr={"Content-Type":"application/json"}
        await self.status(401,P+"api/apps/","POST",origin=portal.ORIGIN,data=body,headers=json_hdr)
        cookie,proof=await self.login()
        await self.status(401,P+"api/apps/","POST",cookie=cookie,origin=portal.ORIGIN,data=body,headers=json_hdr)
        await self.status(403,P+"api/apps/","POST",cookie=cookie,proof=proof,origin="https://evil.example",data=body,headers=json_hdr)
        await self.status(403,P+"api/apps/","POST",cookie=cookie,proof=proof,origin=portal.ORIGIN,data=body)
        await self.status(503,P+"api/apps/","POST",cookie=cookie,proof=proof,origin=portal.ORIGIN,data=body,headers=json_hdr)
        token="T"*43
        with open(self.tokfile,"w") as f: f.write(token)
        await self.status(200,P+"api/apps/","POST",cookie=cookie,proof=proof,origin=portal.ORIGIN,data=body,headers=json_hdr)
        self.assertEqual(self.edits[-1],(token,body))
        await self.status(413,P+"api/apps/","POST",cookie=cookie,proof=proof,origin=portal.ORIGIN,data=b"x"*(portal.APP_EDIT_LIMIT+10),headers=json_hdr)
        await self.status(200,P+"api/icons/?q=jelly",cookie=cookie,proof=proof)
        self.assertEqual(self.edits[-1],(token,"jelly"))
        await self.status(400,P+"api/icons/?q=%3Cscript%3E",cookie=cookie,proof=proof)
        await self.status(401,P+"api/icons/?q=jelly",cookie=cookie)

if __name__=="__main__": unittest.main()

