"""The release workflow runs this alongside the Django unit tests."""
import pathlib
import shutil
import subprocess
import unittest

ROOT = pathlib.Path(__file__).resolve().parent


class ReleasedFilesUITests(unittest.TestCase):
    def test_released_workspace_contract(self):
        html = (ROOT / "files-ui.html").read_bytes()
        self.assertTrue(html.startswith(b"<!-- valkyrie-files-workspace:v1 -->"))
        self.assertLess(len(html), 512 * 1024)
        for forbidden in (b'id="password"', b'/api/unlock', b'Authorization', b'sessionStorage'):
            self.assertNotIn(forbidden, html)

    @unittest.skipUnless(shutil.which("node"), "Node.js required for simulated browser tests")
    def test_workspace_controller(self):
        subprocess.run(["node", "--test", str(ROOT / "test_files_ui.js")], check=True, timeout=60)
