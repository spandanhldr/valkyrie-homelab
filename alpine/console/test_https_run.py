"""DHCP address/subnet changes without changing the real test machine's network."""
import importlib.util
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("https_run", HERE / "https-run.py")
https = importlib.util.module_from_spec(spec)
spec.loader.exec_module(https)
TEMPLATE = (HERE / "https-nginx.conf").read_text().replace("@FQDN@", "valkyrie.local")


def nic(name, ip, prefix=24, flags=("UP",)):
    return {"ifname": name, "flags": flags, "addr_info": [
        {"family": "inet", "scope": "global", "local": ip, "prefixlen": prefix}]}


class NetworkTests(unittest.TestCase):
    def test_dhcp_address_and_subnet_changed(self):
        route = [{"dev": "wlan0", "gateway": "192.168.1.1"}]
        old = https.select_lan(route, [nic("docker0", "172.17.0.1"), nic("wlan0", "192.168.1.100")], lambda n: n == "wlan0")
        new = https.select_lan([{"dev": "wlan0", "gateway": "192.168.29.1"}],
                               [nic("docker0", "172.17.0.1"), nic("wlan0", "192.168.29.42")], lambda n: n == "wlan0")
        self.assertEqual(old, ("192.168.1.100", "192.168.1.0/24"))
        self.assertEqual(new, ("192.168.29.42", "192.168.29.0/24"))
        result = https.render(TEMPLATE, new)
        self.assertIn("listen 192.168.29.42:80;", result)
        self.assertIn("listen 192.168.29.42:443 ssl;", result)
        self.assertIn("allow 192.168.29.0/24;", result)
        self.assertIn("deny all;", result)
        self.assertNotIn("192.168.1.100", result)
        self.assertNotIn("listen 0.0.0.0", result)

    def test_preferred_route_and_source(self):
        eth = nic("eth0", "192.168.1.100")
        eth["addr_info"] += nic("eth0", "192.168.1.101")["addr_info"]
        self.assertEqual(https.select_lan([
            {"dev": "wlan0", "metric": 500},
            {"dev": "eth0", "metric": 100, "prefsrc": "192.168.1.101"},
        ], [nic("wlan0", "10.1.2.3"), eth], lambda n: n in ("eth0", "wlan0")), ("192.168.1.101", "192.168.1.0/24"))

    def test_no_route_and_no_lan(self):
        physical = lambda dev: dev == "eth0"
        self.assertEqual(https.select_lan([], [nic("docker0", "172.17.0.1"),
                                               nic("eth0", "192.168.1.10")], physical),
                         ("192.168.1.10", "192.168.1.0/24"))
        for bad in [nic("eth0", "192.168.1.10", flags=()), nic("eth0", "169.254.1.1"),
                    nic("eth0", "192.168.1.10", prefix=0), nic("docker0", "172.17.0.1")]:
            self.assertIsNone(https.select_lan([], [bad], physical))
        self.assertIsNone(https.select_lan([{"dev": "docker0"}], [nic("docker0", "172.17.0.1")], physical))
        with self.assertRaises(ValueError):
            https.render(TEMPLATE, ("192.168.1.100", "0.0.0.0/0"))

    def test_listener_rebind_and_disconnect(self):
        old = ("192.168.1.100", "192.168.1.0/24")
        new = ("192.168.29.42", "192.168.29.0/24")
        with tempfile.TemporaryDirectory() as tmp:
            run = Path(tmp)
            listener = https.Listener(TEMPLATE, run)
            children = []

            def spawn(_):
                child = Mock(pid=123 + len(children))
                child.poll.return_value = None
                (run / "nginx.pid").write_text(str(child.pid))
                children.append(child)
                return child

            with patch.object(https.subprocess, "Popen", side_effect=spawn), \
                    patch.object(https.subprocess, "run"), \
                    patch.object(https.socket, "create_connection"):
                listener.reconcile(old)
                self.assertEqual((run / "active").read_text().strip(), " ".join(old))
                listener.reconcile(old)
                self.assertEqual(len(children), 1)
                listener.reconcile(new)
                children[0].terminate.assert_called_once()
                self.assertEqual(len(children), 2)
                self.assertIn("allow 192.168.29.0/24;", (run / "nginx.conf").read_text())
                listener.reconcile(None)
                children[1].terminate.assert_called_once()
                self.assertFalse((run / "active").exists())
                self.assertIsNone(listener.active)
                listener.reconcile(new)
                self.assertEqual(len(children), 3)
                listener.stop()


if __name__ == "__main__":
    unittest.main()
