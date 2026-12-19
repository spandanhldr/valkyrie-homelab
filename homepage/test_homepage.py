import json
import os
import tempfile
import unittest
from pathlib import Path
import django

os.environ['DJANGO_SETTINGS_MODULE']='homepage.settings'
django.setup()
from django.test import Client
from homepage import discovery as d

class HomepageTests(unittest.TestCase):
    def test_settings(self):
        cfg=d.read_config()
        self.assertEqual(cfg['dashboard_port'],80)
        ports=[x['port'] for x in cfg['links']]
        self.assertEqual(len(ports),len(set(ports)))
        self.assertTrue(cfg['title'].strip())

    def test_lan(self):
        c=Client(HTTP_HOST='valkyrie.local')
        self.assertContainsPage(c.get('/'))
        self.assertIn('services',c.get('/api/services/').json())
        self.assertEqual(c.get('/',REMOTE_ADDR='203.0.113.5').status_code,403)

    def assertContainsPage(self,response):
        self.assertEqual(response.status_code,200)
        self.assertIn(b'/api/services/',response.content)

    def test_cache(self):
        with tempfile.TemporaryDirectory() as tmp:
            path=Path(tmp)/'cache'
            d.write_json(path,{'hello':1})
            t=path.stat().st_mtime_ns
            d.write_json(path,{'hello':1})
            self.assertEqual(path.stat().st_mtime_ns,t)
