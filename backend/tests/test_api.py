import unittest
from unittest.mock import patch

import helpers  # noqa: F401
from fastapi.testclient import TestClient
from valkyrie_api import agent, apps, discovery, main


HEADERS = []  # headers of the last agent calls (root mode token)


def fake_agent(routes):
    def call(method, path, body=None, *, raw=None, timeout=10, limit=0, headers=None):
        HEADERS.append(headers or {})
        key = (method, path)
        if key not in routes:
            return 404, {'ok': False, 'error': 'not found'}
        result = routes[key]
        return result(body, raw) if callable(result) else result
    return call


class ApiTests(unittest.TestCase):
    def client(self, routes):
        self.addCleanup(patch.stopall); patch.object(apps, '_background').start()
        return patch.object(agent, 'call', side_effect=fake_agent(routes)), patch.object(discovery, 'run')

    def test_health_overview_and_no_docs(self):
        routes = {('GET', '/v1/health'): (200, {'ok': True, 'version': 2}),
                  ('GET', '/v1/docker/containers'): (200, {'available': True, 'containers': [
                      {'name': 'jellyfin', 'image': 'jellyfin/jellyfin', 'state': 'running', 'ports': [{'host': 8096, 'guest': 8096, 'proto': 'tcp'}]}]})}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            main.INVENTORY['docker'] = main.docker()
            self.assertEqual(c.get('/v1/health').json(), {'version': 2, 'ok': True, 'agent': True})
            with patch.dict(discovery.STATE, services=[{'name': 'jellyfin', 'port': 8096, 'scheme': 'http', 'status': 'online', 'source': 'discovered', 'category': 'Discovered'}]):
                data = c.get('/v1/overview').json()
            self.assertEqual(data['docker']['containers'][0]['name'], 'jellyfin')
            self.assertEqual([x['key'] for x in data['apps']], ['c:jellyfin'])
            self.assertTrue(data['editable'])
            self.assertEqual(c.get('/docs').status_code, 404)
            self.assertEqual(c.get('/openapi.json').status_code, 404)
            self.assertEqual(c.get('/v1/overview').headers['cache-control'], 'no-store')

    def test_memory_speed_on_the_overview(self):
        good = {'speed': 3200, 'modules': [{'slot': 'A', 'type': 'DDR4', 'size': 1, 'speed': 3200}, {'slot': 'B', 'type': 'DDR4', 'size': 1, 'speed': 3200}]}
        for answer, want in (((200, good), {'speed': 3200, 'types': ['DDR4'], 'modules': 2}), ((200, {'speed': 0, 'modules': []}), {'speed': None, 'types': [], 'modules': 0}),
                             ((404, {'error': 'x'}), None), ((200, {}), None), ((200, {'speed': 'x', 'modules': [1]}), None)):
            with patch.object(agent, 'call', return_value=answer):
                self.assertEqual(main.memory_modules(), want, answer)
        with patch.object(agent, 'call', side_effect=OSError):
            self.assertIsNone(main.memory_modules())
        a, b = self.client({('GET', '/v1/health'): (200, {'ok': True})})
        with a, b, patch.dict(main.INVENTORY, memory=None), TestClient(main.app) as c:
            main.app.state.metrics = {'memory': {'percent': 1, 'used': 1, 'total': 2}}
            self.assertNotIn('installed', c.get('/v1/overview').json()['system']['memory'])
            main.INVENTORY['memory'] = {'speed': 3200, 'types': ['DDR4'], 'modules': 2}
            main.app.state.metrics = {'memory': {'percent': 1, 'used': 1, 'total': 2}}
            self.assertEqual(c.get('/v1/overview').json()['system']['memory']['installed']['speed'], 3200)
            main.app.state.metrics = {'memory': None}
            self.assertIsNone(c.get('/v1/overview').json()['system']['memory'])

    def test_dashboard_settings_routes(self):
        import tempfile
        from pathlib import Path
        from valkyrie_api import settings
        a, b = self.client({('GET', '/v1/health'): (200, {'ok': True})})
        with tempfile.TemporaryDirectory() as t, patch.object(settings, 'STATE', Path(t)), \
                patch.object(discovery, 'wait_for_scan') as waited, a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/settings/dashboard').json()['title'], 'Valkyrie')
            r = c.post('/v1/settings/dashboard', json={'settings': {'title': 'Lab', 'vm_sweep': False}})
            self.assertEqual((r.status_code, r.json()['settings']['title'], r.json()['settings']['vm_sweep']), (200, 'Lab', False))
            self.assertTrue(waited.called)  # answers after a fresh scan
            for bad in ({'settings': {'scan_interval_seconds': 1}}, {'settings': 'x'}, {}, {'reset': 'yes'}):
                r = c.post('/v1/settings/dashboard', json=bad)
                self.assertEqual(r.status_code, 400, bad)
                self.assertTrue(r.json()['error'])
            self.assertEqual(c.post('/v1/settings/dashboard', json={'reset': True}).json()['settings']['title'], 'Valkyrie')

    def test_rescan_asks_again_now(self):
        a, b = self.client({('GET', '/v1/health'): (200, {'ok': True})})
        with patch.object(discovery, 'wait_for_scan', return_value=True) as waited, a, b, TestClient(main.app) as c:
            discovery.NOT_WEB[('192.168.1.100', 8000)] = (float('inf'), 600)
            discovery.RESCAN.clear()
            self.assertEqual(c.post('/v1/apps/rescan').json(), {'ok': True, 'finished': True})
            self.assertEqual(discovery.NOT_WEB, {})
            self.assertTrue(discovery.RESCAN.is_set())
            waited.return_value = False  # a slow scan: answered anyway, and said so
            self.assertEqual(c.post('/v1/apps/rescan').json(), {'ok': True, 'finished': False})
            self.assertEqual(c.get('/v1/apps/rescan').status_code, 405)
        discovery.RESCAN.clear()

    def test_remove_app(self):
        a, b = self.client({('GET', '/v1/health'): (200, {'ok': True})})
        gone = {'name': 'Old app', 'port': 7101, 'host': '192.168.1.100', 'vm': 'win-server', 'scheme': 'http', 'category': 'Virtual machines',
                'icon': 'VM', 'status': 'offline', 'source': 'discovered'}
        link = {'name': 'Router', 'port': 8443, 'scheme': 'https', 'category': 'Links', 'icon': 'WEB', 'status': 'offline', 'source': 'configured'}
        snap = {'services': [gone, link, {**gone, 'name': 'New app', 'port': 7102, 'status': 'online'}], 'title': '', 'scanned_at': None, 'error': None}
        with patch.object(discovery, 'wait_for_scan', return_value=True), patch.object(discovery, 'snapshot', return_value=snap), \
                a, b, TestClient(main.app) as c:
            discovery.FORGET.clear()
            for bad, text in (({'key': 'vm:win-server.7102'}, 'running'), ({'key': 'port:8443'}, 'Settings'), ({'key': 'vm:win-server.1'}, 'any more'),
                              ({'key': '../x'}, 'Unknown'), ({}, 'Unknown'), ([], '')):
                r = c.post('/v1/apps/remove', json=bad)
                self.assertEqual(r.status_code, 400, bad)
                self.assertIn(text, r.json()['error'])
            self.assertEqual(discovery.FORGET, set())
            self.assertEqual(c.post('/v1/apps/remove', json={'key': 'vm:win-server.7101'}).json(), {'ok': True})
            self.assertEqual(discovery.FORGET, {'192.168.1.100:7101'})
            self.assertEqual(c.get('/v1/apps/remove').status_code, 405)
        discovery.FORGET.clear()
        discovery.RESCAN.clear()

    def test_watchdog_routes(self):
        sent = []
        def record(body, raw):
            sent.append(body)
            return 200, {'ok': True}
        routes = {('GET', '/v1/watchdog'): (200, {'monitors': [], 'events': []}),
                  ('GET', '/v1/watchdog/targets'): (200, {'vms': []}),
                  ('GET', '/v1/watchdog/history?id=media&range=7d'): (200, {'points': []}),
                  ('POST', '/v1/watchdog/save'): record, ('POST', '/v1/watchdog/delete'): record, ('POST', '/v1/watchdog/test'): record, ('POST', '/v1/watchdog/run'): record,
                  ('POST', '/v1/watchdog/check'): record, ('POST', '/v1/watchdog/unmount'): record}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/watchdog').json()['monitors'], [])
            self.assertEqual(c.get('/v1/watchdog/targets').json()['vms'], [])
            self.assertEqual(c.get('/v1/watchdog/history?id=media&range=7d').json()['points'], [])
            for bad in ('id=media&range=1y', 'id=../x&range=24h', 'id=a%26range%3D7d&range=24h'):
                self.assertEqual(c.get('/v1/watchdog/history?' + bad).status_code, 400)
            self.assertEqual(c.post('/v1/watchdog/save', json={'monitor': {}, 'old': '', 'password': 'pw'}).status_code, 200)
            self.assertEqual(c.post('/v1/watchdog/save', json={'monitor': {}}).status_code, 400)
            self.assertEqual(c.post('/v1/watchdog/save', json={'rule': {}, 'old': '', 'password': 'pw'}).status_code, 400)
            self.assertEqual(c.post('/v1/watchdog/test', json={'monitor': {}, 'node': 'n1', 'password': 'pw'}).status_code, 200)
            self.assertEqual(c.post('/v1/watchdog/test', json={'monitor': {}, 'node': 5, 'password': 'pw'}).status_code, 400)
            self.assertEqual(c.post('/v1/watchdog/run', json={'id': 'media', 'branch': 'down', 'password': 'pw'}).status_code, 200)
            self.assertEqual(c.post('/v1/watchdog/run', json={'id': 'media', 'branch': 'sideways', 'password': 'pw'}).status_code, 400)
            self.assertEqual(c.post('/v1/watchdog/run', json={'id': 'media', 'branch': 'up'}).status_code, 400)
            for action in ('delete', 'unmount'):
                self.assertEqual(c.post('/v1/watchdog/'+action, json={'id': 'media'}).status_code, 400)
                self.assertEqual(c.post('/v1/watchdog/'+action, json={'id': 'media', 'password': 'pw'}).status_code, 200)
            self.assertEqual(c.post('/v1/watchdog/check', json={'id': 'media'}).status_code, 200)
        self.assertEqual(len(sent), 6)
        self.assertEqual(sent[1], {'monitor': {}, 'node': 'n1', 'password': 'pw'})
        self.assertIn({'id': 'media', 'branch': 'down', 'password': 'pw'}, sent)

    def test_agent_outage(self):
        with patch.object(agent, 'call', side_effect=OSError), patch.object(discovery, 'run'), TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/health').status_code, 503)
            self.assertFalse(main.docker()['available'])
            r = c.get('/v1/terminal/sessions')
            self.assertEqual(c.get('/v1/deployments').status_code, 404)
            self.assertEqual(r.status_code, 503)
            self.assertIn('valkyrie-agent', r.json()['error'])
            self.assertFalse(c.post('/internal/verify', content=b'test').json()['ok'])

    def test_power_is_forwarded_with_password(self):
        seen = []
        def power(body, raw):
            seen.append(body)
            return (202, {'ok': True}) if body['password'] == 'right' else (403, {'ok': False, 'error': 'Incorrect password'})
        a, b = self.client({('POST', '/v1/power'): power})
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.post('/v1/power', json={'action': 'reboot', 'password': 'right'}).status_code, 200)
            r = c.post('/v1/power', json={'action': 'reboot', 'password': 'wrong'})
            self.assertEqual((r.status_code, r.json()['error']), (403, 'Incorrect password'))
            self.assertEqual(c.post('/v1/power', json={'action': 'halt', 'password': 'right'}).status_code, 400)
            self.assertEqual(c.post('/v1/power', content=b'x' * 5000).status_code, 400)
        self.assertEqual(len(seen), 2)

    def test_compose_forwarding(self):
        sent = []
        def deploy(body, raw):
            sent.append(body)
            return (202, {'ok': True}) if body['password'] == 'right' else (403, {'ok': False, 'error': 'Incorrect password'})
        a, b = self.client({('POST', '/v1/compose/deploy'): deploy, ('GET', '/v1/compose/status'): (200, {'phase': 'Ready'}),
                            ('GET', '/v1/compose/storage'): (200, {'ram': True, 'usb': False, 'ssd': False})})
        with a, b, TestClient(main.app) as c:
            ok = {'project': 'web', 'storage': 'ram', 'yaml': 'services: {}', 'password': 'right', 'extra': 'dropped'}
            self.assertEqual(c.post('/v1/compose/deploy', json=ok).json(), {'ok': True})
            self.assertEqual(c.post('/v1/compose/deploy', json={**ok, 'password': 'wrong'}).status_code, 403)
            self.assertEqual(c.post('/v1/compose/deploy', json={'project': 'web'}).status_code, 400)
            self.assertEqual(c.get('/v1/compose/status').json(), {'phase': 'Ready'})
            self.assertTrue(c.get('/v1/compose/storage').json()['ram'])
        self.assertNotIn('extra', sent[0])
        self.assertFalse(sent[0]['restore'])

    def test_vm_routes(self):
        sent = []
        def record(body, raw):
            sent.append(body)
            return 200, {'ok': True}
        hw = {'name': 'deb', 'cpu': {'sockets': 1, 'cores': 2, 'threads': 1, 'mode': 'maximum', 'model': ''}}
        routes = {('GET', '/v1/vms/deb/hardware'): (200, {'hardware': hw, 'pci': [], 'usb': []}),
                  ('GET', '/v1/vms/deb/snapshots'): (200, {'snapshots': []}),
                  ('GET', '/v1/vms/job'): (200, {'kind': 'clone', 'running': True}),
                  ('GET', '/v1/vms'): (200, {'vms': []}),
                  ('POST', '/v1/vms/deb/hardware'): record, ('POST', '/v1/vms/deb/xml'): record,
                  ('POST', '/v1/vms/deb/pause'): record, ('POST', '/v1/vms/deb/snapshots'): record}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/vms/deb/hardware').json()['hardware']['name'], 'deb')
            self.assertEqual(c.get('/v1/vms/job').json()['kind'], 'clone')
            self.assertEqual(c.post('/v1/vms/deb/hardware', json=hw).status_code, 200)
            self.assertEqual(sent[-1], hw)
            self.assertEqual(c.post('/v1/vms/deb/pause').status_code, 200)
            self.assertEqual(c.post('/v1/vms/deb/xml', json={'xml': '<domain/>', 'password': 'pw'}).status_code, 200)
            self.assertEqual(c.post('/v1/vms/deb/snapshots', json={'action': 'create', 'name': 's1'}).status_code, 200)
            self.assertEqual(c.post('/v1/vms/deb/xml', json={'xml': 'x' * (2 << 20)}).status_code, 400)  # too large
            for bad in ('/v1/vms/deb/exec', '/v1/vms/../etc/start', '/v1/vms/Deb/start'):
                self.assertIn(c.post(bad, json={}).status_code, (404, 405), bad)
            self.assertEqual(c.get('/v1/vms/deb/secrets').status_code, 404)
            self.assertEqual(len(sent), 4)

    def test_updates_and_notifications(self):
        sent = []
        def record(body, raw):
            sent.append(body)
            return 200, {'ok': True}
        routes = {('GET', '/v1/updates'): (200, {'packages': []}), ('POST', '/v1/updates/check'): record,
                  ('POST', '/v1/updates/run'): record, ('POST', '/v1/updates/settings'): record,
                  ('GET', '/v1/notifications'): (200, {'items': [], 'unread': 0}),
                  ('GET', '/v1/system/details?part=cpu'): (200, {'cores': []}), ('POST', '/v1/notifications'): record}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/updates').status_code, 200)
            self.assertEqual(c.post('/v1/updates/check').status_code, 200)
            self.assertEqual(c.post('/v1/updates/run', json={'mode': 'security', 'reboot': True, 'password': 'pw'}).status_code, 200)
            self.assertEqual(sent[-1], {'mode': 'security', 'reboot': True, 'password': 'pw'})
            for bad in ({'mode': 'all', 'reboot': True, 'password': 'pw'}, {'mode': 'full', 'reboot': 'yes', 'password': 'pw'},
                        {'mode': 'full', 'reboot': False}):
                self.assertEqual(c.post('/v1/updates/run', json=bad).status_code, 400, bad)
            sched = {'freq': 'weekly', 'days': [0], 'month_day': 1, 'time': '03:30'}
            settings = {'check': True, 'auto': True, 'auto_mode': 'security', 'auto_at': sched, 'reboot_after': False,
                        'reboot_mode': 'schedule', 'reboot_at': dict(sched, freq='daily'), 'extra': 'dropped'}
            self.assertEqual(c.post('/v1/updates/settings', json={'settings': settings, 'password': 'pw'}).status_code, 200)
            self.assertNotIn('extra', sent[-1]['settings'])
            self.assertEqual(c.post('/v1/updates/settings', json={'settings': dict(settings, auto_at={'freq': 1}), 'password': 'pw'}).status_code, 400)
            self.assertEqual(c.get('/v1/notifications').json(), {'items': [], 'unread': 0})
            self.assertEqual(c.get('/v1/system/details?part=cpu').json(), {'cores': []})
            self.assertEqual(c.get('/v1/system/details?part=../x').status_code, 400)
            self.assertEqual(c.post('/v1/notifications', json={'action': 'read', 'id': 0}).status_code, 200)
            self.assertEqual(c.post('/v1/notifications', json={'action': 'rm', 'id': 0}).status_code, 400)

    def test_migrate(self):
        sent = []
        def record(body, raw):
            sent.append(body)
            return 202, {'ok': True}
        routes = {('GET', '/v1/migrate'): (200, {'status': {}, 'history': []}),
                  ('GET', '/v1/migrate/plan?source=disk%3Aa&target=disk%3Ab'): (200, {'problems': []}),
                  ('POST', '/v1/migrate/start'): record, ('POST', '/v1/migrate/delete-old'): record}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/migrate').status_code, 200)
            self.assertEqual(c.get('/v1/migrate/plan?source=disk:a&target=disk:b').json(), {'problems': []})
            for q in ('source=disk:a', 'source=/mnt/a&target=disk:b', 'source=disk:a&target=disk:../b', 'source=ram&target=disk:b'):
                self.assertEqual(c.get('/v1/migrate/plan?' + q).status_code, 400, q)
            ok = {'source': 'disk:a', 'target': 'disk:b', 'checksum': True, 'accept': False, 'password': 'pw'}
            self.assertEqual(c.post('/v1/migrate/start', json=dict(ok, extra=1)).status_code, 200)
            self.assertEqual(sent[-1], ok)
            for bad in (dict(ok, checksum='yes'), {k: v for k, v in ok.items() if k != 'password'}, dict(ok, source=1)):
                self.assertEqual(c.post('/v1/migrate/start', json=bad).status_code, 400, bad)
            self.assertEqual(c.post('/v1/migrate/delete-old', json={'id': 'x', 'password': 'pw'}).status_code, 200)
            self.assertEqual(c.post('/v1/migrate/rm-rf', json={}).status_code, 404)
            self.assertEqual(len(sent), 2)

    def test_compose_ports_lists_names(self):
        main.INVENTORY['docker'] = {'available': True, 'containers': [
            {'name': 'jellyfin', 'project': 'media', 'ports': [{'host': 8096, 'proto': 'tcp'}]}]}
        d = TestClient(main.app).get('/v1/compose/ports').json()
        self.assertIn({'name': 'jellyfin', 'project': 'media'}, d['containers'])
        self.assertTrue(any(p['port'] == 8096 and p['by'] == 'jellyfin' for p in d['ports']))

    def test_compose_projects(self):
        sent = []
        def record(body, raw):
            sent.append(body)
            return 200, {'ok': True}
        routes = {('GET', '/v1/compose/projects'): (200, {'projects': [{'name': 'airflow', 'storage': 'disk:disk-nvme0n1p1', 'restore': False}], 'docker': True}),
                  ('POST', '/v1/compose/projects/action'): record}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/compose/projects').json()['projects'][0]['name'], 'airflow')
            target = {'project': 'airflow', 'storage': 'disk:disk-nvme0n1p1'}
            self.assertEqual(c.post('/v1/compose/projects/action', json={**target, 'action': 'restore-on'}).status_code, 200)
            self.assertEqual(sent[-1], {**target, 'action': 'restore-on'})
            self.assertEqual(c.post('/v1/compose/projects/action', json={**target, 'action': 'start', 'password': 'pw'}).status_code, 200)
            self.assertEqual(sent[-1], {**target, 'action': 'start', 'password': 'pw'})
            for bad in ({**target, 'action': 'start'}, {**target, 'action': 'exec'}, {'project': 1, 'storage': 'usb', 'action': 'stop'}):
                self.assertEqual(c.post('/v1/compose/projects/action', json=bad).status_code, 400, bad)
            self.assertEqual(len(sent), 2)
            many = [target, {'project': 'kafka', 'storage': 'usb'}]
            self.assertEqual(c.post('/v1/compose/projects/action', json={'action': 'delete', 'projects': many, 'purge': True, 'password': 'pw'}).status_code, 200)
            self.assertEqual(sent[-1], {'action': 'delete', 'projects': many, 'purge': True, 'password': 'pw'})
            for bad in ({'action': 'stop', 'projects': many}, {'action': 'delete', 'projects': [], 'password': 'pw'},
                        {'action': 'delete', 'projects': [{'project': 1}], 'password': 'pw'}):
                self.assertEqual(c.post('/v1/compose/projects/action', json=bad).status_code, 400, bad)

    def test_shares(self):
        sent = []
        def record(status, reply):
            def handler(body, raw):
                sent.append(body)
                return status, reply
            return handler
        listing = {'installed': True, 'running': True, 'host': 'odin.local', 'shares': [
            {'name': 'media', 'path': '/mnt/ssd/media', 'access': {'alice': 'rw'}, 'guest': False}],
            'users': [{'name': 'alice', 'shares': ['media']}], 'sessions': [{'user': 'alice'}], 'clients': {'media': 2}}
        routes = {('GET', '/v1/shares'): (200, listing),
                  ('POST', '/v1/shares/save'): record(200, {'ok': True}),
                  ('POST', '/v1/shares/delete'): record(200, {'ok': True}),
                  ('POST', '/v1/shares/users'): record(409, {'ok': False, 'error': 'alice is the only user of share media.'})}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/shares').json()['users'][0]['name'], 'alice')
            share = {'name': 'media', 'path': '/mnt/ssd/media', 'access': {'alice': 'rw'}}
            self.assertEqual(c.post('/v1/shares/save', json={'share': share, 'password': 'pw'}).status_code, 200)
            self.assertEqual(sent[-1], {'share': {**share, 'comment': '', 'guest': False, 'hidden': False}, 'old': '', 'password': 'pw'})
            for bad in ({'share': share}, {'share': {**share, 'access': {'alice': 'admin'}}, 'password': 'pw'},
                        {'share': {**share, 'shell': 'x'}, 'password': 'pw'}, {'share': 'media', 'password': 'pw'},
                        {'share': {**share, 'guest': 'yes'}, 'password': 'pw'}):
                self.assertEqual(c.post('/v1/shares/save', json=bad).status_code, 400, bad)
            r = c.post('/v1/shares/users', json={'action': 'delete', 'name': 'alice', 'password': 'pw'})
            self.assertEqual((r.status_code, r.json()['error']), (409, 'alice is the only user of share media.'))
            self.assertEqual(c.post('/v1/shares/users', json={'action': 'sudo', 'name': 'alice', 'password': 'pw'}).status_code, 400)
            self.assertEqual(c.post('/v1/shares/delete', json={'name': 'media'}).status_code, 400)
            # The overview summary has counts, not user names.
            summary = main.share_summary()
            self.assertEqual(summary['shares'], [{'name': 'media', 'path': '/mnt/ssd/media', 'guest': False, 'users': 1, 'clients': 2}])
            self.assertNotIn('alice', str(summary))

    def test_files_root_mode(self):
        sent = []
        def record(status, reply):
            def handler(body, raw):
                sent.append(body)
                return status, reply
            return handler
        token = 'A' * 43
        routes = {('POST', '/v1/files/root/unlock'): record(200, {'token': token, 'until': 1, 'idle': 900}),
                  ('POST', '/v1/files/root/lock'): (200, {'ok': True}),
                  ('GET', '/v1/files/root/status'): (200, {'active': True}),
                  ('POST', '/v1/files/root/list'): record(200, {'path': 'etc', 'entries': [], 'root': True}),
                  ('POST', '/v1/files/list'): record(200, {'path': 'etc', 'entries': [], 'root': False}),
                  ('POST', '/v1/files/root/delete'): (423, {'ok': False, 'locked': True, 'error': 'Root mode is locked.'})}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.post('/v1/files/root/unlock', json={'password': 'pw'}).json()['token'], token)
            self.assertEqual(sent[-1], {'password': 'pw'})
            self.assertEqual(c.post('/v1/files/root/unlock', json={}).status_code, 400)
            # With a token the operation goes to the root helper, the token in a header (not the body).
            HEADERS.clear()
            self.assertTrue(c.post('/v1/files/list', json={'path': 'etc', 'root': token}).json()['root'])
            self.assertEqual(sent[-1], {'path': 'etc'})
            self.assertEqual(HEADERS[-1], {'X-Valkyrie-Root': token})
            self.assertFalse(c.post('/v1/files/list', json={'path': 'etc'}).json()['root'])
            self.assertEqual(HEADERS[-1], {})
            for bad in ('short', 'x' * 200, 'bad token!', 5):
                self.assertEqual(c.post('/v1/files/list', json={'path': '', 'root': bad}).status_code, 400, bad)
            r = c.post('/v1/files/delete', json={'path': 'etc', 'names': ['x'], 'root': token})
            self.assertEqual(r.status_code, 423)
            self.assertTrue(c.post('/v1/files/root/status', json={'root': token}).json()['active'])
            self.assertEqual(HEADERS[-1], {'X-Valkyrie-Root': token})
            self.assertEqual(c.post('/v1/files/root/lock', json={}).json(), {'ok': True})

    def test_terminal_sessions(self):
        sent = []
        def record(status, reply):
            def handler(body, raw):
                sent.append(body)
                return status, reply
            return handler
        routes = {('GET', '/v1/terminal/sessions'): (200, {'sessions': [{'name': 'valkyrie', 'clients': 1}], 'account': 'alice', 'max': 12}),
                  ('POST', '/v1/terminal/sessions'): record(201, {'name': 'shell-2'}),
                  ('POST', '/v1/terminal/sessions/shell-2/rename'): record(200, {'name': 'build'}),
                  ('POST', '/v1/terminal/sessions/build/close'): record(200, {'ok': True}),
                  ('POST', '/v1/terminal/sessions/gone/close'): (404, {'ok': False, 'error': 'That session no longer exists.'})}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/terminal/sessions').json()['sessions'][0]['name'], 'valkyrie')
            self.assertEqual(c.post('/v1/terminal/sessions', json={}).json(), {'name': 'shell-2'})
            self.assertEqual(sent[-1], {'name': ''})
            self.assertEqual(c.post('/v1/terminal/sessions/shell-2/rename', json={'name': 'build'}).status_code, 200)
            self.assertEqual(sent[-1], {'name': 'build'})
            self.assertEqual(c.post('/v1/terminal/sessions/build/close', json={}).status_code, 200)
            r = c.post('/v1/terminal/sessions/gone/close', json={})
            self.assertEqual((r.status_code, r.json()['error']), (404, 'That session no longer exists.'))
            for bad in ({'name': 'a b'}, {'name': 'x:1'}, {'name': 5}, {'name': '-x'}):
                self.assertEqual(c.post('/v1/terminal/sessions', json=bad).status_code, 400, bad)
            self.assertEqual(c.post('/v1/terminal/sessions/shell-2/rename', json={'name': 'a.b'}).status_code, 400)
            self.assertEqual(c.post('/v1/terminal/sessions/a.b/close', json={}).status_code, 400)

    def test_container_management(self):
        sent = []
        def record(status, reply):
            def handler(body, raw):
                sent.append(body)
                return status, reply
            return handler
        def update(body, raw):
            sent.append(body)
            return (202, {'ok': True}) if body['password'] == 'right' else (403, {'ok': False, 'error': 'Incorrect password'})
        routes = {('GET', '/v1/docker/containers/web'): (200, {'name': 'web', 'spec': {'image': 'nginx'}}),
                  ('GET', '/v1/docker/containers/web/logs?tail=200&since=2026-12-19T10%3A00%3A00Z'): (200, {'lines': [{'t': 'x', 's': 'out', 'x': 'hi'}]}),
                  ('POST', '/v1/docker/containers/web/action'): record(200, {'ok': True}),
                  ('POST', '/v1/docker/containers/web/update'): update,
                  ('POST', '/v1/docker/containers/web/remove'): record(202, {'ok': True}),
                  ('GET', '/v1/docker/job'): (200, {'running': False, 'phase': 'Done'}),
                  ('POST', '/v1/docker/bulk'): record(202, {'ok': True}),
                  ('GET', '/v1/docker/containers'): (200, {'available': True, 'containers': []})}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/docker/containers/web').json()['spec']['image'], 'nginx')
            self.assertEqual(c.get('/v1/docker/containers/web/logs?tail=200&since=2026-12-19T10:00:00Z').json()['lines'][0]['x'], 'hi')
            self.assertEqual(c.get('/v1/docker/containers/web/logs?tail=9000').status_code, 400)
            self.assertEqual(c.get('/v1/docker/containers/web/logs?since=a%26b').status_code, 400)
            self.assertEqual(c.post('/v1/docker/containers/web/restart', json={}).json(), {'ok': True})
            self.assertEqual(sent[-1], {'action': 'restart'})
            self.assertEqual(c.post('/v1/docker/containers/web/update', json={'spec': {'name': 'web'}, 'pull': 1, 'password': 'right', 'x': 1}).status_code, 200)
            self.assertEqual(sent[-1], {'spec': {'name': 'web'}, 'pull': True, 'password': 'right'})
            self.assertEqual(c.post('/v1/docker/containers/web/update', json={'spec': {}, 'password': 'wrong'}).status_code, 403)
            self.assertEqual(c.post('/v1/docker/containers/web/update', json={'spec': 'x', 'password': 'right'}).status_code, 400)
            self.assertEqual(c.post('/v1/docker/containers/web/remove', json={'password': 'right', 'volumes': True}).status_code, 200)
            self.assertEqual(sent[-1], {'volumes': True, 'password': 'right'})
            self.assertEqual(c.post('/v1/docker/containers/web/exec', json={}).status_code, 404)
            self.assertEqual(c.post('/v1/docker/containers/..%2Fx/start', json={}).status_code, 404)
            self.assertEqual(c.get('/v1/docker/containers/bad%20name').status_code, 400)
            self.assertEqual(c.get('/v1/docker/job').json()['phase'], 'Done')
            self.assertEqual(c.post('/v1/docker/bulk', json={'names': ['web', 'db'], 'action': 'stop', 'password': 'ignored'}).status_code, 200)
            self.assertEqual(sent[-1], {'names': ['web', 'db'], 'action': 'stop', 'volumes': False})
            self.assertEqual(c.post('/v1/docker/bulk', json={'names': ['web'], 'action': 'remove', 'password': 'right', 'volumes': 1}).status_code, 200)
            self.assertEqual(sent[-1], {'names': ['web'], 'action': 'remove', 'volumes': True, 'password': 'right'})
            for bad in ({'names': [], 'action': 'stop'}, {'names': ['../x'], 'action': 'stop'}, {'names': ['web'], 'action': 'exec'},
                        {'names': 'web', 'action': 'stop'}, {'names': ['web'], 'action': 'remove'}):
                self.assertEqual(c.post('/v1/docker/bulk', json=bad).status_code, 400, bad)

    def test_disks(self):
        sent = []
        def op(body, raw):
            sent.append(body)
            return (202, {'ok': True}) if body.get('password') == 'right' else (409, {'ok': False, 'error': 'This disk is protected'})
        routes = {('GET', '/v1/disks'): (200, {'disks': [{'name': 'sdb'}]}),
                  ('GET', '/v1/disks/job'): (200, {'running': False, 'steps': []}),
                  ('GET', '/v1/disks/sdb/smart'): (200, {'smart_status': {'passed': True}}),
                  ('POST', '/v1/disks/op'): op}
        a, b = self.client(routes)
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.get('/v1/disks').json()['disks'][0]['name'], 'sdb')
            self.assertTrue(c.get('/v1/disks/sdb/smart').json()['smart_status']['passed'])
            self.assertEqual(c.get('/v1/disks/sdb1x/smart').status_code, 400)
            r = c.post('/v1/disks/op', json={'kind': 'format', 'device': 'sdb2', 'fstype': 'ext4', 'confirm': 'sdb', 'password': 'right', 'extra': 'dropped'})
            self.assertEqual(r.status_code, 200)
            self.assertEqual(sent[-1], {'kind': 'format', 'device': 'sdb2', 'fstype': 'ext4', 'confirm': 'sdb', 'password': 'right'})
            self.assertEqual(c.post('/v1/disks/op', json={'kind': 'wipe', 'device': 'sda', 'confirm': 'sda', 'password': 'x'}).status_code, 409)
            self.assertEqual(c.post('/v1/disks/op', json={'kind': 'create', 'size': '5', 'password': 'right'}).status_code, 400)
            self.assertEqual(c.post('/v1/disks/op', json={'kind': 'create', 'size': True, 'password': 'right'}).status_code, 400)
            self.assertEqual(c.post('/v1/disks/op', json={'kind': 'mount'}).status_code, 400)
            c.post('/v1/disks/op', json={'kind': 'props', 'device': 'sdb1', 'attrs': ['LegacyBIOSBootable'], 'name': 'Boot', 'part_type': 'EF', 'boot': False, 'password': 'right'})
            self.assertEqual(sent[-1]['attrs'], ['LegacyBIOSBootable'])
            self.assertEqual(c.post('/v1/disks/op', json={'kind': 'props', 'attrs': [1], 'password': 'right'}).status_code, 400)
            self.assertEqual(c.post('/v1/disks/op', json={'kind': 'props', 'attrs': 'x', 'password': 'right'}).status_code, 400)
            self.assertFalse(c.get('/v1/disks/job').json()['running'])

    def test_file_ops_and_tickets(self):
        a, b = self.client({('POST', '/v1/files/list'): (200, {'path': '', 'entries': []}),
                            ('POST', '/v1/files/stat'): lambda body, raw: (200, {'kind': 'file', 'name': 'a.txt'}) if body['path'] == 'a.txt' else (400, {'error': 'Not found: /nope'})})
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.post('/v1/files/list', json={'path': ''}).json()['entries'], [])
            self.assertEqual(c.post('/v1/files/chmod', json={}).status_code, 404)
            self.assertEqual(c.post('/v1/files/ticket', json={'path': 'nope'}).status_code, 400)
            t = c.post('/v1/files/ticket', json={'path': 'a.txt'}).json()['ticket']
            self.assertIn(t, main.TICKETS)
            self.assertEqual(c.get('/v1/files/download?ticket=wrong').status_code, 401)
            main.TICKETS[t] = main.TICKETS[t][:4] + (0,)  # expired
            self.assertEqual(c.get('/v1/files/download?ticket=' + t).status_code, 401)
            self.assertNotIn(t, main.TICKETS)  # single use
            self.assertEqual(c.put('/v1/files/upload?dir=&name=a', content=b'x').status_code, 503)

    def test_verify(self):
        a, b = self.client({('POST', '/internal/verify'): lambda body, raw: (200, {'ok': raw == b'pw'})})
        with a, b, TestClient(main.app) as c:
            self.assertTrue(c.post('/internal/verify', content=b'pw').json()['ok'])
            for bad in (b'', b'pw\n', b'x' * 513):
                self.assertFalse(c.post('/internal/verify', content=bad).json()['ok'])

    def test_app_edit_route(self):
        a, b = self.client({})
        with a, b, TestClient(main.app) as c:
            self.assertEqual(c.post('/v1/apps', json={'key': 'c:web', 'title': 'Web'}).json(), {'ok': True})
            self.assertEqual(apps.load_custom()['c:web']['title'], 'Web')
            self.assertEqual(c.post('/v1/apps', json={'key': 'c:web', 'scheme': 'ftp'}).status_code, 400)
            self.assertEqual(c.post('/v1/apps', content=b'[]').status_code, 400)
            self.assertEqual(c.post('/v1/apps', json={'key': 'c:web', 'reset': True}).json(), {'ok': True})


if __name__ == '__main__':
    unittest.main()
