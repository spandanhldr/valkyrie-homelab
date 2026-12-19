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
        self.api_seen=[]
        async def fake_api(req):
            if req.headers.get("Upgrade","").lower()=="websocket":
                ws=web.WebSocketResponse(protocols=("binary",));await ws.prepare(req)
                self.api_seen.append(("WS",req.path,dict(req.headers),b""))
                async for msg in ws:
                    if msg.type==WSMsgType.BINARY: await ws.send_bytes(b"echo:"+msg.data)
                return ws
            body=await req.read()
            self.api_seen.append((req.method,req.path_qs,dict(req.headers),body))
            if req.path=="/v1/big":
                resp=web.StreamResponse(headers={"Content-Type":"application/octet-stream","Content-Disposition":"attachment","Set-Cookie":"x=1"})
                await resp.prepare(req)
                for _ in range(40): await resp.write(b"x"*65536)
                return resp
            return web.json_response({"ok":True,"path":req.path,"len":len(body)},status=201 if req.method=="POST" else 200)
        home=web.Application()
        home.router.add_get("/{path:.*}",fake_home)
        api=web.Application(client_max_size=64*1024*1024);api.router.add_route("*","/{path:.*}",fake_api)
        self.apisrv=TestServer(api);await self.apisrv.start_server()
        self.home=TestServer(home);await self.home.start_server()
        tty=web.Application();tty.router.add_get("/{path:.*}",fake_tty)
        self.tty=TestServer(tty);await self.tty.start_server()
        import tempfile
        self.tokdir=tempfile.TemporaryDirectory()
        self.gateway=portal.Gateway(check,str(self.home.make_url("/")).rstrip("/"),api_enabled=self.tokdir.name+"/enabled")
        self.gateway.api_base=str(self.apisrv.make_url("/")).rstrip("/")
        self.server=TestServer(self.gateway.app())
        # Test environment forbids AF_UNIX. The substitution is test-only;
        # production always uses the private Unix socket connector.
        self.gateway.terminal_base=str(self.tty.make_url("/")).rstrip("/")
        with patch("portal.aiohttp.UnixConnector",side_effect=lambda **kw:TCPConnector()):
            await self.server.start_server()
        self.client=ClientSession()
    async def asyncTearDown(self):
        await self.client.close();await self.server.close();await self.home.close();await self.tty.close();await self.apisrv.close();self.tokdir.cleanup()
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
        self.assertIn("api component", await self.status(503, P+"api/v1/overview", cookie=cookie, proof=proof))
        await self.status(404, P+"internal/verify", cookie=cookie, proof=proof)
        from pathlib import Path
        Path(self.gateway.api_enabled).touch()
        # A down configured backend cannot silently fall back to direct PAM.
        with patch.object(self.gateway, "api", self.gateway.http):
            await self.status(401, P+"login", "POST", origin=portal.ORIGIN,
                              data={"username":"bubun","password":"test-password"})
        with patch.object(self.gateway, "proxy_api", side_effect=web.HTTPServiceUnavailable()) as proxy:
            await self.status(503, P+"api/v1/overview", cookie=cookie, proof=proof)
            self.assertEqual(proxy.call_args.args[1], "v1/overview")

    async def test_cookie_theft_and_proof_split(self):
        cookie,proof=await self.login()
        record=self.gateway.sessions[portal.digest(cookie)]
        self.assertNotIn(cookie,self.gateway.sessions)
        self.assertNotEqual(proof,record["dashboard_proof"])
        # A different HTTPS app could obtain a path-matching cookie. It can't
        # read the 443-origin proof, even if it spoofs the Origin server-side.
        await self.status(401,P+"dashboard",cookie=cookie)
        await self.status(401,P+"api/v1/overview",cookie=cookie,proof="x"*43)
        await self.status(401,P+"dashboard",proof=proof)
        await self.status(401,P+"terminal-ticket","POST",cookie=cookie,origin=portal.ORIGIN)
        await self.status(401,P+"logout","POST",cookie=cookie,origin=portal.ORIGIN)
        await self.status(403,P+"terminal-ticket","POST",cookie=cookie,proof=proof,origin="https://valkyrie.local:9443")
        await self.status(200,P+"dashboard",cookie=cookie,proof=proof)
        self.assertNotIn("Cookie",self.upstream_headers[-1])
        self.assertNotIn("X-Valkyrie-Proof",self.upstream_headers[-1])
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
    async def test_api_proxy_streams_and_checks_origin(self):
        cookie,proof=await self.login()
        from pathlib import Path
        Path(self.gateway.api_enabled).touch()
        body=await self.status(200,P+"api/v1/overview?x=1",cookie=cookie,proof=proof,headers={"X-Evil":"1","Authorization":"x"})
        method,path,headers,_=self.api_seen[-1]
        self.assertEqual((method,path),("GET","/v1/overview?x=1"))
        for h in ("Cookie","X-Valkyrie-Proof","X-Evil","Authorization"):
            self.assertNotIn(h,headers)
        # Writes need the dashboard origin as well as session and proof.
        await self.status(401,P+"api/v1/apps","POST",cookie=cookie,origin=portal.ORIGIN,json={})
        await self.status(403,P+"api/v1/apps","POST",cookie=cookie,proof=proof,origin="https://valkyrie.local:9443",json={})
        await self.status(403,P+"api/v1/apps","POST",cookie=cookie,proof=proof,json={})
        big=b"y"*(5*1024*1024)  # far above the gateway's own 8 KB form limit: streamed, not buffered
        await self.status(201,P+"api/v1/files/upload","POST",cookie=cookie,proof=proof,origin=portal.ORIGIN,data=big,
                          headers={"Content-Type":"application/octet-stream","X-Valkyrie-Name":"a.bin"})
        self.assertEqual(len(self.api_seen[-1][3]),len(big))
        self.assertEqual(self.api_seen[-1][2]["X-Valkyrie-Name"],"a.bin")
        async with await self.req(P+"api/v1/big",cookie=cookie,proof=proof) as r:
            self.assertEqual(len(await r.read()),40*65536)
            self.assertEqual(r.headers["Content-Disposition"],"attachment")
            self.assertNotIn("x=1",r.headers.getall("Set-Cookie",[]))
        for bad in ("api/v1/../internal/verify","api/v1/a//b","api/v2/x","api/v1/%2e%2e/x","api/v1/.hidden","api/v1"):
            async with await self.req(P+bad,cookie=cookie,proof=proof) as r:
                self.assertIn(r.status,(401,404),bad)
        await self.status(404,P+"api/v1/x","OPTIONS",cookie=cookie,proof=proof,origin=portal.ORIGIN)
        # Websockets: proof in the subprotocol, dashboard origin, relayed to the API.
        url=str(self.server.make_url("/")).rstrip("/")+P+"api/v1/vms/web/console"
        hdr={"Host":portal.HOST,"Cookie":portal.COOKIE+"="+cookie}
        with self.assertRaises(Exception):
            await self.client.ws_connect(url,headers={**hdr,"Origin":portal.ORIGIN},protocols=("binary","valkyrie."+"x"*43))
        with self.assertRaises(Exception):
            await self.client.ws_connect(url,headers={**hdr,"Origin":"https://evil.example"},protocols=("binary","valkyrie."+proof))
        ws=await self.client.ws_connect(url,headers={**hdr,"Origin":portal.ORIGIN},protocols=("binary","valkyrie."+proof))
        self.assertEqual(ws.protocol,"binary")
        await ws.send_bytes(b"RFB")
        self.assertEqual((await ws.receive()).data,b"echo:RFB")
        seen=self.api_seen[-1]
        self.assertEqual(seen[0],"WS");self.assertNotIn(proof,seen[2].get("Sec-WebSocket-Protocol",""))
        await ws.close()
        # Only the ticketed download route works with the cookie alone.
        await self.status(200,P+"api/v1/files/download?ticket=abc",cookie=cookie)
        self.assertEqual(self.api_seen[-1][1],"/v1/files/download?ticket=abc")
        await self.status(401,P+"api/v1/files/download?ticket=abc")
        await self.status(401,P+"api/v1/files/list",cookie=cookie)
        await self.status(401,P+"api/v1/files/download","POST",cookie=cookie,origin=portal.ORIGIN)

if __name__=="__main__": unittest.main()

