"""Check that the backend cannot bypass the private session gateway."""
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parent
INTEGRATION = ROOT.parent.parent / "alpine" / "installer"

class TerminalConnectorTests(unittest.TestCase):
    def test_no_password_or_ssh_replay(self):
        script = (ROOT / 'terminal-connect.sh').read_text()
        self.assertIn('[ "$(id -un)" = bubun ] || exit 1', script)
        self.assertIn('exec /usr/bin/tmux new-session -A -s valkyrie-web', script)
        self.assertNotIn('/usr/bin/ssh', script)
        self.assertNotIn('password', script)

    def test_private_unix_listener(self):
        service = (INTEGRATION / 'terminal-openrc').read_text()
        self.assertIn('command_user="bubun"', service)
        self.assertIn('--interface /run/valkyrie-terminal/ttyd.sock', service)
        self.assertIn('--mode 0700', service)
        self.assertIn('--check-origin', service)
        self.assertNotIn('--port 9445', service)
        setup = (INTEGRATION / 'terminal-setup.sh').read_text()
        self.assertIn('apk add ttyd tmux', setup)
        self.assertIn('test -S /run/valkyrie-terminal/ttyd.sock', setup)

if __name__ == '__main__':
    unittest.main()

