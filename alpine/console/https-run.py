"""Keep the dedicated nginx listener on the live LAN addresses: IPv4 and IPv6.

Only nginx binds LAN sockets. Django and the API keep their private endpoints.
IPv4 listens on the LAN address only. IPv6 listens on [::] (link-local addresses cannot
be bound one by one), and nginx answers only requests sent to one of the LAN interface's
own addresses from the LAN's networks. No saved DHCP lease; a disconnected LAN fails closed.
"""
import ipaddress
import json
import re
import signal
import socket
import subprocess
import time
from collections import namedtuple
from pathlib import Path

RUN = Path("/run/valkyrie-https")
TEMPLATE = Path("/etc/valkyrie-https/nginx.conf.template")
NGINX = "/usr/sbin/nginx"
POLL = 2

# ip4/net4: the IPv4 LAN address and subnet (None on an IPv6-only LAN). addrs6: the LAN
# interface's own IPv6 addresses. nets6: the IPv6 networks on it (fe80::/10 first).
Lan = namedtuple("Lan", "ip4 net4 dev addrs6 nets6", defaults=(None, (), ()))


def ip_json(*args):
    return json.loads(subprocess.check_output(
        ["ip", "-j", "-4", *args], timeout=3, stderr=subprocess.DEVNULL))


def physical(name):
    # If there is no default route, only consider real adapters or the VM LAN
    # bridge. Do not expose the console on Docker/VM-only networks.
    return name == "br0" or (Path("/sys/class/net") / name / "device").exists()


def select_lan(routes, interfaces, is_physical=physical, with_dev=False):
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
            found = str(chosen.ip), str(chosen.network)
            return (*found, dev) if with_dev else found
    for name, addresses in candidates.items():
        if is_physical(name):
            found = str(addresses[0].ip), str(addresses[0].network)
            return (*found, name) if with_dev else found
    return None


def usable6(addr):
    if addr.get("family") != "inet6" or addr.get("scope") not in ("global", "link"):
        return None
    if addr.get("tentative") or addr.get("dadfailed"):
        return None
    try:
        ip = ipaddress.IPv6Address(addr["local"])
    except (KeyError, ValueError):
        return None
    if ip.is_loopback or ip.is_multicast or ip.is_unspecified or ip.ipv4_mapped:
        return None
    return ip


def select6(routes, interfaces, dev, is_physical=physical):
    """The LAN interface's IPv6 addresses and on-link networks. Without an IPv4 LAN (dev
    None), the interface of the lowest-metric IPv6 default route on a real adapter."""
    up = {i["ifname"]: i for i in interfaces
          if "UP" in i.get("flags", []) and "LOOPBACK" not in i.get("flags", [])}
    if dev is None:
        has_global = lambda name: any(usable6(a) and a.get("scope") == "global"
                                      for a in up.get(name, {}).get("addr_info", []))
        for r in sorted(routes, key=lambda r: r.get("metric", 0)):
            if r.get("dst") == "default" and has_global(r.get("dev", "")) and is_physical(r["dev"]):
                dev = r["dev"]
                break
        else:
            dev = next((n for n in sorted(up) if has_global(n) and is_physical(n)), None)
        if dev is None:
            return None, (), ()
    addrs = sorted({str(ip) for a in up.get(dev, {}).get("addr_info", []) if (ip := usable6(a))})
    if not addrs:
        return dev, (), ()
    nets = ["fe80::/10"]
    for r in routes:
        dst = r.get("dst", "")
        if r.get("dev") != dev or r.get("gateway") or dst in ("", "default"):
            continue
        try:
            net = ipaddress.IPv6Network(dst if "/" in dst else dst + "/128", strict=False)
        except ValueError:
            continue
        if net.prefixlen < 16 or net.is_multicast or net.is_link_local:
            continue  # never a whole address range
        if str(net) not in nets:
            nets.append(str(net))
    return dev, tuple(addrs), tuple(nets)


def ip6_json(*args):
    try:
        return json.loads(subprocess.check_output(
            ["ip", "-j", "-6", *args], timeout=3, stderr=subprocess.DEVNULL))
    except (OSError, subprocess.SubprocessError, ValueError):
        return []  # IPv6 disabled in the kernel: IPv4 only


def detect():
    try:
        v4 = select_lan(ip_json("route", "show", "default"), ip_json("addr", "show"), with_dev=True)
        dev, addrs6, nets6 = select6(ip6_json("route", "show"), ip6_json("addr", "show"), v4[2] if v4 else None)
    except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError):
        return None
    if v4:
        return Lan(v4[0], v4[1], v4[2], addrs6, nets6)
    if addrs6:
        return Lan(None, None, dev, addrs6, nets6)
    return None


def keep_slaac(dev):
    """A router's announcements give the server its IPv6 addresses. Linux ignores them on a
    forwarding interface unless accept_ra is 2."""
    conf = Path("/proc/sys/net/ipv6/conf") / dev
    try:
        if (conf / "forwarding").read_text().strip() == "1" and (conf / "accept_ra").read_text().strip() == "1":
            (conf / "accept_ra").write_text("2\n")
    except OSError:
        pass


def as_lan(lan):
    return lan if isinstance(lan, Lan) else Lan(lan[0], lan[1], None)


def render(template, lan):
    lan = as_lan(lan)
    listen80, listen443, allow, locals_, iphosts = [], [], [], [], []
    if lan.ip4 is not None:
        host = ipaddress.IPv4Address(lan.ip4)
        subnet = ipaddress.IPv4Network(lan.net4)
        if host not in subnet or subnet.prefixlen == 0:
            raise ValueError("Invalid LAN subnet")
        listen80.append(f"listen {host}:80;")
        listen443.append(f"listen {host}:443 ssl;")
        allow.append(f"allow {subnet};")
        locals_.append(f'"{host}" 1;')
        iphosts.append(f'"{host}" 1;')
    if lan.addrs6:
        for a in lan.addrs6:
            ip = ipaddress.IPv6Address(a)
            locals_.append(f'"{ip}" 1;')
            iphosts += [f'"{ip}" 1;', f'"[{ip}]" 1;']
        for n in lan.nets6:
            net = ipaddress.IPv6Network(n)
            if net.prefixlen < 10:
                raise ValueError("Invalid IPv6 network")
            allow.append(f"allow {net};")
        listen80.append("listen [::]:80 ipv6only=on;")
        listen443.append("listen [::]:443 ssl ipv6only=on;")
    if not listen443:
        raise ValueError("No LAN address")
    pad = lambda lines, n: "\n".join(" " * n + x for x in lines)
    result = (template.replace("@LISTEN80@", pad(listen80, 8)).replace("@LISTEN443@", pad(listen443, 8))
              .replace("@ALLOW@", pad(allow, 8)).replace("@LOCALS@", pad(locals_, 8))
              .replace("@IPHOSTS@", pad(iphosts, 8)))
    if re.search(r"@[A-Z0-9]+@", result):
        raise ValueError("Unfilled nginx template")
    return result


def describe(lan):
    lan = as_lan(lan)
    return " ".join([lan.ip4 or "-", lan.net4 or "-", *lan.addrs6])


def probe(lan):
    """Where to check that nginx accepts connections."""
    lan = as_lan(lan)
    if lan.ip4:
        return lan.ip4, 443
    return "::1", 443  # [::] also accepts on loopback (nginx then closes the request)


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

    def running(self):
        return self.child is not None and self.child.poll() is None

    def reconcile(self, lan):
        if lan == self.active and self.running():
            return
        # Same IPv4 listener, only the IPv6 addresses or networks changed (a new router
        # prefix): reload nginx gracefully instead of dropping open connections.
        if lan is not None and self.active is not None and self.running() and \
                as_lan(lan).ip4 == as_lan(self.active).ip4 and bool(as_lan(lan).addrs6) == bool(as_lan(self.active).addrs6):
            conf = self.run / "nginx.conf"
            try:
                text = render(self.template, lan)
                tmp = self.run / "nginx.conf.new"
                tmp.write_text(text)
                subprocess.run([NGINX, "-c", str(tmp), "-t"], check=True, timeout=10,
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                tmp.replace(conf)
                self.child.send_signal(signal.SIGHUP)
                self.active = lan
                (self.run / "active").write_text(describe(lan) + "\n")
                self.log(f"HTTPS addresses updated: {describe(lan)}")
                return
            except (OSError, ValueError, subprocess.SubprocessError) as exc:
                self.log(f"HTTPS reload failed: {exc}; restarting")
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
                    with socket.create_connection(probe(lan), timeout=0.2):
                        pass
                    break
                except OSError:
                    time.sleep(0.2)
            else:
                raise RuntimeError("nginx did not listen on HTTPS")
            self.active = lan
            (self.run / "active").write_text(describe(lan) + "\n")
            self.log(f"HTTPS listening at {describe(lan)}")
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
            if lan is not None and lan.dev:
                keep_slaac(lan.dev)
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
