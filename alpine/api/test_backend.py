import unittest
from unittest.mock import patch

from fastapi.testclient import TestClient
import backend


class BackendTests(unittest.TestCase):
    def test_health_and_inventory(self):
        def agent(path, password=None):
            self.assertIsNone(password)
            if path.endswith("health"):
                return 200, {"ok": True, "version": 1}
            self.assertEqual(path, "/v1/docker/containers")
            return 200, {"available": True, "containers": [{"name": "portainer"}]}
        with patch.object(backend, "agent", side_effect=agent), TestClient(backend.app) as c:
            self.assertEqual(c.get("/v1/health").json(), {"ok": True, "agent": True, "version": 1})
            self.assertEqual(c.get("/v1/overview").json()["docker"]["containers"], [{"name": "portainer"}])
            self.assertEqual(c.post("/v1/system/reboot").status_code, 404)
            self.assertEqual(c.get("/docs").status_code, 404)

    def test_verify_and_outage(self):
        with patch.object(backend, "agent", return_value=(200, {"ok": True})) as agent, TestClient(backend.app) as c:
            self.assertEqual(c.post("/internal/verify", content=b"test-password").json(), {"ok": True})
            agent.assert_called_once_with("/internal/verify", b"test-password")
            for val in (b"", b"invalid\n", b"x"*513):
                self.assertFalse(c.post("/internal/verify", content=val).json()["ok"])
            agent.assert_called_once()
            agent.side_effect = OSError
            self.assertFalse(c.post("/internal/verify", content=b"test").json()["ok"])
            self.assertEqual(c.get("/v1/health").status_code, 503)
            self.assertFalse(c.get("/v1/docker/containers").json()["available"])
