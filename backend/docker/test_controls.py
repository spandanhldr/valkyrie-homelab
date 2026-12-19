"""Exercise power routes with all authentication and actual power commands mocked."""
import http.client
from contextlib import closing
import threading
import unittest
from unittest.mock import patch
from http.server import ThreadingHTTPServer
import subprocess

import server as app


class PowerTests(unittest.TestCase):
    def setUp(self):
        self.http = ThreadingHTTPServer(('127.0.0.1',0),app.Handler)
        self.host = '127.0.0.1:'+str(self.http.server_port)
        self.http.hosts = {self.host}
        self.thread = threading.Thread(target=self.http.serve_forever,daemon=True)
        self.thread.start()
        self.addCleanup(self.http.server_close)
        self.addCleanup(self.http.shutdown)
        self.auth = patch.object(app,'authenticate',side_effect=lambda pwd: pwd==b'test-only')
        self.verify = self.auth.start()
        self.addCleanup(self.auth.stop)
        self.run = patch.object(app.subprocess,'run')
        self.command = self.run.start()
        self.addCleanup(self.run.stop)
        marker = patch.object(app, 'AGENT_POWER_ENABLED')
        self.marker = marker.start()
        self.marker.is_file.return_value = False
        self.addCleanup(marker.stop)
        app.POWER_PENDING = False
        app.STATE['running'] = False

    def request(self,method,path,body=None,origin=None):
        with closing(http.client.HTTPConnection(self.host,timeout=5)) as c:
            c.request(method,path,body=body,headers={'Host':self.host,
                  'Origin':origin or 'https://'+self.host})
            r=c.getresponse()
            self.headers=dict(r.getheaders())
            return r.status,r.read()

    def test_frame_policy(self):
        status, page = self.request('GET','/embedded')
        self.assertEqual(status,200)
        self.assertIn(b'class="embedded"',page)
        self.assertIn('frame-ancestors https://valkyrie.local https://192.168.1.100;',
                      self.headers['Content-Security-Policy'])
        self.command.assert_not_called()
        self.verify.assert_not_called()
        for path in ('/','/power/reboot','/power/poweroff','/storage'):
            self.assertEqual(self.request('GET',path)[0],200)
            self.assertIn("frame-ancestors 'none';",self.headers['Content-Security-Policy'])

    def test_get_no_power(self):
        status,page=self.request('GET','/power/reboot')
        self.assertEqual(status,200)
        self.assertIn(b'Confirm power action',page)
        self.command.assert_not_called()

    def test_origin_password_and_allowlist(self):
        self.assertEqual(self.request('POST','/power/reboot',b'test-only\n','https://invalid.example')[0],403)
        self.verify.assert_not_called()
        self.assertEqual(self.request('POST','/power/reboot',b'bad\n')[0],401)
        self.assertEqual(self.request('POST','/power/suspend',b'test-only\n')[0],400)
        self.command.assert_not_called()

    def test_reboot_and_duplicate(self):
        self.assertEqual(self.request('POST','/power/reboot',b'test-only\n')[0],202)
        self.assertEqual(self.command.call_args.args[0],['/sbin/reboot'])
        self.assertEqual(self.request('POST','/power/poweroff',b'test-only\n')[0],409)
        self.assertEqual(self.command.call_count,1)

    def test_block_while_installing(self):
        app.STATE['running']=True
        self.assertEqual(self.request('POST','/power/poweroff',b'test-only\n')[0],409)
        self.command.assert_not_called()

    def test_agent_power_and_fail_closed(self):
        self.marker.is_file.return_value = True
        with patch.object(app, 'agent_power', side_effect=OSError('unavailable')) as agent:
            self.assertEqual(self.request('POST','/power/reboot',b'bad\n')[0],401)
            agent.assert_not_called()
            self.assertEqual(self.request('POST','/power/reboot',b'test-only\n')[0],500)
            self.assertFalse(app.POWER_PENDING)
            agent.side_effect = None
            self.assertEqual(self.request('POST','/power/poweroff',b'test-only\n')[0],202)
            agent.assert_called_with('poweroff')
            self.assertEqual(agent.call_count,2)
            self.assertEqual(self.request('POST','/power/reboot',b'test-only\n')[0],409)
        self.command.assert_not_called()

    def test_poweroff_and_failed_command(self):
        self.command.side_effect=subprocess.CalledProcessError(1,['poweroff'])
        self.assertEqual(self.request('POST','/power/poweroff',b'test-only\n')[0],500)
        self.assertFalse(app.POWER_PENDING)
        self.command.side_effect=None
        self.assertEqual(self.request('POST','/power/poweroff',b'test-only\n')[0],202)
        self.assertEqual(self.command.call_args.args[0],['/sbin/poweroff'])


if __name__=='__main__':
    unittest.main()

