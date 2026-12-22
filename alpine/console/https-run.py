"""Keep the dedicated nginx listener on the live LAN IPv4 and subnet.

Only nginx binds LAN sockets. Django and the API keep their private endpoints.
No wildcard listeners and no saved DHCP lease; a disconnected LAN fails closed.
"""
import ipaddress
import json
import re
import signal
import socket
import subprocess
import time
from pathlib import Path

RUN = Path("/run/valkyrie-https")
TEMPLATE = Path("/etc/valkyrie-https/nginx.conf.template")
NGINX = "/usr/sbin/nginx"
POLL = 2


def ip_json(*args):
    return json.loads(subprocess.check_output(
        ["ip", "-j", "-4", *args], timeout=3, stderr=subprocess.DEVNULL))


def physical(name):
    # If there is no default route, only consider real adapters or the VM LAN
    # bridge. Do not expose the console on Docker/VM-only networks.
    return name == "br0" or (Path("/sys/class/net") / name / "device").exists()


def select_lan(routes, interfaces, is_physical=physical):
    candidates = {}
    for iface in interfaces:
        name = iface["ifname"]
        if "UP" not in iface.get("flags", []) or "LOOPBACK" in iface.get("flags", []):
            continue
        for addr in iface.get("addr_info", []):
            if addr.get("family") != "inet" or addr.get("scope") != "global":
                continue
            ip = ipaddress.IPv4Interface(f"{addr['local']}/{addr['prefixlen']}")
            if ip.ip.is_loopback or ip.ip.is_link_local or ip.ip.is_unspecified or ip.ip.is_multicast:
                continue
            # Do not allow all IPv4 addresses even if a bad lease gives /0.
            if ip.network.prefixlen == 0:
                continue
            candidates.setdefault(name, []).append(ip)
    for route in sorted(routes, key=lambda r: r.get("metric", 0)):
        dev = route.get("dev", "")
        addresses = candidates.get(dev, []) if is_physical(dev) else []
        if addresses:
            chosen = next((a for a in addresses if str(a.ip) == route.get("prefsrc")), addresses[0])
            return str(chosen.ip), str(chosen.network)
    for name, addresses in candidates.items():
        if is_physical(name):
            return str(addresses[0].ip), str(addresses[0].network)
    return None


def detect():
    try:
        return select_lan(ip_json("route", "show", "default"), ip_json("addr", "show"))
    except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError):
        return None


def render(template, lan):
    ip, network = lan
    host = ipaddress.IPv4Address(ip)
    subnet = ipaddress.IPv4Network(network)
    if host not in subnet or subnet.prefixlen == 0:
        raise ValueError("Invalid LAN subnet")
    result = template.replace("@IP@", str(host)).replace("@LAN@", str(subnet))
    if re.search(r"@[A-Z]+@", result):
        raise ValueError("Unfilled nginx template")
    return result


class Listener:
    def __init__(self, template, run=RUN):
        self.template, self.run = template, run
        self.child = None
        self.active = None

    def log(self, message):
        print(message, flush=True)

    def stop(self):
        (self.run / "active").unlink(missing_ok=True)
        if self.child is not None:
            if self.child.poll() is None:
                self.child.terminate()
                try:
                    self.child.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    self.child.kill()
                    self.child.wait()
            self.child = None
        self.active = None

    def reconcile(self, lan):
        if lan == self.active and self.child is not None and self.child.poll() is None:
            return
        # Stop the old listener before starting the new one. Even if detecting
        # the network or starting nginx fails, never retain an obsolete ACL.
        self.stop()
        if lan is None:
            return
        conf = self.run / "nginx.conf"
        try:
            conf.write_text(render(self.template, lan))
            cmd = [NGINX, "-c", str(conf)]
            subprocess.run(cmd + ["-t"], check=True, timeout=10)
            (self.run / "nginx.pid").unlink(missing_ok=True)
            self.child = subprocess.Popen(cmd)
            # Wait until the actual socket accepts connections, not just until
            # the supervisor PID exists. The installer checks this marker.
            for _ in range(20):
                if self.child.poll() is not None:
                    raise RuntimeError("nginx exited")
                try:
                    if (self.run / "nginx.pid").read_text().strip() != str(self.child.pid):
                        raise OSError("nginx has not bound its sockets")
                    with socket.create_connection((lan[0], 443), timeout=0.2):
                        pass
                    break
                except OSError:
                    time.sleep(0.2)
            else:
                raise RuntimeError("nginx did not listen on HTTPS")
            self.active = lan
            (self.run / "active").write_text(" ".join(lan) + "\n")
            self.log(f"HTTPS listening at {lan[0]} (allowed subnet {lan[1]})")
        except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as exc:
            self.log(f"HTTPS not ready: {exc}; retrying")
            self.stop()


def main():
    template = TEMPLATE.read_text()
    listener = Listener(template)
    stopping = False

    def shutdown(*_):
        nonlocal stopping
        stopping = True

    signal.signal(signal.SIGTERM, shutdown)
    signal.signal(signal.SIGINT, shutdown)
    last = object()
    try:
        while not stopping:
            lan = detect()
            if lan != last and lan is None:
                listener.log("Waiting for a LAN IPv4 address")
            last = lan
            listener.reconcile(lan)
            if not stopping:
                time.sleep(POLL)
    finally:
        listener.stop()


if __name__ == "__main__":
    main()
