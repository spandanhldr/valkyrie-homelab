"""Test the connector's command line without opening an SSH session."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent


class TerminalConnectorTests(unittest.TestCase):
    def test_login_then_attach(self):
        script = (ROOT / 'terminal-connect.sh').read_text()
        self.assertEqual(script.count('exec /usr/bin/ssh '), 1)
        # Substitute a recording executable; never contact a real SSH server.
        with tempfile.TemporaryDirectory() as temp:
            recorder = Path(temp) / 'ssh-recorder.py'
            recorder.write_text('import json, sys\nprint(json.dumps(sys.argv[1:]))\n')
            env = dict(os.environ, TEST_PYTHON=sys.executable, TEST_RECORDER=str(recorder))
            command = script.replace('exec /usr/bin/ssh ', 'exec "$TEST_PYTHON" "$TEST_RECORDER" ', 1)
            result = subprocess.run(['sh', '-s'], input=command, text=True,
                                    capture_output=True, check=True, env=env)
            args = json.loads(result.stdout)
        self.assertEqual(args[-2:], ['bubun@127.0.0.1',
                         'exec /usr/bin/tmux new-session -A -s valkyrie-web'])
        for required in ('-tt', 'PubkeyAuthentication=no', 'StrictHostKeyChecking=yes',
                         'IdentityAgent=none', 'ClearAllForwardings=yes',
                         'PreferredAuthentications=password,keyboard-interactive'):
            self.assertIn(required, args)

    def test_setup_installs_tmux(self):
        setup = (ROOT / 'terminal-setup.sh').read_text()
        self.assertIn('apk add ttyd tmux', setup)
        self.assertIn('test -x /usr/bin/tmux', setup)
        self.assertIn('apk cache sync', setup)
        self.assertIn('lbu commit', setup)


if __name__ == '__main__':
    unittest.main()
