"""Run the actual API server with the agent deliberately unavailable, without root or Docker."""
import http.client
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time
import unittest

import helpers  # noqa: F401


class SocketTests(unittest.TestCase):
    def test_private_listener(self):
        if not hasattr(os, "geteuid"):
            self.skipTest("Private socket runtime requires Linux/Unix")
        try:
            probe = socket.socket(socket.AF_UNIX)
            probe.close()
        except PermissionError:
            self.skipTest("Sandbox does not permit Unix sockets")
        if os.geteuid() == 0:
            self.skipTest("The API deliberately refuses root")
        with tempfile.TemporaryDirectory() as t:
            path = str(Path(t) / "api.sock")
            code = f"import sys; sys.path.insert(0, {str(helpers.ROOT)!r}); from valkyrie_api import settings, main; settings.API_SOCKET={path!r}; settings.AGENT_SOCKET={str(Path(t) / 'missing.sock')!r}; main.main()"
            child = subprocess.Popen([sys.executable, "-c", code], stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            try:
                for _ in range(60):
                    if os.path.exists(path):
                        break
                    if child.poll() is not None:
                        self.fail(child.stdout.read().decode())
                    time.sleep(.1)
                self.assertEqual(os.stat(path).st_mode & 0o777, 0o600)
                class Client(http.client.HTTPConnection):
                    def connect(self):
                        self.sock = socket.socket(socket.AF_UNIX)
                        self.sock.settimeout(3)
                        self.sock.connect(path)
                client = Client("localhost", timeout=3)
                try:
                    client.request("GET", "/v1/health")
                    response = client.getresponse()
                    self.assertEqual(response.status, 503)
                    self.assertEqual(json.loads(response.read()), {"version":2,"ok":False,"agent":False})
                finally:
                    client.close()
            finally:
                child.terminate()
                child.communicate(timeout=10)
