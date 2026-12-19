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


if __name__ == '__main__':
    unittest.main()
