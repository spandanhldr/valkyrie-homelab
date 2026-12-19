"""Unit tests for the file manager's path confinement. Run: python3 -m unittest test_fmd"""
import os
import io
import time
from types import SimpleNamespace
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch, Mock

import fmd


class PathTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.home = Path(os.path.realpath(self.tmp.name))
        (self.home / 'docs').mkdir()
        (self.home / 'docs' / 'a.txt').write_text('a')
        os.symlink('/etc', self.home / 'out')
        os.symlink(self.home / 'docs', self.home / 'inside')
        self.p = patch.object(fmd, 'home', return_value=self.home)
        self.p.start()

    def tearDown(self):
        self.p.stop()
        self.tmp.cleanup()

    def test_rejects_escapes(self):
        for rel in ('..', '../x', 'docs/../../x', 'docs/./a.txt', 'a\x00b', 'docs//a.txt'):
            with self.assertRaises(ValueError, msg=rel):
                fmd.resolve(rel)
        with self.assertRaises(ValueError):
            fmd.resolve('out')                       # symlink leading outside home
        with self.assertRaises(ValueError):
            fmd.upload_target('out', 'x.txt')
        with self.assertRaises(ValueError):
            fmd.upload_target('', '../x.txt')
        for bad in ('', '.', '..', 'a/b', 'a\\b', 'x\ny'):
            with self.assertRaises(ValueError, msg=repr(bad)):
                fmd.name_ok(bad)

    def test_allows_inside(self):
        self.assertEqual(fmd.resolve('docs/a.txt'), self.home / 'docs' / 'a.txt')
        self.assertEqual(fmd.resolve('inside/a.txt'), self.home / 'inside' / 'a.txt')   # link within home
        target = fmd.upload_target('', 'new/deep/file.txt')
        self.assertEqual(target, self.home / 'new' / 'deep' / 'file.txt')
        self.assertTrue((self.home / 'new' / 'deep').is_dir())

    def test_listing_and_move(self):
        names = {e['name']: e for e in fmd.listing('')['entries']}
        self.assertEqual(names['out']['link'], True)
        self.assertEqual(names['docs']['type'], 'dir')
        with self.assertRaises(ValueError):
            fmd.move('', ['docs'], 'docs')           # into itself
        fmd.mkdir('', 'archive')
        fmd.move('docs', ['a.txt'], 'archive')
        self.assertTrue((self.home / 'archive' / 'a.txt').exists())
        self.assertEqual(fmd.exists('', ['archive', 'nope']), ['archive'])
        fmd.delete('', ['archive'])
        self.assertFalse((self.home / 'archive').exists())

    def test_copy_files_and_folders(self):
        fmd.mkdir('', 'archive')
        fmd.copy_items('', ['docs'], 'archive')
        self.assertEqual((self.home / 'archive/docs/a.txt').read_text(), 'a')
        self.assertTrue((self.home / 'docs/a.txt').is_file())
        fmd.copy_items('docs', ['a.txt'], 'archive')
        self.assertEqual((self.home / 'archive/a.txt').read_text(), 'a')
        with self.assertRaises(ValueError):
            fmd.copy_items('docs', ['a.txt'], 'archive')

    def test_copy_rejects_unsafe_sources_and_destinations(self):
        fmd.mkdir('', 'archive')
        for source, names, dest in [('', ['docs'], 'docs'), ('', ['out'], 'archive'),
                                    ('', ['inside'], 'archive'), ('docs', ['a.txt'], '../'),
                                    ('docs', ['a.txt'], 'out'), ('inside', ['a.txt'], 'archive')]:
            with self.assertRaises((ValueError, OSError), msg=(source, names, dest)):
                fmd.copy_items(source, names, dest)
        os.symlink('/etc/passwd', self.home / 'docs/link')
        with self.assertRaises(ValueError):
            fmd.copy_items('', ['docs'], 'archive')
        self.assertEqual(list((self.home / 'archive').iterdir()), [])
        os.mkfifo(self.home / 'pipe')
        with self.assertRaises(ValueError):
            fmd.copy_items('', ['pipe'], 'archive')

    def test_copy_space_and_collision_preflight(self):
        fmd.mkdir('', 'archive')
        (self.home / 'docs/b.txt').write_text('b')
        (self.home / 'archive/b.txt').write_text('original')
        with self.assertRaises(ValueError):
            fmd.copy_items('docs', ['a.txt', 'b.txt'], 'archive')
        self.assertFalse((self.home / 'archive/a.txt').exists())
        self.assertEqual((self.home / 'archive/b.txt').read_text(), 'original')
        with patch.object(fmd, 'RESERVE', 10**20), self.assertRaises(ValueError):
            fmd.copy_items('docs', ['a.txt'], 'archive')
        self.assertFalse((self.home / 'archive/a.txt').exists())



class ReleasedWorkspaceTests(unittest.TestCase):
    def handler(self):
        h = fmd.Handler.__new__(fmd.Handler)
        h.server = Mock(ip='192.168.1.100', hosts={'valkyrie.local:9447'})
        h.send_header = Mock()
        h.reply = Mock()
        h.json = Mock()
        h.host_ok = Mock(return_value=True)
        return h

    def test_release_static_file_only_after_privilege_drop(self):
        with tempfile.TemporaryDirectory() as td:
            resource = Path(td) / 'files-ui.html'
            valid = fmd.WORKSPACE_MARKER + b'<!doctype html><html></html>'
            with patch.object(fmd, 'WORKSPACE', resource):
                with patch.object(fmd.os, 'geteuid', return_value=0):
                    with self.assertRaises(RuntimeError):
                        fmd.read_workspace()
                real_fstat = os.fstat
                def root_meta(fd):
                    st = real_fstat(fd)
                    return SimpleNamespace(st_mode=st.st_mode, st_size=st.st_size, st_uid=0)
                with patch.object(fmd.os, 'geteuid', return_value=1000), \
                        patch.object(fmd.os, 'fstat', side_effect=root_meta):
                    self.assertIsNone(fmd.read_workspace())
                    resource.write_bytes(b'incompatible')
                    self.assertIsNone(fmd.read_workspace())
                    resource.write_bytes(valid)
                    self.assertEqual(fmd.read_workspace(), valid)
                    resource.chmod(0o666)
                    self.assertIsNone(fmd.read_workspace())
                    resource.chmod(0o644)
                    with patch.object(fmd.os, 'fstat', return_value=SimpleNamespace(st_mode=0o100644, st_size=len(valid), st_uid=1000)):
                        self.assertIsNone(fmd.read_workspace())
                    resource.write_bytes(valid + b'x' * fmd.WORKSPACE_LIMIT)
                    self.assertIsNone(fmd.read_workspace())
                    resource.unlink()
                    resource.symlink_to('/etc/passwd')
                    self.assertIsNone(fmd.read_workspace())

    def test_workspace_csp_and_recovery(self):
        h = self.handler()
        h.headers_common(workspace=True)
        headers = dict(c.args for c in h.send_header.call_args_list)
        csp = headers['Content-Security-Policy']
        self.assertIn('sandbox allow-scripts allow-downloads allow-modals', csp)
        self.assertNotIn('allow-same-origin', csp)
        self.assertNotIn('allow-forms', csp)
        self.assertIn("connect-src 'none'", csp)
        self.assertIn('frame-ancestors https://valkyrie.local:9447', csp)
        self.assertEqual(headers['Cache-Control'], 'no-store')
        with patch.object(fmd, 'PAGE', {'shell': b'<html lang="en">shell', 'index': b'<html lang="en">recovery'}):
            with patch.object(fmd, 'read_workspace', return_value=None):
                h.path = '/embedded'
                h.do_GET()
                self.assertIn(b'recovery', h.reply.call_args.args[1])
                h.path = '/workspace'
                h.do_GET()
                self.assertEqual(h.reply.call_args.args[0], 503)
                self.assertTrue(h.reply.call_args.kwargs['workspace'])
            with patch.object(fmd, 'read_workspace', return_value=b'released document'):
                h.path = '/embedded'
                h.do_GET()
                self.assertTrue(h.reply.call_args.kwargs['shell'])
                self.assertIn(b'class="embedded"', h.reply.call_args.args[1])
                h.path = '/workspace'
                h.do_GET()
                self.assertTrue(h.reply.call_args.kwargs['workspace'])
                h.path = '/recovery-embedded'
                h.do_GET()
                self.assertIn(b'recovery', h.reply.call_args.args[1])
                self.assertFalse(h.reply.call_args.kwargs['shell'])

    def test_lock_revokes_session_and_download_ticket(self):
        h = self.handler()
        expires = time.monotonic() + 600
        with patch.object(fmd, 'TOKENS', {'first': expires, 'other': expires}), \
                patch.object(fmd, 'TICKETS', {'one': ('docs', expires, 'first')}):
            h.headers = {'Host': 'valkyrie.local:9447', 'Origin': 'https://valkyrie.local:9447',
                         'Content-Length': '2', 'Authorization': 'Bearer first'}
            h.rfile = io.BytesIO(b'{}')
            h.path = '/api/lock'
            h.do_POST()
            self.assertFalse(fmd.token_ok('Bearer first'))
            self.assertTrue(fmd.token_ok('Bearer other'))
            h.download({'ticket': ['one']})
            self.assertEqual(h.reply.call_args.args[0], 401)

    def test_opaque_origin_cannot_use_backend_api_directly(self):
        h = self.handler()
        h.headers = {'Host': 'valkyrie.local:9447', 'Origin': 'null'}
        h.path = '/api/unlock'
        h.do_POST()
        self.assertEqual(h.reply.call_args.args[0], 403)


if __name__ == '__main__':
    unittest.main()
