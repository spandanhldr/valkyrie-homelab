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
                     b'id="netSpark"',b'renderSystem(data.system'):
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
