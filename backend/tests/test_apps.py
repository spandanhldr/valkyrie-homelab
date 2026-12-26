import base64
import json
import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

import helpers  # noqa: F401
from valkyrie_api import apps, discovery, settings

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


DOCKER = {'available': True, 'containers': [
    {'name': 'jellyfin', 'image': 'lscr.io/linuxserver/jellyfin:latest', 'state': 'running', 'project': 'media',
     'ports': [{'host': 8096, 'guest': 8096, 'proto': 'tcp'}]},
    {'name': 'portainer', 'image': 'portainer/portainer-ce:2.21', 'state': 'running', 'project': '',
     'ports': [{'host': 9443, 'guest': 9443, 'proto': 'tcp'}]},
    {'name': 'qbit', 'image': 'lscr.io/linuxserver/qbittorrent', 'state': 'running', 'project': 'media',
     'ports': [{'host': 8080, 'guest': 8080, 'proto': 'tcp'}, {'host': 6881, 'guest': 6881, 'proto': 'tcp'},
               {'host': 9999, 'guest': 9999, 'proto': 'tcp', 'local': True}]}]}
SERVICES = [
    {'name': 'jellyfin', 'port': 8096, 'scheme': 'http', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'},
    {'name': 'portainer', 'port': 9443, 'scheme': 'https', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'},
    {'name': 'qbit', 'port': 8080, 'scheme': 'http', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'},
    {'name': 'qbit', 'port': 6881, 'scheme': 'http', 'status': 'unverified', 'source': 'discovered', 'category': 'Discovered'},
    {'name': 'Web service 3000', 'port': 3000, 'scheme': 'http', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'},
    {'name': 'Web service 2222', 'port': 2222, 'scheme': 'http', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'}]
VMS = {'vms': [{'name': 'win11', 'network': {'forwards': [{'proto': 'tcp', 'host': 2222, 'guest': 22}]}}]}


class AppsTests(unittest.TestCase):
    def setUp(self):
        # Logo downloads started by earlier tests may still finish in the background.
        self.tmp = tempfile.TemporaryDirectory(ignore_cleanup_errors=True)
        self.patches = [patch.object(settings, 'STATE', Path(self.tmp.name)), patch.object(apps, '_get', side_effect=fake_get)]
        for p in self.patches:
            p.start()

    def tearDown(self):
        for p in self.patches:
            p.stop()
        self.tmp.cleanup()

    def build(self):
        built, logos = apps.build(SERVICES, DOCKER, VMS)
        return {a['key']: a for a in built}, logos

    def test_grouped_with_auto_logos(self):
        apps.icon_index()
        for slug in ('jellyfin', 'portainer', 'qbittorrent'):
            apps.fetch_icon(slug)
        built, logos = self.build()
        self.assertEqual(set(built), {'c:jellyfin', 'c:portainer', 'c:qbit', 'port:3000', 'vm:win11'})
        self.assertEqual([p['port'] for p in built['c:qbit']['ports']], [8080, 6881])
        self.assertEqual(built['c:jellyfin']['category'], 'Media')
        self.assertEqual(built['c:portainer']['auto_slug'], 'portainer')
        self.assertEqual(built['c:qbit']['auto_slug'], 'qbittorrent')
        self.assertTrue(logos[built['c:jellyfin']['logo']].startswith('data:image/svg+xml;base64,'))
        self.assertEqual(built['vm:win11']['category'], 'Virtual machines')

    def test_offline_library_never_blocks(self):
        with patch.object(apps, '_get', side_effect=OSError('offline')), patch.object(apps, '_background'):
            built, logos = self.build()
        self.assertEqual(logos, {})
        self.assertEqual(built['c:jellyfin']['icon'], 'JE')

    def test_edits(self):
        apps.update({'key': 'c:qbit', 'title': 'Torrents', 'category': 'Downloads', 'port': 6881,
                     'scheme': 'https', 'path': '/web', 'hidden': True, 'icon_mode': 'library', 'slug': 'n8n'})
        built, logos = self.build()
        q = built['c:qbit']
        self.assertEqual((q['name'], q['category'], q['port'], q['scheme'], q['path'], q['hidden']),
                         ('Torrents', 'Downloads', 6881, 'https', '/web', True))
        self.assertTrue(logos[q['logo']].startswith('data:image/png;base64,'))
        apps.update({'key': 'c:qbit', 'reset': True})
        self.assertEqual(self.build()[0]['c:qbit']['name'], 'Qbit')

    def test_upload_validation(self):
        good = 'data:image/svg+xml;base64,' + base64.b64encode(SVG).decode()
        apps.update({'key': 'c:jellyfin', 'icon_mode': 'upload', 'icon_data': good})
        built, logos = self.build()
        self.assertEqual(logos[built['c:jellyfin']['logo']], good)
        bad = [{'icon_mode': 'upload', 'icon_data': 'data:text/html;base64,PGI+'},
               {'icon_mode': 'upload', 'icon_data': 'data:image/png;base64,' + base64.b64encode(b'notpng').decode()},
               {'icon_mode': 'upload', 'icon_data': 'data:image/png;base64,' + base64.b64encode(b'\x89PNG' + b'0' * 210000).decode()},
               {'path': 'javascript:alert(1)'}, {'path': '//evil.example'}, {'scheme': 'ftp'}, {'port': 70000},
               {'title': 'x' * 41}, {'icon_mode': 'library', 'slug': '../etc/passwd'}]
        for body in bad:
            with self.assertRaises(ValueError, msg=body):
                apps.update({'key': 'c:jellyfin', **body})
        with self.assertRaises(ValueError):
            apps.update({'key': '../../x'})

    def test_search(self):
        self.assertEqual([i['slug'] for i in apps.search('qbit')], ['qbittorrent'])
        self.assertEqual(apps.search('<script>'), [])


class DiscoveryTests(unittest.TestCase):
    def test_container_ports_skip_loopback_and_stopped(self):
        stopped = {'containers': DOCKER['containers'] + [{'name': 'old', 'state': 'exited', 'ports': [{'host': 7000, 'proto': 'tcp'}]}]}
        self.assertEqual(discovery.container_ports(stopped), {8096: 'jellyfin', 9443: 'portainer', 8080: 'qbit', 6881: 'qbit'})

    def test_config_defaults_and_validation(self):
        with tempfile.TemporaryDirectory() as t:
            bad, good = Path(t) / 'bad.json', Path(t) / 'good.json'
            bad.write_text('{"links": "nope"}')
            good.write_text(json.dumps({'title': 'Odin', 'exclude_ports': [5000], 'links': [{'name': 'Router', 'port': 8081}]}))
            with patch.object(settings, 'CONFIG_FILES', [Path(t) / 'missing.json', bad, good]):
                cfg = discovery.read_config()
            self.assertEqual(cfg['title'], 'Odin')
            self.assertTrue({443, 5000, 9447}.issubset(cfg['exclude_ports']))
            self.assertEqual(cfg['links'][0]['category'], 'Other')
            with patch.object(settings, 'CONFIG_FILES', []):
                self.assertEqual(discovery.read_config()['title'], 'Valkyrie')

    def test_scan_names_containers_and_vms(self):
        with tempfile.TemporaryDirectory() as t, patch.object(settings, 'STATE', Path(t)), \
             patch.object(settings, 'CONFIG_FILES', []), \
             patch.object(discovery, 'listeners', return_value={3000: {'127.0.0.1'}, 2222: {'127.0.0.1'}}), \
             patch.object(discovery, 'detect', side_effect=lambda p, targets, known: 'http'):
            found, interval = discovery.scan_once({}, DOCKER, VMS)
            names = {s['port']: s['name'] for s in discovery.snapshot()['services']}
            self.assertEqual(names[8096], 'jellyfin')
            self.assertEqual(names[2222], 'win11 · port 22')
            self.assertEqual(names[3000], 'Web service 3000')
            self.assertNotIn(9999, names)
            self.assertTrue((Path(t) / 'discovered.json').is_file())
            self.assertEqual(interval, 30)

    def test_removed_containers_are_forgotten(self):
        cached = {7000: {'name': 'gone', 'port': 7000, 'scheme': 'http', 'category': 'Discovered', 'icon': 'WEB'},
                  7001: {'name': 'stopped', 'port': 7001, 'scheme': 'http', 'category': 'Discovered', 'icon': 'WEB'},
                  2300: {'name': 'old vm', 'port': 2300, 'scheme': 'http', 'category': 'Virtual machines', 'icon': 'VM'}}
        docker = {'available': True, 'containers': DOCKER['containers'] + [
            {'name': 'stopped', 'state': 'exited', 'ports': [{'host': 7001, 'guest': 80, 'proto': 'tcp'}]}]}
        with tempfile.TemporaryDirectory() as t, patch.object(settings, 'STATE', Path(t)), \
             patch.object(settings, 'CONFIG_FILES', []), \
             patch.object(discovery, 'listeners', return_value={}), \
             patch.object(discovery, 'detect', side_effect=lambda p, targets, known: None):
            found, _ = discovery.scan_once(dict(cached), docker, VMS)
            self.assertEqual(set(found), {7001})  # removed container and VM forward forgotten
            # Docker not answering: nothing is forgotten.
            found, _ = discovery.scan_once(dict(cached), {'available': False, 'containers': []}, None)
            self.assertEqual(set(found), {7000, 7001, 2300})

    def test_apps_inside_vms_on_the_lan(self):
        """qBittorrent in a Windows VM with a routed LAN IP: the guest agent says which ports listen;
        each is asked for a web page; found at the VM's address and named from its page."""
        vms = {'vms': [
            {'name': 'win-server', 'state': 'running', 'ips': ['192.168.1.100', '2401:4900::5'], 'listening': [135, 445, 3389, 5985, 8080],
             'nics': [{'mode': 'routed', 'ip': '192.168.1.100'}], 'network': {'forwards': []}},
            {'name': 'natvm', 'state': 'running', 'ips': ['10.73.0.10'], 'listening': [80], 'nics': [{'mode': 'nat', 'ip': '10.73.0.10'}],
             'network': {'forwards': []}},
            {'name': 'off', 'state': 'stopped', 'nics': [{'mode': 'routed', 'ip': '192.168.1.101'}]}]}
        self.assertEqual(discovery.vm_lan_addresses(vms), {'192.168.1.100': 'win-server'})
        pending = {'vms': [dict(vms['vms'][0], listening=None, listening_state='pending')]}
        self.assertEqual(discovery.vm_lan_targets(pending), {'192.168.1.100': ('win-server', [])})  # no sweep while the guest is asked
        asked = []

        def web_page(ip, port, scheme):
            asked.append((ip, port))
            return (True, 'qBittorrent WebUI') if (port, scheme) == (8080, 'http') else (False, '')
        discovery.NOT_WEB.clear()
        with tempfile.TemporaryDirectory() as t, patch.object(settings, 'STATE', Path(t)), \
             patch.object(settings, 'CONFIG_FILES', []), \
             patch.object(discovery, 'listeners', return_value={}), \
             patch.object(discovery, 'swept_ports', side_effect=AssertionError('no sweep with a guest agent')), \
             patch.object(discovery, 'web_page', side_effect=web_page):
            found, _ = discovery.scan_once({}, DOCKER, vms)
            self.assertEqual({ip for ip, _ in asked}, {'192.168.1.100'})  # NAT addresses are not reachable from the LAN
            self.assertEqual({p for _, p in asked}, {135, 445, 3389, 5985, 8080})  # exactly the listening ports
            item = found['192.168.1.100:8080']
            self.assertEqual((item['name'], item['vm'], item['host']), ('qBittorrent WebUI', 'win-server', '192.168.1.100'))
            self.assertEqual(set(k for k in found if isinstance(k, str)), {'192.168.1.100:8080'})
            svc = next(s for s in discovery.snapshot()['services'] if s.get('host'))
            self.assertEqual(svc['status'], 'online')
            # Next scan: ports that are no web app are not asked again for a while; the cache survives a restart.
            asked.clear()
            found, _ = discovery.scan_once(discovery.load_cache(), DOCKER, vms)
            self.assertEqual(asked, [('192.168.1.100', 8080)])
            # Stopped: shown as not running, not forgotten while the VM still has that address.
            stopped = {'vms': [dict(vms['vms'][0], state='stopped', ips=[], listening=None)]}
            found, _ = discovery.scan_once(found, DOCKER, stopped)
            self.assertIn('192.168.1.100:8080', found)
            self.assertEqual(next(s for s in discovery.snapshot()['services'] if s.get('host'))['status'], 'offline')
            # The VM deleted: forgotten.
            found, _ = discovery.scan_once(found, DOCKER, {'vms': []})
            self.assertNotIn('192.168.1.100:8080', found)
        built, _ = apps.build([svc], DOCKER, vms)
        app = next(a for a in built if a['kind'] == 'vm')
        self.assertEqual((app['key'], app['name'], app['host'], app['vm'], app['port']),
                         ('vm:win-server.8080', 'qBittorrent WebUI', '192.168.1.100', 'win-server', 8080))
        with patch.object(apps, '_cached_index', return_value={k: (v['base'], v['aliases']) for k, v in META.items()}):
            self.assertEqual(apps.guess_slug('', 'qbittorrent webui', apps._cached_index()), 'qbittorrent')

    def test_vm_without_guest_agent_is_swept(self):
        """No guest agent: the address is swept in the background; found ports are then asked."""
        vms = {'vms': [{'name': 'nas', 'state': 'running', 'ips': [], 'listening': None,
                        'nics': [{'mode': 'routed', 'ip': '192.168.1.120'}], 'network': {'forwards': []}}]}
        discovery.SWEEPS.clear()
        discovery.NOT_WEB.clear()
        with patch.object(discovery, 'is_open', side_effect=lambda ip, p, timeout=0.5: p in (22, 5000)):
            self.assertEqual(discovery.swept_ports('192.168.1.120', True), [])  # started, nothing yet
            for _ in range(200):
                if discovery.SWEEPS['192.168.1.120']['done']:
                    break
                time.sleep(0.05)
            self.assertEqual(discovery.swept_ports('192.168.1.120', True), [22, 5000])
        self.assertEqual(discovery.swept_ports('192.168.1.121', False), [])  # "vm_sweep": false
        self.assertNotIn('192.168.1.121', discovery.SWEEPS)
        with tempfile.TemporaryDirectory() as t, patch.object(settings, 'STATE', Path(t)), \
             patch.object(settings, 'CONFIG_FILES', []), patch.object(discovery, 'listeners', return_value={}), \
             patch.object(discovery, 'web_page', side_effect=lambda ip, p, s: (p == 5000 and s == 'https', 'Synology')):
            found, _ = discovery.scan_once({}, DOCKER, vms)
        self.assertEqual(found['192.168.1.120:5000']['scheme'], 'https')


if __name__ == '__main__':
    unittest.main()
