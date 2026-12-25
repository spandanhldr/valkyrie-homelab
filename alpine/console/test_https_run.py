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



def nic6(name, *addrs, flags=("UP",)):
    return {"ifname": name, "flags": flags, "addr_info": [
        {"family": "inet6", "scope": scope, "local": ip, "prefixlen": 64, **extra} for ip, scope, extra in addrs]}


ROUTES6 = [{"dst": "2401:4900:1c5a:abcd::/64", "dev": "wlan0"}, {"dst": "fe80::/64", "dev": "wlan0"},
           {"dst": "fd12:3456:789a::/64", "dev": "wlan0"}, {"dst": "fe80::/64", "dev": "docker0"},
           {"dst": "default", "dev": "wlan0", "gateway": "fe80::1"}, {"dst": "::/0", "dev": "wlan0"},
           {"dst": "2000::/3", "dev": "wlan0", "gateway": "fe80::1"}, {"dst": "fd00:d0c::/64", "dev": "docker0"}]
IFACES6 = [nic6("wlan0", ("2401:4900:1c5a:abcd::5", "global", {}), ("fe80::5", "link", {}),
                ("2401:4900:1c5a:abcd::6", "global", {"tentative": True})),
           nic6("docker0", ("fe80::42", "link", {}), ("fd00:d0c::1", "global", {}))]


class IPv6Tests(unittest.TestCase):
    def test_networks_of_the_lan_interface_only(self):
        dev, addrs, nets = https.select6(ROUTES6, IFACES6, "wlan0", lambda n: n == "wlan0")
        self.assertEqual(addrs, ("2401:4900:1c5a:abcd::5", "fe80::5"))  # not the tentative one, not docker's
        self.assertEqual(nets, ("fe80::/10", "2401:4900:1c5a:abcd::/64", "fd12:3456:789a::/64"))
        # No IPv6 on the LAN interface: IPv4 only.
        self.assertEqual(https.select6(ROUTES6, [nic6("wlan0")], "wlan0")[1:], ((), ()))
        # IPv6-only LAN: found from the IPv6 default route, never a container bridge.
        self.assertEqual(https.select6(ROUTES6, IFACES6, None, lambda n: n == "wlan0")[0], "wlan0")
        self.assertEqual(https.select6([{"dst": "default", "dev": "docker0"}], IFACES6, None, lambda n: n == "wlan0")[0], "wlan0")
        self.assertIsNone(https.select6([], [IFACES6[1]], None, lambda n: n == "wlan0")[0])

    def test_dual_stack_config(self):
        lan = https.Lan("192.168.1.100", "192.168.1.0/24", "wlan0", ("2401:4900:1c5a:abcd::5", "fe80::5"),
                        ("fe80::/10", "2401:4900:1c5a:abcd::/64"))
        conf = https.render(TEMPLATE, lan)
        for want in ["listen 192.168.1.100:443 ssl;", "listen [::]:443 ssl ipv6only=on;", "listen [::]:80 ipv6only=on;",
                     "allow 192.168.1.0/24;", "allow fe80::/10;", "allow 2401:4900:1c5a:abcd::/64;", "deny all;",
                     '"2401:4900:1c5a:abcd::5" 1;', '"fe80::5" 1;', '"[2401:4900:1c5a:abcd::5]" 1;',
                     "if ($valkyrie_lan_addr = 0) { return 444; }"]:
            self.assertIn(want, conf)
        self.assertNotIn("listen 0.0.0.0", conf)
        self.assertNotIn("allow all", conf)
        self.assertEqual(https.describe(lan), "192.168.1.100 192.168.1.0/24 2401:4900:1c5a:abcd::5 fe80::5")

    def test_ipv6_only_and_bad_input(self):
        conf = https.render(TEMPLATE, https.Lan(None, None, "eth0", ("fe80::5",), ("fe80::/10",)))
        self.assertIn("listen [::]:443 ssl ipv6only=on;", conf)
        self.assertNotIn("listen 1", conf)
        self.assertEqual(https.probe(https.Lan(None, None, "eth0", ("fe80::5",), ("fe80::/10",))), ("::1", 443))
        for bad in [https.Lan(None, None, "eth0"), https.Lan(None, None, "eth0", ("2001:db8::1",), ("::/0",)),
                    https.Lan(None, None, "eth0", ("not-an-ip",), ("fe80::/10",))]:
            with self.assertRaises(ValueError):
                https.render(TEMPLATE, bad)

    def test_new_prefix_reloads_without_dropping_connections(self):
        a = https.Lan("192.168.1.100", "192.168.1.0/24", "wlan0", ("fe80::5",), ("fe80::/10",))
        b = a._replace(addrs6=("2401:4900:1c5a:abcd::5", "fe80::5"), nets6=("fe80::/10", "2401:4900:1c5a:abcd::/64"))
        with tempfile.TemporaryDirectory() as tmp:
            run = Path(tmp)
            listener = https.Listener(TEMPLATE, run)
            children = []

            def spawn(_):
                child = Mock(pid=200 + len(children))
                child.poll.return_value = None
                (run / "nginx.pid").write_text(str(child.pid))
                children.append(child)
                return child

            with patch.object(https.subprocess, "Popen", side_effect=spawn), \
                    patch.object(https.subprocess, "run"), patch.object(https.socket, "create_connection"):
                listener.reconcile(a)
                listener.reconcile(b)
                self.assertEqual(len(children), 1)  # same process
                children[0].send_signal.assert_called_once_with(https.signal.SIGHUP)
                children[0].terminate.assert_not_called()
                self.assertIn("allow 2401:4900:1c5a:abcd::/64;", (run / "nginx.conf").read_text())
                self.assertIn("2401:4900:1c5a:abcd::5", (run / "active").read_text())
                # A different IPv4 address needs a new listener.
                listener.reconcile(b._replace(ip4="192.168.1.101"))
                self.assertEqual(len(children), 2)
                listener.stop()

    def test_keeps_router_announcements_when_forwarding(self):
        with tempfile.TemporaryDirectory() as tmp:
            conf = Path(tmp) / "wlan0"
            conf.mkdir()
            (conf / "forwarding").write_text("1\n")
            (conf / "accept_ra").write_text("1\n")
            real = https.Path
            with patch.object(https, "Path", side_effect=lambda p: real(tmp) if p == "/proc/sys/net/ipv6/conf" else real(p)):
                https.keep_slaac("wlan0")
            self.assertEqual((conf / "accept_ra").read_text().strip(), "2")
            (conf / "accept_ra").write_text("0\n")  # someone turned it off on purpose: leave it
            with patch.object(https, "Path", side_effect=lambda p: real(tmp) if p == "/proc/sys/net/ipv6/conf" else real(p)):
                https.keep_slaac("wlan0")
            self.assertEqual((conf / "accept_ra").read_text().strip(), "0")


if __name__ == "__main__":
    unittest.main()
