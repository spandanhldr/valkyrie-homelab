import json
import os
import tempfile
import unittest
from pathlib import Path
import django

os.environ['DJANGO_SETTINGS_MODULE']='homepage.settings'
django.setup()
from django.test import Client
from unittest.mock import patch
from homepage import discovery as d

class HomepageTests(unittest.TestCase):
    def test_settings(self):
        cfg=d.read_config()
        self.assertEqual(cfg['dashboard_port'],80)
        ports=[x['port'] for x in cfg['links']]
        self.assertEqual(len(ports),len(set(ports)))
        self.assertTrue(cfg['title'].strip())
        self.assertTrue({443,9444,9445}.issubset(cfg['exclude_ports']))

    def test_lan(self):
        c=Client(HTTP_HOST='valkyrie.local')
        self.assertContainsPage(c.get('/'))
        self.assertIn('services',c.get('/api/services/').json())
        self.assertEqual(c.get('/',REMOTE_ADDR='203.0.113.5').status_code,403)

    def test_host_controls(self):
        c=Client(HTTP_HOST='valkyrie.local')
        with patch('homepage.views.socket.gethostname',return_value='valkyrie'):
            page=c.get('/').content
        for value in (b'VALKYRIE',b'id="terminalButton"',b':9445/',b'/power/reboot',b'/power/poweroff',b'id="accountButton"',b'action="/__valkyrie/logout"',b'X-Valkyrie-Proof'):
            self.assertIn(value,page)
        self.assertEqual(c.post('/power/reboot').status_code,404)

    def test_sidebar_navigation(self):
        c=Client(HTTP_HOST='valkyrie.local')
        page=c.get('/').content
        for item in (b'id="sidebarToggle"',b'aria-controls="sidebarNav"',
                     b'aria-expanded="true"',b'valkyrie.sidebar.collapsed',
                     b'id="sidebarNav"',b'aria-label="Overview"',
                     b'aria-label="Deployment logs"',b'aria-label="Docker install"'):
            self.assertIn(item,page)

    def test_sidebar_order_and_docker_mark(self):
        page = Client(HTTP_HOST='valkyrie.local').get('/').content
        sidebar = page.split(b'id="sidebarNav"', 1)[1].split(b'</nav>', 1)[0]
        order = (b'id="homeTab"', b'id="filesTab"', b'id="installTab"', b'id="vmTab"', b'id="logTab"')
        positions = [sidebar.index(item) for item in order]
        self.assertEqual(positions, sorted(positions))
        self.assertIn(b'class="docker-mark"', sidebar)
        self.assertIn(b'nav a svg.docker-mark{fill:currentColor;stroke:none}', page)
        self.assertNotIn(b'M12 3v12m-5-5 5 5 5-5', sidebar)

    def test_full_window_files_workspace(self):
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        # The standalone action stays available in the host toolbar; the Files
        # view itself has no redundant heading or margin-producing wrapper.
        hosttools=page.split(b'<div class="hosttools"',1)[1].split(b'<aside id="sidebar"',1)[0]
        self.assertIn(b'id="filesDirect"',hosttools)
        self.assertIn(b'aria-label="Open standalone file manager" hidden',hosttools)
        files=page.split(b'<section id="filesView"',1)[1].split(b'</section>',1)[0]
        self.assertIn(b'id="filesFrame"',files)
        self.assertNotIn(b'<header',files)
        self.assertIn(b"classList.toggle('files-mode',view==='files')",page)
        self.assertIn(b":root.files-mode main{",page)
        self.assertIn(b"max-width:none;padding:0;overflow:hidden",page)
        self.assertIn(b":root.files-mode #filesView iframe{flex:1 1 0;min-height:0",page)

    def test_integrated_admin_panels(self):
        c=Client(HTTP_HOST='valkyrie.local')
        page=c.get('/').content
        for item in (b'href="#docker"',b'id="dockerView"',b'id="dockerFrame"',
                     b'id="terminalPanel"',b'id="terminalFrame"',b'id="terminalClose"',
                     b'id="terminalMinimize"',b'id="terminalExpand"',b'tmux keeps running',b'adminOrigin(9444)',
                     b'adminOrigin(9445)',b'secureDashboard',b'sandbox="allow-scripts allow-same-origin allow-forms"'):
            self.assertIn(item,page)
        self.assertNotIn(b'id="terminalButton" href="https://',page)
        for path in ('/embedded','/install/ram/0/demo','/power/reboot'):
            self.assertEqual(c.post(path).status_code,404)

    def test_overview_section_order(self):
        page = Client(HTTP_HOST='valkyrie.local').get('/').content
        markers = (b'id="overview"', b'id="resources"', b'<section class="apps" aria-label="Apps">',
                   b'<div class="workloads">', b'id="vmPanel"', b'id="ctPanel"', b'id="dockerView"')
        positions = [page.index(marker) for marker in markers]
        self.assertEqual(positions, sorted(positions))

    def test_apps_has_no_metadata_footer(self):
        page = Client(HTTP_HOST='valkyrie.local').get('/').content
        self.assertNotIn(b'Docker metadata:', page)
        self.assertNotIn(b'Apps are detected from running containers and open ports', page)
        self.assertNotIn(b"$('docker')", page)
        self.assertIn(b'id="error"', page)

    def test_system_metrics(self):
        c=Client(HTTP_HOST='valkyrie.local')
        c.get('/api/services/')
        sysdata=c.get('/api/services/').json()['system']
        for key in ('cpu','memory','storage','network','uptime'):
            self.assertIn(key,sysdata)
        self.assertTrue(0<=sysdata['cpu']['percent']<=100)
        self.assertGreater(sysdata['memory']['total'],0)
        self.assertGreaterEqual(sysdata['network']['rx_rate'],0)
        for mount in sysdata['storage']['mounts']:
            self.assertNotIn(mount['fstype'],('tmpfs','proc','overlay'))
            self.assertEqual(set(mount),{'mount','fstype','used','total','percent'})
        page=c.get('/').content
        for item in (b'id="resources"',b'id="cpuRing"',b'id="ramRing"',b'id="diskRing"',
                     b'id="netSpark"',b'renderSystem(backend?.system||data.system',
                     b"authFetch('api/v1/overview')",b'mergeInventory(backend?.docker,data.containers)'):
            self.assertIn(item,page)
        self.assertEqual(c.get('/api/services/',REMOTE_ADDR='203.0.113.5').status_code,403)

    def test_metrics_degrade(self):
        from homepage import metrics
        with patch.object(metrics.psutil,'virtual_memory',side_effect=OSError), \
             patch.object(metrics.psutil,'net_io_counters',side_effect=OSError):
            data=metrics.system()
        self.assertIsNone(data['memory'])
        self.assertIsNone(data['network'])
        self.assertIsNotNone(data['cpu'])

    def assertContainsPage(self,response):
        self.assertEqual(response.status_code,200)
        self.assertIn(b'api/services/',response.content)

    def test_cache(self):
        with tempfile.TemporaryDirectory() as tmp:
            path=Path(tmp)/'cache'
            d.write_json(path,{'hello':1})
            t=path.stat().st_mtime_ns
            d.write_json(path,{'hello':1})
            self.assertEqual(path.stat().st_mtime_ns,t)


class DeploymentTests(unittest.TestCase):
    def test_history(self):
        from unittest.mock import patch
        from homepage import deployments as d
        from zipfile import ZipFile
        with tempfile.TemporaryDirectory() as tmp:
            base=Path(tmp)
            a,b='1'*40,'2'*40
            meta=json.dumps({'source':'c'*40,'actor':'tester'})
            with ZipFile(base/'current.zip','w') as z:
                z.comment=a.encode()
                z.writestr('release.json',meta)
            (base/'release.json').write_text(meta)
            log=base/'launcher.log'
            with patch.multiple(d,LOG=log,STORE=base,APP=base):
                self.assertEqual(d.history()['active'],a)
                log.write_text(f'Healthy homepage {a}\nSaved on USB {a}\n'
                               f'Rejecting release {b} secret-data\n'
                               f'Healthy homepage {a}\nWARNING: secret-data')
                c=Client(HTTP_HOST='valkyrie.local')
                r=c.get('/api/deployments/')
                self.assertEqual(r.status_code,200)
                self.assertNotIn(b'secret-data',r.content)
                rows=r.json()['records']
                self.assertEqual([x['status'] for x in rows],['active','rejected'])
                self.assertEqual(rows[0]['actor'],'tester')
                self.assertTrue(rows[0]['saved'])
                self.assertEqual(c.get('/api/deployments/',REMOTE_ADDR='203.0.113.5').status_code,403)
                self.assertEqual(c.post('/api/deployments/').status_code,405)

    def test_favicon(self):
        c=Client(HTTP_HOST='valkyrie.local')
        self.assertIn(b'/favicon.ico?v=2', c.get('/').content)
        self.assertEqual(c.get('/favicon.ico?v=2')['Content-Type'],'image/svg+xml')


class PortableHostTests(unittest.TestCase):
    """Other installs use their own hostname and fork, not the reference server's."""
    def test_hostname_and_repo(self):
        from homepage import views
        c=Client(HTTP_HOST='localhost')
        with patch('homepage.views.socket.gethostname',return_value='Odin'), \
             patch.object(views,'repository',return_value='alice/my-lab'):
            page=c.get('/').content
        self.assertIn(b"const secureHost='odin.local'",page)
        self.assertIn(b'https://odin.local:9444/power/reboot',page)
        self.assertIn(b'github.com/alice/my-lab/actions',page)
        self.assertNotIn(b'valkyrie.local',page)
        self.assertNotIn(b'spandanhldr',page)
        self.assertNotIn(b'192.168.1.100',page)

    def test_repository_validation(self):
        from homepage import views
        with tempfile.TemporaryDirectory() as tmp:
            base=Path(tmp)/'homepage'; base.mkdir()
            release=Path(tmp)/'release.json'
            with patch.object(views,'__file__',str(base/'views.py')):
                self.assertEqual(views.repository(),'')
                release.write_text(json.dumps({'repository':'alice/my-lab'}))
                self.assertEqual(views.repository(),'alice/my-lab')
                release.write_text(json.dumps({'repository':'x/y"><script>'}))
                self.assertEqual(views.repository(),'')


class GpuMetricsTests(unittest.TestCase):
    def test_sysfs_and_nvidia(self):
        from homepage import metrics
        with tempfile.TemporaryDirectory() as tmp:
            drm=Path(tmp)
            def put(rel,value):
                f=drm/rel; f.parent.mkdir(parents=True,exist_ok=True); f.write_text(value)
            put('card0/device/vendor','0x8086'); put('card0/device/uevent','DRIVER=i915\n')
            put('card0/gt_act_freq_mhz','900'); put('card0/gt_RP0_freq_mhz','1400')
            put('card0/power/rc6_residency_ms','0')
            (drm/'card0-HDMI-A-1').mkdir()
            put('card1/device/vendor','0x1002'); put('card1/device/uevent','DRIVER=amdgpu\n')
            put('card1/device/gpu_busy_percent','37'); put('card1/device/mem_info_vram_used','1024')
            put('card1/device/mem_info_vram_total','4096'); put('card1/device/pp_dpm_sclk','0: 500Mhz\n1: 1800Mhz *\n2: 2600Mhz\n')
            put('card1/device/hwmon/hwmon1/temp1_input','61000'); put('card1/device/hwmon/hwmon1/power1_average','45300000')
            smi=type('R',(),{'stdout':'NVIDIA GeForce RTX 3060, 12, 1500, 12288, 48, [N/A], 1320, 2100\n'})
            with patch.object(metrics,'DRM',drm), patch.object(metrics.shutil,'which',return_value='/usr/bin/nvidia-smi'), \
                 patch.object(metrics.subprocess,'run',return_value=smi):
                metrics._gpu()
                put('card0/power/rc6_residency_ms','0')  # no RC6 sleep since last sample => fully busy
                import time; time.sleep(0.3)
                intel,amd,nv=metrics._gpu()
        self.assertEqual((intel['name'],intel['freq'],intel['freq_max'],intel['util']),('Intel Graphics',900,1400,100))
        self.assertEqual((amd['util'],amd['freq'],amd['freq_max'],amd['temp'],amd['power']),(37,1800,2600,61.0,45.3))
        self.assertEqual((amd['vram_used'],amd['vram_total']),(1024,4096))
        self.assertEqual((nv['name'],nv['util'],nv['power'],nv['vram_total']),('GeForce RTX 3060',12.0,None,12288*1024*1024))

    def test_no_gpu(self):
        from homepage import metrics
        with tempfile.TemporaryDirectory() as tmp, patch.object(metrics,'DRM',Path(tmp)), \
             patch.object(metrics.shutil,'which',return_value=None):
            self.assertEqual(metrics._gpu(),[])
        page=Client(HTTP_HOST='valkyrie.local').get('/').content
        self.assertIn(b'id="gpuCard" hidden',page)


SVG = b'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10"/></svg>'
META = {'jellyfin': {'base': 'svg', 'aliases': []}, 'portainer': {'base': 'svg', 'aliases': ['portainer-ce']},
        'qbittorrent': {'base': 'svg', 'aliases': ['qbit']}, 'n8n': {'base': 'png', 'aliases': []}}


def fake_get(url, limit):
    if url.endswith('/metadata.json'):
        return json.dumps(META).encode(), 'application/json'
    if url.endswith('.svg') and url.rsplit('/', 1)[-1][:-4] in META:
        return SVG, 'image/svg+xml'
    if url.endswith('/n8n.png'):
        return b'\x89PNG\r\n\x1a\nfake', 'image/png'
    raise OSError('404')


class AppsTests(unittest.TestCase):
    """Apps come from running containers; card edits are saved and validated."""
    def setUp(self):
        from homepage import apps
        self.apps = apps
        self.tmp = tempfile.TemporaryDirectory()
        root = Path(self.tmp.name)
        (root / 'state').mkdir()
        (root / 'docker.json').write_text(json.dumps([
            {'8096': 'jellyfin', '9443': 'portainer', '8080': 'qbit', '6881': 'qbit'}, 'Ready',
            [{'name': 'jellyfin', 'image': 'lscr.io/linuxserver/jellyfin:latest', 'state': 'running', 'project': 'media', 'ports': []},
             {'name': 'portainer', 'image': 'portainer/portainer-ce:2.21', 'state': 'running', 'project': '', 'ports': []},
             {'name': 'qbit', 'image': 'lscr.io/linuxserver/qbittorrent', 'state': 'running', 'project': 'media', 'ports': []}]]))
        self.patches = [patch.object(d, 'RUNTIME', root / 'state'), patch.object(apps, '_get', side_effect=fake_get),
                        patch.object(d, 'VM_STATUS', root / 'none.json')]
        for p in self.patches:
            p.start()
        self.services = [
            {'name': 'jellyfin', 'port': 8096, 'scheme': 'http', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'},
            {'name': 'portainer', 'port': 9443, 'scheme': 'https', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'},
            {'name': 'qbit', 'port': 8080, 'scheme': 'http', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'},
            {'name': 'qbit', 'port': 6881, 'scheme': 'http', 'status': 'unverified', 'source': 'discovered', 'category': 'Discovered'},
            {'name': 'Web service 3000', 'port': 3000, 'scheme': 'http', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'}]

    def tearDown(self):
        for p in self.patches:
            p.stop()
        self.tmp.cleanup()

    def build(self):
        containers = d.container_status()
        apps, logos = self.apps.build(self.services, containers)
        return {a['key']: a for a in apps}, logos

    def test_no_hardcoded_links(self):
        self.assertEqual(d.read_config()['links'], [])

    def test_grouped_by_container_with_auto_logos(self):
        self.apps.icon_index()
        for slug in ('jellyfin', 'portainer', 'qbittorrent'):
            self.apps.fetch_icon(slug)
        apps, logos = self.build()
        self.assertEqual(set(apps), {'c:jellyfin', 'c:portainer', 'c:qbit', 'port:3000'})
        self.assertEqual([p['port'] for p in apps['c:qbit']['ports']], [8080, 6881])
        self.assertEqual(apps['c:jellyfin']['category'], 'Media')
        self.assertEqual(apps['c:portainer']['auto_slug'], 'portainer')   # portainer-ce -> portainer
        self.assertEqual(apps['c:qbit']['auto_slug'], 'qbittorrent')      # image name wins over container name
        self.assertTrue(logos[apps['c:jellyfin']['logo']].startswith('data:image/svg+xml;base64,'))
        self.assertNotIn('logo', apps['port:3000'])

    def test_offline_icon_library_never_blocks(self):
        with patch.object(self.apps, '_get', side_effect=OSError('offline')), \
             patch.object(self.apps, '_background'):
            apps, logos = self.build()
        self.assertEqual(logos, {})
        self.assertEqual(apps['c:jellyfin']['icon'], 'JE')

    def test_edits(self):
        self.apps.update({'key': 'c:qbit', 'title': 'Torrents', 'category': 'Downloads', 'port': 6881,
                          'scheme': 'https', 'path': '/web', 'hidden': True, 'icon_mode': 'library', 'slug': 'n8n'})
        apps, logos = self.build()
        q = apps['c:qbit']
        self.assertEqual((q['name'], q['category'], q['port'], q['scheme'], q['path'], q['hidden']),
                         ('Torrents', 'Downloads', 6881, 'https', '/web', True))
        self.assertTrue(logos[q['logo']].startswith('data:image/png;base64,'))
        self.apps.update({'key': 'c:qbit', 'reset': True})
        self.assertEqual(self.build()[0]['c:qbit']['name'], 'Qbit')

    def test_upload_validation(self):
        import base64
        good = 'data:image/svg+xml;base64,' + base64.b64encode(SVG).decode()
        self.apps.update({'key': 'c:jellyfin', 'icon_mode': 'upload', 'icon_data': good})
        apps, logos = self.build()
        self.assertEqual(logos[apps['c:jellyfin']['logo']], good)
        bad = [{'icon_mode': 'upload', 'icon_data': 'data:text/html;base64,PGI+'},
               {'icon_mode': 'upload', 'icon_data': 'data:image/png;base64,' + base64.b64encode(b'notpng').decode()},
               {'icon_mode': 'upload', 'icon_data': 'data:image/png;base64,' + base64.b64encode(b'\x89PNG' + b'0' * 210000).decode()},
               {'path': 'javascript:alert(1)'}, {'path': '//evil.example'}, {'scheme': 'ftp'}, {'port': 70000},
               {'title': 'x' * 41}, {'icon_mode': 'library', 'slug': '../etc/passwd'}]
        for body in bad:
            with self.assertRaises(ValueError, msg=body):
                self.apps.update({'key': 'c:jellyfin', **body})
        with self.assertRaises(ValueError):
            self.apps.update({'key': '../../x'})

    def test_search(self):
        self.assertEqual([i['slug'] for i in self.apps.search('qbit')], ['qbittorrent'])
        self.assertEqual(self.apps.search('<script>'), [])

    def test_edit_endpoint_needs_launcher_token(self):
        from homepage import views
        c = Client(HTTP_HOST='valkyrie.local')
        body = json.dumps({'key': 'c:jellyfin', 'title': 'Movies'})
        with patch.object(views, 'EDIT_TOKEN', ''):
            self.assertEqual(c.post('/api/apps/', body, content_type='application/json').status_code, 403)
        with patch.object(views, 'EDIT_TOKEN', 'secret-token'):
            self.assertEqual(c.post('/api/apps/', body, content_type='application/json').status_code, 403)
            self.assertEqual(c.post('/api/apps/', body, content_type='application/json',
                                    HTTP_X_VALKYRIE_EDIT='wrong').status_code, 403)
            r = c.post('/api/apps/', body, content_type='application/json', HTTP_X_VALKYRIE_EDIT='secret-token')
            self.assertEqual(r.status_code, 200)
            r = c.post('/api/apps/', json.dumps({'key': 'c:jellyfin', 'scheme': 'ftp'}),
                       content_type='application/json', HTTP_X_VALKYRIE_EDIT='secret-token')
            self.assertEqual(r.status_code, 400)
        self.assertEqual(self.apps.load_custom(), {'c:jellyfin': {'title': 'Movies', 'icon_mode': 'auto'}})

