#!/usr/bin/env python3
"""Make the screenshots in docs/images from a running Valkyrie test server.

Run on a development computer, against a TEST server (never your real one, never with real
data): it signs in, records the shape of the dashboard's API answers, then replays example data
(apps, VMs, monitors) through the real dashboard so no real names, addresses or files appear.
The signed-in account is always shown as "admin"; a picture is refused if the real login name
is visible anywhere on the page.

  pip install playwright pillow && python -m playwright install chromium
  python .github/screenshots/take_screenshots.py --url https://valkyrie.local --user USER
  (the password is asked for; --resolve 192.168.1.100 maps valkyrie.local to a test address)

Writes docs/images/{dashboard,watchdog,watchdog-editor,run-workflow,virtual-machines}.png.
With --film DIR it also writes the parts the video in .github/video is animated from.
Install the current homepage on the test server first, so the pictures show the latest version.
"""
import argparse, asyncio, copy, getpass, json, os, random, sys, tempfile, time
from playwright.async_api import async_playwright
from PIL import Image

ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
ap.add_argument("--url", default="https://valkyrie.local")
ap.add_argument("--user", required=True, help="an account on the TEST server")
ap.add_argument("--resolve", default="", help="IP address to use for the host name in --url")
ap.add_argument("--film", default="", help="also write the full-size pictures and cut-out parts for the video to this folder")
ap.add_argument("--out", default=os.path.join(os.path.dirname(__file__), "..", "..", "docs", "images"))
args = ap.parse_args()
BASE, USER = args.url.rstrip("/"), args.user
PASSWORD = os.environ.get("VALKYRIE_TEST_PASSWORD") or getpass.getpass(f"Password of {USER} on the test server: ")
HOST = BASE.split("//", 1)[1].split("/")[0]
BROWSER_ARGS = ["--no-proxy-server"] + ([f"--host-resolver-rules=MAP {HOST} {args.resolve}"] if args.resolve else [])
TMP = tempfile.mkdtemp()
SHOTS = {}


def shot(name):
    SHOTS[name] = os.path.join(TMP, name + ".png")
    return SHOTS[name]


async def guard(pg):
    """Never save a picture that shows the real account name: the docs always show "admin"."""
    await pg.evaluate("()=>{const a=document.getElementById('accountName');if(a)a.textContent='admin'}")
    texts = [await pg.evaluate("()=>document.body.innerText")]
    for fr in pg.frames[1:]:
        try:
            texts.append(await fr.evaluate("()=>document.body.innerText"))
        except Exception:
            pass
    if USER.lower() != "admin" and any(USER.lower() in t.lower() for t in texts):
        sys.exit(f"Refused: the login name is visible on {pg.url}. Use an account called admin, or hide it.")


async def record():
    """The test server's own answers, as templates for the example data."""
    rec = {}
    async with async_playwright() as p:
        b = await p.chromium.launch(args=BROWSER_ARGS)
        ctx = await b.new_context(viewport={"width": 1440, "height": 900}, ignore_https_errors=True)
        pg = await ctx.new_page()

        async def on_resp(r):
            if "/api/v1/" in r.url and r.request.method == "GET":
                try:
                    rec[r.url.split("/api/v1/")[1]] = await r.json()
                except Exception:
                    pass
        pg.on("response", lambda r: asyncio.ensure_future(on_resp(r)))
        await pg.goto(BASE + "/"); await pg.fill("#user", USER); await pg.fill("#pass", PASSWORD); await pg.press("#pass", "Enter")
        await pg.wait_for_selector("#cpuPct"); await pg.wait_for_timeout(5000)
        for name in ("watchdog", "vms"):
            await pg.goto(BASE + "/#" + name); await pg.wait_for_timeout(3000)
        await b.close()
    for need in ("overview", "vms", "watchdog"):
        if need not in rec:
            sys.exit(f"The test server did not answer {need}: is it running and up to date?")
    return rec


rec = asyncio.run(record())

GB=1024**3; now=time.time()
o=copy.deepcopy(rec['overview'])
o['system']={'sampled_at':now,'cpu':{'percent':23.0,'cores':16,'load':[2.1,1.8,1.6],'temp':52},
 'memory':{'percent':41.0,'used':int(13.1*GB),'total':32*GB},
 'storage':{'percent':38.0,'used':int(390*GB),'total':int(1030*GB),'mounts':[
   {'mount':'/mnt/disk-nvme0n1p1','fstype':'ext4','used':int(372*GB),'total':int(931*GB),'percent':40.0},
   {'mount':'/mnt/disk-sdb1','fstype':'ext4','used':int(1.42*1024*GB),'total':int(3.6*1024*GB),'percent':39.4},
   {'mount':'/media/usb','fstype':'vfat','used':int(2.1*GB),'total':int(14.5*GB),'percent':14.5}]},
 'network':{'rx_rate':38_400_000,'tx_rate':6_100_000,'rx_total':412*GB,'tx_total':96*GB},'gpu':[],'uptime':864000*1.7}
def ct(name,image,project,ports,cpu,mem):
    return {'name':name,'image':image,'state':'running','status':'Up 6 days','project':project,'ports':[{'host':h,'guest':g,'proto':'tcp'} for h,g in ports],'cpu':cpu,'mem':int(mem*1024**2),'mem_limit':32*GB}
o['docker']['containers']=[ct('jellyfin','jellyfin/jellyfin:10.11','media',[(8096,8096)],12,640),ct('immich-server','ghcr.io/immich-app/immich-server:release','photos',[(2283,2283)],7,1180),
 ct('nextcloud','nextcloud:31','cloud',[(8443,443)],3,420),ct('homeassistant','ghcr.io/home-assistant/home-assistant:stable','home',[(8123,8123)],2,380),
 ct('vaultwarden','vaultwarden/server:latest','security',[(8222,80)],1,40),ct('postgres','postgres:18','database',[],1,210)]
vms=o['vms']['vms']; base=vms[1]
def vm(name,os_,cpus,mem,disk,ip,cpu,used,desc=''):
    v=copy.deepcopy(base); v.update(accel='kvm',name=name,os=os_,cpus=cpus,memory=mem,disk_gb=disk,state='running',description=desc,cpu=cpu,rss=used,guest_mem=used,ips=[ip],autostart=True,storage='disk:disk-nvme0n1p1',firmware='uefi',secure_boot=os_=='windows',tpm=os_=='windows')
    v['network']={'mode':'routed','forwards':[],'ip':ip}; v['nics']=[{'mac':'52:54:00:12:34:56','model':'virtio','mode':'routed','ip':ip,'forwards':[],'firewall':True,'link_up':True,'boot':0}]
    return v
o['vms']['vms']=[vm('win-server','windows',4,8192,125,'192.168.1.100',21,int(2.3*GB),'qBittorrent and Windows-only tools'),vm('ubuntu-dev','linux',4,4096,64,'192.168.1.101',6,int(1.1*GB),'Development box')]
def app(key,name,cat,port,icon,kind='container',host='',vm_=''):
    return {'key':key,'name':name,'detected_name':name,'category':cat,'kind':kind,'ports':[{'port':port,'scheme':'http','status':'online'}],'status':'online','source':'discovered','icon':icon,'image':'','detected_category':cat,'icon_slug':'','port':port,'host':host,'vm':vm_,'scheme':'http','path':'/','hidden':False,'edited':False,'icon_mode':'auto','auto_slug':None}
o['apps']=[app('c:jellyfin','Jellyfin','Media',8096,'JF'),app('c:immich','Immich','Photos',2283,'IM'),app('c:nextcloud','Nextcloud','Cloud',8443,'NC'),
 app('c:ha','Home Assistant','Home',8123,'HA'),app('c:vw','Vaultwarden','Security',8222,'VW'),app('vm:win-server.8080','qBittorrent WebUI','Virtual machines',8080,'QB','vm','192.168.1.100','win-server')]
o['shares']={'installed':True,'running':True,'shares':[{'name':'media','path':'/mnt/disk-sdb1/media','comment':'Movies and shows','access':{},'guest':False,'hidden':False},{'name':'backups','path':'/mnt/disk-nvme0n1p1/backups','comment':'','access':{},'guest':False,'hidden':False}],'users':[],'sessions':[{}],'clients':{},'open_files':2}
o['error']=None; o['scanned_at']=now
notes={'items':[{'id':3,'time':int(now-600),'level':'ok','source':'updates','title':'Installed 4 security updates','body':'','link':'#updates','key':'u','read':False},
 {'id':2,'time':int(now-7200),'level':'ok','source':'watchdog','title':'Nextcloud is UP','body':'HTTP 200 in 41 ms','link':'#watchdog','key':'w','read':True}],'unread':1}
vmsp=copy.deepcopy(rec['vms']); vmsp['vms']=o['vms']['vms']
c=vmsp['caps']; c.update(kvm=True,cpu_virt=True,iommu=True,cpus=16,memory=32*GB,mem_available=18*GB,bridge=False,nested=False)
c['stores']={'disk:disk-nvme0n1p1':True,'disk:disk-sdb1':True,'ram':True,'usb':True}
c['store_list']=[{'id':'disk:disk-nvme0n1p1','label':'nvme0n1p1 (/mnt/disk-nvme0n1p1)','free':559*GB,'available':True,'reason':'','iso_only':False},
 {'id':'disk:disk-sdb1','label':'sdb1 (/mnt/disk-sdb1)','free':int(2.2*1024*GB),'available':True,'reason':'','iso_only':False},
 {'id':'usb','label':'Boot USB (/media/usb)','free':12*GB,'available':True,'reason':'','iso_only':True},
 {'id':'ram','label':'RAM (temporary: gone after a reboot)','free':16*GB,'available':True,'reason':'','iso_only':False}]
c['net']={'uplink':'wlan0','wireless':True,'subnet':'192.168.1.0/24','host_ip':'192.168.1.50','gateway':'192.168.1.1'}
vmsp['isos']=[{'id':'usb:Win11_24H2_English_x64.iso','store':'usb','name':'Win11_24H2_English_x64.iso','size':int(5.4*GB)},{'id':'disk:disk-nvme0n1p1:ubuntu-24.04-desktop-amd64.iso','store':'disk:disk-nvme0n1p1','name':'ubuntu-24.04-desktop-amd64.iso','size':int(5.9*GB)}]
for v in vmsp['vms']: v['iso']=''
random.seed(4)
def mon(id_,name,check,summary,state,detail,ms,flow,up=1.0,group=''):
    bar=[1]*49
    if up<1:
        for i in random.sample(range(49),max(1,int((1-up)*49*3))): bar[i]=0
    if state=='down': bar[-3:]=[0,0,0]
    return {'id':id_,'name':name,'group':group,'enabled':True,'interval':60,'timeout':10,'fail_after':2,'recover_after':1,'check':check,'flow':flow,'summary':summary,'state':state,'detail':detail,
            'checked':int(now-20),'ms':ms,'since':int(now-86400*3),'action':'','fails':0 if state=='up' else 3,'has_secret':False,'running':False,'last_run':None,'mounted':False,
            'uptime_24h':up,'uptime_7d':min(1,up+0.003),'avg_ms':ms,'bar':bar}
def simple():
    return {'nodes':[{'id':'trigger','type':'trigger','x':80,'y':220},{'id':'n1','type':'notify','x':420,'y':60,'level':'auto'},{'id':'n2','type':'notify','x':420,'y':340,'level':'auto'}],
            'edges':[{'from':'trigger','port':'up','to':'n1'},{'from':'trigger','port':'down','to':'n2'}]}
rich={'nodes':[{'id':'trigger','type':'trigger','x':60,'y':260},
  {'id':'n1','type':'notify','x':430,'y':60,'level':'auto','title':'{{name}} is back'},
  {'id':'w','type':'wait','x':430,'y':300,'seconds':120},
  {'id':'c','type':'check','x':750,'y':300,'check':{'kind':'ping','host':'192.168.1.1','count':3,'max_loss':0},'timeout':10},
  {'id':'r','type':'restart','x':1070,'y':190,'targets':[{'kind':'container','name':'nextcloud'}]},
  {'id':'h','type':'webhook','x':1070,'y':420,'service':'ntfy','host':'ntfy.sh','has_secret':True,'title':'Network down: {{name}}'},
  {'id':'m','type':'email','x':1390,'y':190,'smtp_host':'smtp.gmail.com','from':'valkyrie@example.com','to':'me@example.com','tls':'starttls'}],
 'edges':[{'from':'trigger','port':'up','to':'n1'},{'from':'trigger','port':'down','to':'w'},{'from':'w','port':'next','to':'c'},
  {'from':'c','port':'passed','to':'r'},{'from':'c','port':'failed','to':'h'},{'from':'r','port':'next','to':'m'}]}
wd=copy.deepcopy(rec['watchdog'])
wd['monitors']=[mon('nextcloud','Nextcloud',{'kind':'http','url':'https://cloud.home.lan/status.php','method':'GET','status':'200-399'},'GET https://cloud.home.lan/status.php → 200-399','up','HTTP 200 in 41 ms',41,rich,0.998,'Apps'),
 mon('jellyfin','Jellyfin',{'kind':'container','name':'jellyfin'},'Container jellyfin running','up','Up 6 days',0,simple(),1.0,'Media'),
 mon('windows-media','Windows media share',{'kind':'smb','host':'192.168.1.100','share':'Media','username':'media'},'//192.168.1.100/Media','up','Share answers · mounted',18,simple(),0.991,'Media'),
 mon('router','Router',{'kind':'ping','host':'192.168.1.1','count':3},'Ping 192.168.1.1 ×3','up','3 of 3 replies, average 1.2 ms',1.2,simple(),1.0,'Network'),
 mon('nvme-space','NVMe free space',{'kind':'disk_space','path':'/mnt/disk-nvme0n1p1','free_pct':15},'/mnt/disk-nvme0n1p1 keeps at least 15% free','up','60% free (559 GB of 931 GB)',0,simple(),1.0,'Storage'),
 mon('home-assistant','Home Assistant',{'kind':'http','url':'http://192.168.1.50:8123','method':'GET','status':'200-399'},'GET http://192.168.1.50:8123 → 200-399','up','HTTP 200 in 22 ms',22,simple(),0.995,'Home'),
 mon('backup-nas','Offsite backup NAS',{'kind':'tcp','host':'nas.example.net','port':22},'TCP nas.example.net:22','down','Port 22 does not answer',0,simple(),0.93,'Storage')]
wd['counts']={'all':7,'down':1,'up':6,'paused':0}
wd['events']=[]
# More pages, only for the video.
def part(name, path, size, fstype, mounts, used, boot=False, persisted=""):
    return {"name": name, "path": path, "number": 1, "start": 1048576, "size": size, "fstype": fstype, "label": "", "uuid": "", "partlabel": "",
            "mounts": mounts, "swap": False, "holders": [], "fs_size": size, "fs_used": used, "persisted": persisted, "type": "", "type_name": "Linux filesystem",
            "attrs": "", "boot": boot, "role": ""}


def disk(name, model, transport, size, parts, rotational=False, removable=False, protected=False, reason=""):
    return {"name": name, "path": "/dev/" + name, "model": model, "serial": "", "transport": transport, "size": size, "sector": 512, "rotational": rotational,
            "removable": removable, "read_only": False, "table": "gpt", "whole": None, "parts": parts, "free": [], "protected": protected, "reason": reason, "in_use": True}


disks = {"disks": [
    disk("nvme0n1", "NVMe SSD 1TB", "nvme", 931 * GB, [part("nvme0n1p1", "/dev/nvme0n1p1", 931 * GB, "ext4", ["/mnt/disk-nvme0n1p1"], 372 * GB, persisted="/mnt/disk-nvme0n1p1")]),
    disk("sdb", "Hard disk 4TB", "sata", int(3.6 * 1024 * GB), [part("sdb1", "/dev/sdb1", int(3.6 * 1024 * GB), "ext4", ["/mnt/disk-sdb1"], int(1.42 * 1024 * GB), persisted="/mnt/disk-sdb1")], rotational=True),
    disk("sda", "USB stick 16GB", "usb", int(14.5 * GB), [part("sda1", "/dev/sda1", int(14.5 * GB), "vfat", ["/media/usb"], int(2.1 * GB), boot=True)], removable=True, protected=True, reason="Boot USB")]}
shares = {"installed": True, "running": True, "error": "", "host": "valkyrie.local", "allowed": "192.168.1.0/24", "roots": ["/mnt", "/home/admin"], "open_files": 2,
          "shares": [{"name": "media", "path": "/mnt/disk-sdb1/media", "comment": "Movies and shows", "access": {"anna": "rw", "tv": "ro"}, "guest": False, "hidden": False},
                     {"name": "photos", "path": "/mnt/disk-nvme0n1p1/photos", "comment": "Family photos", "access": {"anna": "rw", "sam": "rw"}, "guest": False, "hidden": False},
                     {"name": "backups", "path": "/mnt/disk-nvme0n1p1/backups", "comment": "", "access": {"sam": "rw"}, "guest": False, "hidden": False}],
          "users": [{"name": "anna", "shares": ["media", "photos"]}, {"name": "sam", "shares": ["photos", "backups"]}, {"name": "tv", "shares": ["media"]}],
          "sessions": [{"user": "tv", "machine": "192.168.1.31", "protocol": "SMB3_11", "share": "media"}, {"user": "anna", "machine": "192.168.1.24", "protocol": "SMB3_11", "share": "photos"}],
          "clients": {"media": 1, "photos": 1}}
FILM = {"disks": disks, "shares": shares}


async def cut_out(pg, selector, prefix, base):
    """Each matching element as its own picture, and the page without them (base)."""
    boxes = []
    view = pg.viewport_size
    for i, el in enumerate(await pg.locator(selector).all()):
        b = await el.bounding_box()
        if not b or b["y"] >= view["height"]:
            continue
        clip = {"x": b["x"], "y": b["y"], "width": b["width"], "height": min(b["height"], view["height"] - b["y"])}
        await pg.screenshot(path=os.path.join(args.film, f"{prefix}{len(boxes)}.png"), clip=clip)
        boxes.append(clip)
    style = await pg.add_style_tag(content=selector + "{visibility:hidden!important}" + ",".join(s + " *" for s in selector.split(",")) + "{visibility:hidden!important}")
    await pg.screenshot(path=os.path.join(args.film, base + ".png"))
    await style.evaluate("e=>e.remove()")
    return boxes


async def main():
    async with async_playwright() as p:
        b=await p.chromium.launch(args=BROWSER_ARGS)
        ctx=await b.new_context(viewport={'width':1440,'height':900},device_scale_factor=2,ignore_https_errors=True); pg=await ctx.new_page()
        async def route(r):
            u=r.request.url.split('/api/v1/')[1]
            body={'overview':o,'notifications':notes,'vms':vmsp,'watchdog':wd}.get(u.split('?')[0])
            if u.startswith('watchdog/history'): body={'runs':[],'events':[]}
            if u.startswith('watchdog/targets'): body={'containers':[{'name':'nextcloud'},{'name':'jellyfin'}],'projects':[],'vms':[],'services':[],'nodes':[]}
            if args.film and u.split('?')[0] in FILM: body=FILM[u.split('?')[0]]
            if args.film and u=='migrate': body={'running':False,'history':[]}
            if body is None: return await r.continue_()
            await r.fulfill(status=200,content_type='application/json',body=json.dumps(body))
        await pg.goto(BASE + '/'); await pg.fill('#user', USER); await pg.fill('#pass', PASSWORD); await pg.press('#pass','Enter')
        await pg.wait_for_selector('#cpuPct')
        await ctx.route('**/api/v1/**',route)
        await pg.reload(); await pg.wait_for_selector('#cpuPct'); await pg.wait_for_timeout(7000)
        await pg.evaluate("()=>{const a=document.getElementById('accountName');if(a)a.textContent='admin'}")
        await guard(pg); await pg.screenshot(path=shot('dashboard'))
        film={}
        if args.film:
            os.makedirs(args.film,exist_ok=True)
            film['dashboard']=await cut_out(pg,'.res,.appcard,.wpanel','dash','dash-base')
        await pg.evaluate("()=>window.scrollTo(0,520)"); await pg.wait_for_timeout(800); await guard(pg); await pg.screenshot(path=shot('dashboard-lower'))
        await pg.goto(BASE + '/#vms'); await pg.wait_for_timeout(4000); await guard(pg); await pg.screenshot(path=shot('virtual-machines'))
        await pg.goto(BASE + '/#watchdog'); await pg.wait_for_timeout(3000); await guard(pg); await pg.screenshot(path=shot('watchdog'))
        await pg.locator('.wd-row').first.get_by_role('button', name='Edit workflow').click(); await pg.wait_for_selector('#wfEditor[open]'); await pg.wait_for_timeout(600)
        await pg.click('#wfFit'); await pg.wait_for_timeout(500); await guard(pg); await pg.screenshot(path=shot('watchdog-editor'))
        if args.film:
            film['wires']=await pg.evaluate("""()=>[...document.querySelectorAll('#wfWires path')].filter(p=>!p.classList.contains('hit')&&getComputedStyle(p).stroke!=='none').map(p=>{const m=p.getScreenCTM();return {d:p.getAttribute('d'),m:[m.a,m.b,m.c,m.d,m.e,m.f],stroke:getComputedStyle(p).stroke}})""")
            film['editor']=await cut_out(pg,'.wf-node','node','editor-nowires')
            style=await pg.add_style_tag(content='#wfWorld{visibility:hidden!important}#wfWorld *{visibility:hidden!important}')
            await pg.screenshot(path=os.path.join(args.film,'editor-base.png')); await style.evaluate('e=>e.remove()')
        await pg.click('#wfRunBtn'); await pg.wait_for_selector('#wfTest[open]'); await pg.wait_for_timeout(400); await guard(pg); await pg.screenshot(path=shot('run-workflow'))
        if args.film:
            await pg.click('#wfTestCancel'); await pg.click('#wfBack')
            for name in ('disks','shares'):
                await pg.goto(BASE + '/#' + name); await pg.wait_for_timeout(2500); await guard(pg); await pg.screenshot(path=os.path.join(args.film,name+'.png'))
            json.dump(film,open(os.path.join(args.film,'boxes.json'),'w'))
        await b.close()



asyncio.run(main())
os.makedirs(args.out, exist_ok=True)
for name, path in SHOTS.items():
    if args.film:
        Image.open(path).save(os.path.join(args.film, name + ".png"))
    if name == "dashboard-lower":
        continue
    im = Image.open(path).convert("RGB")
    im = im.resize((1600, int(im.height * 1600 / im.width)), Image.LANCZOS)
    im.quantize(colors=256, method=Image.Quantize.MEDIANCUT, dither=Image.Dither.NONE).save(os.path.join(args.out, name + ".png"), optimize=True)
    print("wrote", os.path.join(args.out, name + ".png"))
