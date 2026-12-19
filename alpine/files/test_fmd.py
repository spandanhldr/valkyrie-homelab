"""Unit tests for the file manager's path confinement. Run: python3 -m unittest test_fmd"""
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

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



if __name__ == '__main__':
    unittest.main()
