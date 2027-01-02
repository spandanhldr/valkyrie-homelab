import base64
import json
import tempfile
import threading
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
        with tempfile.TemporaryDirectory() as t, patch.object(settings, 'STATE', Path(t)):
            cfg = discovery.read_config()
            self.assertEqual((cfg['title'], cfg['scan_interval_seconds'], cfg['links']), ('Valkyrie', 30, []))
            self.assertTrue({443, 9447}.issubset(cfg['exclude_ports']))
            with self.assertRaises(ValueError):
                discovery.validate({'links': 'nope'})
            self.assertEqual(discovery.validate({'links': [{'name': 'Router', 'port': 8081}]})['links'][0]['category'], 'Other')

    def test_scan_names_containers_and_vms(self):
        with tempfile.TemporaryDirectory() as t, patch.object(settings, 'STATE', Path(t)), \
             \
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
             \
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
        self.assertEqual({ip: n for ip, (n, _) in discovery.vm_lan_targets(vms).items()}, {'192.168.1.100': 'win-server'})
        pending = {'vms': [dict(vms['vms'][0], listening=None, listening_state='pending')]}
        self.assertEqual(discovery.vm_lan_targets(pending), {'192.168.1.100': ('win-server', [])})  # no sweep while the guest is asked
        asked = []

        def web_page(ip, port, scheme, timeout=1.5):
            if ip == '127.0.0.1':  # the server's own (Docker) ports
                return False, ''
            asked.append((ip, port))
            return (True, 'qBittorrent WebUI') if (port, scheme) == (8080, 'http') else (False, '')
        discovery.NOT_WEB.clear()
        with tempfile.TemporaryDirectory() as t, patch.object(settings, 'STATE', Path(t)), \
             \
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
            # Removed by the owner: refused while it runs, gone once it does not, back when it runs again.
            with patch.object(apps, '_cached_index', return_value={}):
                self.addCleanup(discovery.FORGET.clear)
                self.addCleanup(discovery.RESCAN.clear)
                key = 'vm:win-server.8080'
                for bad in (None, 7, '', '../x', 'vm:win-server.9999'):
                    with self.assertRaises(ValueError):
                        apps.remove(bad, DOCKER, vms)
                apps.update({'key': key, 'title': 'Torrents'})
                apps.remove(key, DOCKER, vms)
                self.assertNotIn(key, apps.load_custom())
                gone, _ = discovery.scan_once(dict(found), DOCKER, stopped)
                self.assertNotIn('192.168.1.100:8080', gone)
                self.assertEqual(discovery.FORGET, set())
                self.assertNotIn('192.168.1.100:8080', discovery.load_cache())  # also after a restart
                back, _ = discovery.scan_once(gone, DOCKER, vms)
                self.assertEqual(back['192.168.1.100:8080']['name'], 'qBittorrent WebUI')
                with self.assertRaisesRegex(ValueError, 'running'):
                    apps.remove(key, DOCKER, vms)
                discovery.forget([{'host': '192.168.1.100', 'port': 8080}])  # started again just before the scan
                kept, _ = discovery.scan_once(back, DOCKER, vms)
                self.assertIn('192.168.1.100:8080', kept)
            # The VM deleted: forgotten.
            found, _ = discovery.scan_once(found, DOCKER, {'vms': []})
            self.assertNotIn('192.168.1.100:8080', found)
        built, _ = apps.build([svc], DOCKER, vms)
        app = next(a for a in built if a['kind'] == 'vm')
        self.assertEqual((app['key'], app['name'], app['host'], app['vm'], app['port']),
                         ('vm:win-server.8080', 'qBittorrent WebUI', '192.168.1.100', 'win-server', 8080))
        with patch.object(apps, '_cached_index', return_value={k: (v['base'], v['aliases']) for k, v in META.items()}):
            self.assertEqual(apps.guess_slug('', 'qbittorrent webui', apps._cached_index()), 'qbittorrent')

    def test_vm_app_that_starts_late_is_found(self):
        """A port that serves no page yet is asked again after 1, 2, 4, 8 and then every 10 minutes,
        at once after "look for apps now", and at once when it was closed in between."""
        targets = {'192.168.1.100': ('win-server', [8000])}
        clock, asked, up = [1000.0], [], [False]

        def vm_app(ip, port, known):
            asked.append(clock[0])
            return ('http', 'Windmill') if up[0] else None

        class Pool:
            map = staticmethod(map)
        discovery.NOT_WEB.clear()
        self.addCleanup(discovery.NOT_WEB.clear)
        self.addCleanup(discovery.RESCAN.clear)

        def scan(t=targets):
            return discovery.scan_vms(t, {}, set(), Pool)
        with patch.object(discovery, 'vm_app', side_effect=vm_app), patch.object(discovery.time, 'time', side_effect=lambda: clock[0]):
            for _ in range(0, 2400, 30):  # 40 minutes of scans every 30 seconds
                self.assertEqual(scan(), {})
                clock[0] += 30
            self.assertEqual([t - 1000 for t in asked], [0, 60, 180, 420, 900, 1500, 2100])
            asked.clear(); up[0] = True
            self.assertEqual(scan(), {})  # not due yet
            discovery.rescan_now()
            self.assertEqual(scan(), {'192.168.1.100:8000': ('http', 'Windmill')})
            self.assertEqual(discovery.NOT_WEB, {})
            up[0] = False
            scan()
            self.assertEqual(discovery.NOT_WEB[('192.168.1.100', 8000)][1], 60)  # starts again at a minute
            scan({'192.168.1.100': ('win-server', [])})  # the app stopped: its port closed
            up[0] = True
            self.assertEqual(len(scan()), 1)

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
             patch.object(discovery, 'listeners', return_value={}), \
             patch.object(discovery, 'web_page', side_effect=lambda ip, p, s, timeout=1.5: (p == 5000 and s == 'https', 'Synology')):
            found, _ = discovery.scan_once({}, DOCKER, vms)
        self.assertEqual(found['192.168.1.120:5000']['scheme'], 'https')


class WebPageTests(unittest.TestCase):
    """Without port lists: a port is an app when its start page is a page (real sockets)."""

    def test_only_pages_count(self):
        import http.server
        codes = {}

        class H(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                code = codes[self.server.server_port]
                self.send_response(code)
                if code == 302:
                    self.send_header('Location', '/web/')
                self.end_headers()
                if code == 200:
                    self.wfile.write(b'<html><head><title> My  App </title></head></html>')

            def log_message(self, *a):
                pass
        servers = []
        for code in (200, 302, 401, 404, 400, 500):
            srv = http.server.HTTPServer(('127.0.0.1', 0), H)
            codes[srv.server_port] = code
            threading.Thread(target=srv.serve_forever, daemon=True).start()
            servers.append(srv)
        try:
            got = {codes[srv.server_port]: discovery.web_page('127.0.0.1', srv.server_port, 'http') for srv in servers}
            self.assertEqual(got, {200: (True, 'My App'), 302: (True, ''), 401: (True, ''), 404: (False, ''), 400: (False, ''), 500: (False, '')})
            self.assertEqual(discovery.detect(servers[0].server_port, ['127.0.0.1'], {}), 'http')
            self.assertIsNone(discovery.detect(servers[3].server_port, ['127.0.0.1'], {}))  # like Docker's API: not an app
        finally:
            for srv in servers:
                srv.shutdown()
        closed = socket_port()
        self.assertEqual(discovery.web_page('127.0.0.1', closed, 'http'), (False, ''))
        self.assertIsNone(discovery.detect(closed, ['127.0.0.1'], {}))


def socket_port():
    import socket
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]

class CompressedPageTests(unittest.TestCase):
    """Apps that only have a compressed start page answer 415 to anyone who does not accept one."""

    def test_compressed_start_page(self):
        import gzip
        import http.server
        page = gzip.compress(b'<html><head><title>Chat</title></head>' + b'x' * 100000)
        bodies = {'/ok': page, '/cut': page[:60], '/broken': b'not gzip', '/bomb': gzip.compress(b'\0' * (50 << 20) + b'<title>late</title>')}
        now = ['/ok']

        class H(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                good = 'gzip' in (self.headers.get('Accept-Encoding') or '')
                self.send_response(200 if good else 415)
                if good:
                    self.send_header('Content-Encoding', 'gzip')
                self.end_headers()
                self.wfile.write(bodies[now[0]] if good else b'')

            def log_message(self, *a):
                pass
        server = http.server.HTTPServer(('127.0.0.1', 0), H)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        for now[0], title in (('/ok', 'Chat'), ('/broken', ''), ('/bomb', '')):
            self.assertEqual(discovery.web_page('127.0.0.1', server.server_port, 'http'), (True, title), now[0])
        now[0] = '/cut'  # a page that stops halfway is still a page
        self.assertTrue(discovery.web_page('127.0.0.1', server.server_port, 'http')[0])


class DashboardSettingsTests(unittest.TestCase):
    """Apps → Settings: every setting is changed from the dashboard."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.patches = [patch.object(settings, 'STATE', Path(self.tmp.name)), patch.object(settings, 'LEGACY_CONFIG', Path(self.tmp.name) / 'none.json'),
                        patch.object(discovery, 'local_ipv4s', return_value={'192.168.1.10', '10.0.0.5'})]
        for p in self.patches:
            p.start()

    def tearDown(self):
        for p in self.patches:
            p.stop()
        self.tmp.cleanup()

    def test_save_reload_and_reset(self):
        self.assertEqual(discovery.public_settings()['changed'], [])
        discovery.save_settings({'title': ' My Lab ', 'scan_interval_seconds': 20, 'lan_ip': '10.0.0.5', 'exclude_ports': [3001, 3001, 8125],
                                 'vm_sweep': False, 'links': [{'name': 'Router', 'port': 8081, 'scheme': 'http', 'category': 'Network', 'icon': 'WEB'}]})
        self.assertTrue(discovery.RESCAN.is_set())
        cfg = discovery.read_config()
        self.assertEqual((cfg['title'], cfg['scan_interval_seconds'], cfg['lan_ip'], cfg['vm_sweep']), ('My Lab', 20, '10.0.0.5', False))
        self.assertTrue({3001, 8125, 443}.issubset(cfg['exclude_ports']))  # Valkyrie's own ports always stay hidden
        pub = discovery.public_settings()
        self.assertEqual(pub['exclude_ports'], [3001, 8125])
        self.assertEqual(pub['lan_choices'], ['10.0.0.5', '192.168.1.10'])
        # A partial change keeps the rest.
        discovery.save_settings({'title': 'Lab 2'})
        self.assertEqual((discovery.read_config()['title'], discovery.read_config()['scan_interval_seconds']), ('Lab 2', 20))
        discovery.reset_settings()
        self.assertEqual(json.loads(discovery.settings_path().read_text()), {'version': 1, 'settings': {}})  # replaces the USB copy
        self.assertEqual(discovery.read_config()['title'], 'Valkyrie')

    def test_older_settings_file_is_carried_over_once(self):
        old = Path(self.tmp.name) / 'local.json'
        old.write_text(json.dumps({'title': 'Odin', 'dashboard_port': 80, 'scan_interval_seconds': 30, 'exclude_ports': [22, 443, 5000],
                                   'links': [{'name': 'Router', 'port': 8081}]}))
        with patch.object(settings, 'LEGACY_CONFIG', old):
            discovery.import_legacy()
            cfg = discovery.read_config()
            self.assertEqual((cfg['title'], cfg['links'][0]['name']), ('Odin', 'Router'))
            self.assertEqual(discovery.public_settings()['exclude_ports'], [22, 5000])
            self.assertNotIn('scan_interval_seconds', discovery.web_settings())  # defaults are not copied
            discovery.save_settings({'title': 'Lab'})
            old.write_text(json.dumps({'title': 'Changed in the file'}))
            discovery.import_legacy()  # once only: the dashboard wins from then on
            self.assertEqual(discovery.read_config()['title'], 'Lab')
        broken = Path(self.tmp.name) / 'broken.json'
        broken.write_text('{"links": "nope"}')
        discovery.reset_settings()
        discovery.settings_path().unlink()
        with patch.object(settings, 'LEGACY_CONFIG', broken):
            discovery.import_legacy()  # an invalid file is ignored
        self.assertFalse(discovery.settings_path().exists())

    def test_refuses_bad_settings(self):
        bad = [{'nope': 1}, 'x', {'title': 'x' * 81}, {'title': 'a\nb'}, {'scan_interval_seconds': 5}, {'scan_interval_seconds': '30'},
               {'scan_interval_seconds': True}, {'lan_ip': '8.8.8.8'}, {'exclude_ports': [0]}, {'exclude_ports': ['80']},
               {'exclude_ports': list(range(1, 300))}, {'vm_sweep': 'no'}, {'links': [{'name': '', 'port': 80}]},
               {'links': [{'name': 'A', 'port': 70000}]}, {'links': [{'name': 'A', 'port': 80, 'scheme': 'ftp'}]},
               {'links': [{'name': 'A', 'port': 80, 'evil': 1}]}, {'links': [{'name': 'A', 'port': 80}, {'name': 'B', 'port': 80}]},
               {'links': 'x'}]
        for data in bad:
            with self.assertRaises(ValueError, msg=data):
                discovery.save_settings(data)
        self.assertFalse(discovery.settings_path().exists())  # nothing written

    def test_broken_saved_file_never_stops_discovery(self):
        discovery.settings_path().write_text('{"version": 1, "settings": {"scan_interval_seconds": "soon"}}')
        self.assertEqual(discovery.read_config()['scan_interval_seconds'], 30)
        discovery.settings_path().write_text('not json')
        self.assertEqual(discovery.read_config()['title'], 'Valkyrie')

    def test_wait_for_scan(self):
        start = discovery.SCAN_COUNT[0]
        t = threading.Timer(0.2, lambda: (discovery.SCANS.acquire(), discovery.SCAN_COUNT.__setitem__(0, start + 1),
                                          discovery.SCANS.notify_all(), discovery.SCANS.release()))
        t.start()
        began = time.time()
        discovery.wait_for_scan(start, timeout=5)
        self.assertLess(time.time() - began, 2)
        began = time.time()
        discovery.wait_for_scan(start + 5, timeout=0.3)  # gives up instead of hanging
        self.assertLess(time.time() - began, 1)

if __name__ == '__main__':
    unittest.main()
