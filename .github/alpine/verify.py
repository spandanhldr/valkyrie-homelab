#!/usr/bin/env python3
"""End-to-end checks run inside the diskless Alpine test VM (see diskless.py).

    python3 verify.py install <password>   after the installer: set up and use every feature
    python3 verify.py reboot  <password>   after a reboot: everything must have come back

Everything goes through the dashboard like a browser: HTTPS on the LAN address, the
sign-in form, the session cookie and per-tab proof, then /__valkyrie/api/v1/... .
"""
import http.cookiejar
import json
import os
import ssl
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

HOST = "valkyrie.local"
BASE = "https://" + HOST
PROJECT = "cihttp"
STORE = "disk:data"
DISK = "vda"  # the test VM's data disk (virtio)
STORE2, DISK2 = "disk:data2", "vdb"  # the second data disk, everything is moved to it
COMPOSE = """services:
  web:
    image: IMAGE
    command: ["sh", "-c", "mkdir -p /www && echo valkyrie-ci > /www/index.html && httpd -f -p 8080 -h /www"]
    ports:
      - "8099:8080"
    volumes:
      - ./data:/data
    restart: unless-stopped
"""
# Public registries sometimes refuse pulls for a while ("Data limit exceeded", rate limits):
# the test image comes from the first one that answers.
IMAGES = ("public.ecr.aws/docker/library/busybox:latest", "mirror.gcr.io/library/busybox:latest",
          "docker.io/library/busybox:latest", "quay.io/prometheus/busybox:latest")


def pick_image():
    for attempt in range(3):
        for image in IMAGES:
            r = sh(f"docker pull -q {image}")
            if r.returncode == 0:
                log(f"test image: {image}")
                return image
            log(f"pull of {image} failed: {(r.stderr or r.stdout).strip()[-160:]}")
        time.sleep(20)
    return IMAGES[0]


failures = []
UPDATED = {"packages": 0}
NOTE = "/etc/valkyrie-ci-updated.json"


def log(msg):
    print("[verify] " + msg, flush=True)


def check(ok, what):
    log(("ok   " if ok else "FAIL ") + what)
    if not ok:
        failures.append(what)
    return ok


def sh(cmd):
    return subprocess.run(cmd, shell=True, capture_output=True, text=True)


class Dashboard:
    def __init__(self, password):
        self.password = password
        ctx = ssl.create_default_context()
        ctx.check_hostname = False
        ctx.verify_mode = ssl.CERT_NONE  # the installer's self-signed certificate
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ctx),
                                                  urllib.request.HTTPCookieProcessor(self.jar))
        self.proof = ""

    def request(self, method, path, body=None, form=None, timeout=60):
        headers = {"Origin": BASE}
        data = None
        if form is not None:
            data = urllib.parse.urlencode(form).encode()
            headers["Content-Type"] = "application/x-www-form-urlencoded"
        elif body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        if self.proof:
            headers["X-Valkyrie-Proof"] = self.proof
        req = urllib.request.Request(BASE + path, data=data, method=method, headers=headers)
        try:
            with self.opener.open(req, timeout=timeout) as r:
                raw = r.read()
                status = r.status
        except urllib.error.HTTPError as e:
            raw, status = e.read(), e.code
        try:
            return status, json.loads(raw or b"{}")
        except ValueError:
            return status, {"text": raw[:200].decode(errors="replace")}

    def put(self, path, data, timeout=120):
        req = urllib.request.Request(BASE + "/__valkyrie/api/v1/" + path, data=data, method="PUT",
                                     headers={"Origin": BASE, "X-Valkyrie-Proof": self.proof,
                                              "Content-Type": "application/octet-stream"})
        try:
            with self.opener.open(req, timeout=timeout) as r:
                return r.status, json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            return e.code, json.loads(e.read() or b"{}")

    def api(self, method, path, body=None, timeout=120):
        return self.request(method, "/__valkyrie/api/v1/" + path, body, timeout=timeout)

    def login(self):
        for _ in range(30):
            try:
                status, d = self.request("POST", "/__valkyrie/login", form={"username": "admin", "password": self.password})
                if status == 200 and d.get("proof"):
                    self.proof = d["proof"]
                    return True
                log(f"sign-in answered {status} {d}")
            except OSError as e:
                log(f"sign-in: {e}")
            time.sleep(5)
        return False

    def wait(self, path, done, what, timeout=600, every=5):
        end = time.time() + timeout
        last = None
        while time.time() < end:
            try:
                status, d = self.api("GET", path)
                last = (status, d)
                if status == 200 and done(d):
                    return d
            except OSError as e:
                last = str(e)
            time.sleep(every)
        log(f"timed out waiting for {what}: {str(last)[:600]}")
        return None


def services():
    for svc in ("valkyrie-agent", "valkyrie-api", "valkyrie-portal", "valkyrie-https", "docker", "libvirtd"):
        r = sh(f"rc-service {svc} status")
        check(r.returncode == 0 and "started" in r.stdout, f"service {svc} started ({r.stdout.strip()[:80]})")


def pages(d):
    for page in ("dashboard", "dashboard/files", "dashboard/vms"):
        status, body = d.request("GET", "/__valkyrie/" + page)
        check(status == 200, f"page /__valkyrie/{page} → {status}")
    for path in ("overview", "metrics", "docker/containers", "vms", "disks", "shares", "compose/storage",
                 "compose/projects", "compose/ports", "terminal/sessions", "updates", "notifications"):
        status, body = d.api("GET", path)
        check(status == 200, f"GET {path} → {status} {'' if status == 200 else str(body)[:200]}")


def https_status(addr, host=HOST):
    """HTTP status of GET / over HTTPS to one address (IPv6 link-local with %dev), or None
    when the server closes the connection without an answer."""
    import socket
    import ssl
    try:
        info = socket.getaddrinfo(addr, 443, type=socket.SOCK_STREAM)[0]
        with socket.socket(info[0], socket.SOCK_STREAM) as raw:
            raw.settimeout(10)
            raw.connect(info[4])
            ctx = ssl.create_default_context()
            ctx.check_hostname, ctx.verify_mode = False, ssl.CERT_NONE
            with ctx.wrap_socket(raw, server_hostname=HOST) as tls:
                tls.sendall(f"GET / HTTP/1.1\r\nHost: {host}\r\nConnection: close\r\n\r\n".encode())
                head = tls.recv(64).decode(errors="replace")
        return int(head.split()[1]) if head.startswith("HTTP/") else None
    except (OSError, ValueError, IndexError):
        return None


def mdns(family, qtype, dev):
    """Ask Avahi for <host>.local over IPv4 or IPv6 multicast (a one-shot query, answered
    to this socket) and return the record types in the answer."""
    import socket
    import struct
    name = b"".join(bytes([len(p)]) + p.encode() for p in HOST.split(".")) + b"\0"
    query = struct.pack("!HHHHHH", 0x1234, 0, 1, 0, 0, 0) + name + struct.pack("!HH", qtype, 1)
    s = socket.socket(family, socket.SOCK_DGRAM)
    s.settimeout(3)
    try:
        if family == socket.AF_INET6:
            idx = socket.if_nametoindex(dev)
            s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_MULTICAST_IF, idx)
            s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_MULTICAST_LOOP, 1)
            dest = ("ff02::fb", 5353, 0, idx)
        else:
            s.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_LOOP, 1)
            dest = ("224.0.0.251", 5353)
        types = set()
        for _ in range(3):
            s.sendto(query, dest)
            try:
                data, _ = s.recvfrom(4096)
            except OSError:
                continue
            an = struct.unpack("!H", data[6:8])[0]
            i = 12
            while data[i]:  # question name
                i += data[i] + 1
            i += 5
            for _ in range(an):
                while data[i] and data[i] < 0xC0:
                    i += data[i] + 1
                i += 2 if data[i] >= 0xC0 else 1
                t, _, _, ln = struct.unpack("!HHIH", data[i:i + 10])
                types.add(t)
                i += 10 + ln
            if types:
                break
        return types
    finally:
        s.close()


def check_ipv6(d):
    """The dashboard, its name and SMB for IPv6 clients (QEMU gives the VM fd00:ca1::/64)."""
    active = open("/run/valkyrie-https/active").read().split()
    v6 = [a for a in active[2:] if not a.startswith("fe80:")]
    ll = [a for a in active[2:] if a.startswith("fe80:")]
    if not check(bool(v6) and bool(ll), f"HTTPS also serves the LAN's IPv6 addresses ({active})"):
        log(sh("ip -6 addr; ip -6 route").stdout)
        return
    dev = sh("ip -j -4 route show default").stdout
    dev = json.loads(dev)[0]["dev"] if dev.strip().startswith("[{") else "eth0"
    check(https_status(v6[0]) == 200, f"dashboard sign-in page over IPv6 at [{v6[0]}]")
    check(https_status(f"{ll[0]}%{dev}") == 200, f"dashboard over IPv6 link-local [{ll[0]}%{dev}]")
    check(https_status(v6[0], host=f"[{v6[0]}]") == 302, "opened by IPv6 address: sent to the name")
    check(https_status("::1") is None, "not answered on an address of another interface (::1)")
    conf = open("/etc/avahi/avahi-daemon.conf").read().splitlines()
    check(all(k in conf for k in ("use-ipv6=yes", "publish-aaaa-on-ipv4=yes", "publish-a-on-ipv6=yes")),
          "Avahi answers IPv4 and IPv6 name queries")
    import socket
    check({1, 28} <= mdns(socket.AF_INET6, 255, dev) | mdns(socket.AF_INET6, 1, dev) | mdns(socket.AF_INET6, 28, dev),
          "asked over IPv6, mDNS gives the IPv4 and IPv6 addresses")
    check(1 in mdns(socket.AF_INET, 1, dev), "asked over IPv4, mDNS gives the IPv4 address")
    smb = open("/etc/samba/smb.conf").read()
    check("fe80::/10" in smb and "fd00:ca1::/64" in smb and "::/0" in smb, "SMB allows the LAN's IPv6 networks, denies other IPv6")
    r = sh(f"smbclient -L //{v6[0]} -U ciuser%ci-share-pass1 2>&1 || true")
    if "not found" not in r.stdout:
        check("cishare" in r.stdout, f"SMB share listed over IPv6 ({r.stdout[-300:]})")


def app_answers():
    for _ in range(60):
        r = sh("wget -qO- -T 5 http://127.0.0.1:8099/")
        if "valkyrie-ci" in r.stdout:
            return True
        time.sleep(5)
    return False


def prepare_disk(d, dev, folder):
    pw = d.password
    status, disks = d.api("GET", "disks")
    disk = next((x for x in disks.get("disks", []) if x.get("name") == dev), None)
    if not check(disk is not None and not disk.get("protected"), f"data disk {dev} listed and not protected"):
        log(str(disks)[:1500])
        return
    status, r = d.api("POST", "disks/op", {"kind": "table", "device": dev, "table": "gpt", "confirm": dev, "password": pw})
    check(status == 200, f"disk op table on {dev} → {status} {r}")
    d.wait("disks/job", lambda j: not j.get("running"), "disk job")
    status, disks = d.api("GET", "disks")
    disk = next(x for x in disks["disks"] if x["name"] == dev)
    gap = max(disk.get("free") or [{"start": 1 << 20, "size": disk["size"] - (2 << 20)}], key=lambda g: g["size"])
    mib = 1 << 20
    start = -(-gap["start"] // mib) * mib
    size = (gap["start"] + gap["size"] - start) // mib * mib
    status, r = d.api("POST", "disks/op", {"kind": "create", "device": dev, "start": start, "size": size,
                                           "fstype": "ext4", "label": folder, "confirm": dev, "password": pw})
    check(status == 200, f"disk op create on {dev} → {status} {r}")
    job = d.wait("disks/job", lambda j: not j.get("running"), "create partition")
    check(bool(job and job.get("done")), f"partition created on {dev} ({job and job.get('error')})")
    status, r = d.api("POST", "disks/op", {"kind": "mount", "device": dev + "1", "dir": folder, "persist": True, "password": pw})
    check(status == 200, f"disk op mount {dev}1 → {status} {r}")
    job = d.wait("disks/job", lambda j: not j.get("running"), "mount")
    check(bool(job and job.get("done")) and os.path.ismount("/mnt/" + folder), f"{dev}1 mounted at /mnt/{folder} and saved for boot")


def migrate(d):
    """Move everything from /mnt/data to /mnt/data2 with the VM running."""
    pw = d.password
    status, r = d.api("POST", "vms/civm/start", {})
    check(status == 200, f"VM started before the disk move → {status} {r}")
    status, p = d.api("GET", "migrate/plan?source=" + STORE + "&target=" + STORE2)
    check(status == 200 and not p.get("problems"), f"migration plan has no problems ({p.get('problems') or p.get('error')})")
    check(any(x["name"] == PROJECT and x["stored"] and x["running"] for x in p.get("projects", [])), "plan: the Compose project moves and restarts")
    check(any(v["name"] == "civm" and v["stored"] and v["running"] for v in p.get("vms", [])), "plan: the running VM moves")
    check("cishare" in p.get("shares", []), "plan: the share moves")
    status, r = d.api("GET", "migrate/plan?source=" + STORE + "&target=" + STORE)
    check(status == 409, f"plan refuses the same disk twice → {status}")
    status, r = d.api("POST", "migrate/start", {"source": STORE, "target": STORE2, "checksum": True, "accept": False, "password": pw})
    check(status == 200, f"migration started → {status} {r}")
    # (a harmless change: the label it already has)
    status, r = d.api("POST", "disks/op", {"kind": "label", "device": DISK2 + "1", "label": "data2", "password": pw})
    check(status == 409, f"disk changes refused while moving → {status} {r}")
    status, r = d.api("POST", "compose/deploy", {"project": "other", "storage": STORE2, "restore": False, "yaml": COMPOSE, "password": pw})
    check(status != 200, f"Docker installs refused while moving → {status} {r}")
    m = d.wait("migrate", lambda j: not j["status"].get("running"), "disk migration", timeout=1200, every=5)
    st = (m or {}).get("status", {})
    if not check(st.get("result") == "ok", f"migration finished ({st.get('result')}: {st.get('error')}; warnings {st.get('warnings')})"):
        log(st.get("output", "")[-4000:])
    check(app_answers(), "the web server answers again, now from /mnt/data2")
    status, projects = d.api("GET", "compose/projects")
    pr = next((x for x in projects.get("projects", []) if x["name"] == PROJECT), {})
    check(pr.get("storage") == STORE2 and pr.get("restore") is True, f"project now on {STORE2}, restore kept ({pr})")
    status, vms = d.api("GET", "vms")
    v = next((x for x in vms.get("vms", []) if x["name"] == "civm"), {})
    check(v.get("storage") == STORE2 and v.get("state") == "running", f"VM civm on {STORE2} and running again ({v.get('storage')}, {v.get('state')})")
    blk = sh("virsh -c qemu:///system domblklist civm").stdout
    check("/mnt/data2/valkyrie-vms/civm/" in blk and "/mnt/data/" not in blk, "libvirt uses the disk image on /mnt/data2")
    status, shares = d.api("GET", "shares")
    s = next((x for x in shares.get("shares", []) if x["name"] == "cishare"), {})
    check(s.get("path") == "/mnt/data2/share", f"share now at /mnt/data2/share ({s.get('path')})")
    r = sh("smbclient -L //127.0.0.1 -U ciuser%ci-share-pass1 2>&1 || true")
    if "not found" not in r.stdout:
        check("cishare" in r.stdout, "Samba lists the moved share")
    import glob
    holds = glob.glob("/mnt/data/valkyrie-old-*")
    check(len(holds) == 1 and os.path.isdir(holds[0] + "/valkyrie-stacks/" + PROJECT) and not os.path.exists("/mnt/data/valkyrie-stacks"),
          f"old data put aside on /mnt/data ({holds})")
    status, r = d.api("POST", "vms/civm/stop", {})
    check(status == 200, f"VM stopped → {status} {r}")


def phase_install(d):
    services()
    pages(d)
    pw = d.password

    # Data disks (the VM's virtio disks): partition table, ext4, mounted at boot.
    prepare_disk(d, DISK, "data")
    prepare_disk(d, DISK2, "data2")

    # Docker: a Compose project on the data disk, started again after a reboot.
    global COMPOSE
    COMPOSE = COMPOSE.replace("IMAGE", pick_image())
    status, r = d.api("POST", "compose/deploy", {"project": PROJECT, "storage": STORE, "restore": True,
                                                 "yaml": COMPOSE, "password": pw})
    check(status == 200, f"compose deploy → {status} {r}")
    s = d.wait("compose/status", lambda j: not j.get("running"), "compose install", timeout=900)
    if not check(bool(s) and s.get("phase") == "Installed", f"compose project installed ({s and s.get('phase')})"):
        log((s or {}).get("output", "")[-3000:])
    check(app_answers(), "the project's web server answers on port 8099")
    status, projects = d.api("GET", "compose/projects")
    p = next((x for x in projects.get("projects", []) if x["name"] == PROJECT), {})
    check(p.get("restore") is True and p.get("storage") == STORE, f"project saved on {STORE} with restore ({p})")

    # File sharing: a share user and a share on the data disk.
    os.makedirs("/mnt/data/share", exist_ok=True)
    status, r = d.api("POST", "shares/users", {"action": "create", "name": "ciuser", "secret": "ci-share-pass1", "password": pw})
    check(status == 200, f"share user created → {status} {r}")
    status, r = d.api("POST", "shares/save", {"share": {"name": "cishare", "path": "/mnt/data/share", "comment": "CI",
                                                         "access": {"ciuser": "rw"}}, "old": "", "password": pw})
    check(status == 200, f"share saved → {status} {r}")
    r = sh("smbclient -L //127.0.0.1 -U ciuser%ci-share-pass1 2>&1 || true")
    if "command not found" not in r.stdout and "not found" not in r.stdout:
        check("cishare" in r.stdout, "Samba lists the share for its user")

    check_ipv6(d)

    # Virtual machines: an ISO on the boot USB (FAT, kept read-only by Alpine), a VM on the
    # data disk that boots with it, started and stopped once.
    usb_mode = lambda: next((l.split()[3].split(",")[0] for l in open("/proc/mounts") if " /media/usb " in l), "")
    before = usb_mode()
    status, r = d.api("POST", "isos/check", {"store": "usb", "name": "ci.iso", "size": 2 << 20})
    check(status == 200, f"boot USB accepts an ISO → {status} {r}")
    status, r = d.put("isos/upload?" + urllib.parse.urlencode({"store": "usb", "name": "ci.iso"}), os.urandom(2 << 20))
    check(status == 200, f"ISO uploaded to the boot USB → {status} {r}")
    check(usb_mode() == before, f"boot USB back to {before} after the upload (now {usb_mode()})")
    check(os.path.isfile("/media/usb/valkyrie-vms/iso/ci.iso"), "ISO stored in /media/usb/valkyrie-vms/iso")
    status, r = d.api("GET", "vms")
    opts = {o["id"]: o for o in r.get("caps", {}).get("store_list", [])}
    check(opts.get("usb", {}).get("iso_only") and not r.get("caps", {}).get("stores", {}).get("usb"), "boot USB offered for ISOs only")
    status, r = d.api("POST", "vms", {"name": "usbvm", "os": "linux", "cpus": 1, "memory": 256, "disk_gb": 1, "storage": "usb"})
    check(status != 200, f"no VM disks on the boot USB → {status} {r}")
    status, r = d.api("POST", "vms", {"name": "civm", "os": "linux", "cpus": 1, "memory": 256, "disk_gb": 1, "storage": STORE,
                                      "iso": "usb:ci.iso", "firmware": "bios",
                                      "options": {"secure_boot": False, "tpm": False, "disk_bus": "sata", "nic_model": "e1000", "video": "vga", "sound": "none", "clock": "utc", "hyperv": False, "autostart": True}})
    check(status == 200, f"VM created on the data disk with the ISO from the USB → {status} {r}")
    status, hw = d.api("GET", "vms/civm/hardware")
    actual = hw.get("hardware", {})
    check(status == 200 and actual.get("firmware") == "bios" and not actual.get("secure_boot") and not actual.get("tpm")
          and actual.get("autostart") is True and actual.get("disks", [{}])[0].get("bus") == "sata" and actual.get("nics", [{}])[0].get("model") == "e1000",
          "unified VM creation preserves independent hardware options")
    status, r = d.api("POST", "vms/civm/start", {})
    check(status == 200, f"VM started (QEMU reads the ISO on the USB) → {status} {r}")
    status, r = d.api("POST", "isos/move", {"id": "usb:ci.iso", "to": STORE})
    check(status != 200, f"an ISO in a VM's drive is not moved → {status} {r}")
    time.sleep(5)
    status, r = d.api("POST", "vms/civm/stop", {})
    check(status == 200, f"VM stopped → {status} {r}")

    # Updates: check with Alpine's real repositories and security database, install the
    # security fixes without rebooting, then save a schedule with a separate reboot window.
    status, r = d.api("POST", "updates/check", {})
    check(status == 200, f"update check started → {status} {r}")
    u = d.wait("updates", lambda j: not j.get("running"), "update check", timeout=600)
    check(bool(u) and u.get("checked") and u.get("secdb_ok"), f"updates checked, security database read ({u and u.get('phase')})")
    if u:
        log(f"{len(u['packages'])} updates, {u['security']} with security fixes; kernel: {[p['name'] for p in u['packages'] if p.get('kernel')]}")
    status, r = d.api("POST", "updates/run", {"mode": "security", "reboot": False, "password": pw})
    check(status == 200, f"security update started → {status} {r}")
    u = d.wait("updates", lambda j: not j.get("running"), "security update", timeout=1500, every=10)
    last = (u or {}).get("history", [{}])[-1] if u and u.get("history") else {}
    if not check(last.get("ok") is True, f"security update finished: {last.get('message')}"):
        log((u or {}).get("output", "")[-3000:])
    UPDATED["packages"] = last.get("packages", 0)
    with open(NOTE, "w") as f:  # /etc: saved by lbu, read again after the reboot
        json.dump({"packages": UPDATED["packages"], "names": (last.get("names") or "").split()}, f)
    sched = {"freq": "weekly", "days": [0, 3], "month_day": 1, "time": "03:30"}
    settings = {"check": True, "auto": True, "auto_mode": "security", "auto_at": sched, "reboot_after": False,
                "reboot_mode": "schedule", "reboot_at": {"freq": "daily", "days": [], "month_day": 1, "time": "04:30"}}
    status, r = d.api("POST", "updates/settings", {"settings": settings, "password": pw})
    check(status == 200, f"update schedule saved → {status} {r}")
    status, n = d.api("GET", "notifications")
    if UPDATED["packages"]:
        check(any("Reboot needed" in x["title"] for x in n.get("items", [])), "notification: reboot needed after the update")

    # Disk migration: everything from /mnt/data to /mnt/data2, checked again after the reboot.
    migrate(d)

    # Everything above saved itself; save once more like the operator would.
    check(sh("lbu commit").returncode == 0, "lbu commit")


def phase_reboot(d):
    services()
    pages(d)
    check(os.path.ismount("/mnt/data") and os.path.ismount("/mnt/data2"), "both data disks mounted again")
    s = d.wait("compose/projects", lambda j: any(x["name"] == PROJECT and x.get("running") for x in j.get("projects", [])),
               "project restored after reboot", timeout=900, every=10)
    check(s is not None, "Compose project started again after the reboot (images pulled again into RAM)")
    check(app_answers(), "the restored web server answers on port 8099")
    vms = d.wait("vms", lambda j: any(x.get("name") == "civm" and x.get("state") == "running" and x.get("autostart") for x in j.get("vms", [])), "VM autostart after reboot", timeout=180)
    v = next((x for x in (vms or {}).get("vms", []) if x.get("name") == "civm"), {})
    check(v.get("storage") == STORE2 and v.get("state") == "running" and v.get("autostart") and not v.get("error"),
          f"VM civm automatically started on {STORE2} after the reboot ({v})")
    status, projects = d.api("GET", "compose/projects")
    pr = next((x for x in projects.get("projects", []) if x["name"] == PROJECT), {})
    check(pr.get("storage") == STORE2, f"Compose project restored from {STORE2} ({pr})")
    status, shares = d.api("GET", "shares")
    check(any(x.get("name") == "cishare" and x.get("path") == "/mnt/data2/share" for x in shares.get("shares", [])), "share cishare still there, on /mnt/data2")
    check_ipv6(d)
    check("ciuser" in (sh("getent group valshare").stdout or ""), "share user ciuser still exists")
    status, u = d.api("GET", "updates")
    st = u.get("settings", {})
    check(st.get("auto") is True and st.get("reboot_after") is False and st.get("reboot_at", {}).get("time") == "04:30",
          f"update schedule kept after the reboot ({st})")
    check(bool(u.get("history")), "update history kept after the reboot")
    check(not u.get("reboot_pending"), "the reboot cleared 'reboot needed'")
    try:
        note = json.load(open(NOTE))
    except (OSError, ValueError):
        note = {"packages": 0, "names": []}
    updated = note.get("packages", 0)
    if updated:
        status, n = d.api("GET", "notifications")
        check(any("Restarted with the new updates" in x["title"] for x in n.get("items", [])), "notification: restarted with the new updates")
    # The packages updated before the reboot were installed again from the USB cache.
    d.api("POST", "updates/check", {})
    u = d.wait("updates", lambda j: not j.get("running"), "update check after the reboot", timeout=600)
    again = sorted(set(note.get("names", [])) & {p["name"] for p in (u or {}).get("packages", [])})
    check(bool(u) and not again, f"updated packages kept after the reboot (USB package cache){': not kept ' + str(again) if again else ''}")
    status, isos = d.api("GET", "vms")
    check(any(i["id"] == "usb:ci.iso" for i in isos.get("isos", [])), "ISO on the boot USB still listed after the reboot")
    status, r = d.api("POST", "vms/civm/stop", {})
    check(status == 200, f"autostarted VM stopped before cleanup → {status} {r}")
    status, r = d.api("POST", "vms/civm/delete", {"confirm": "civm"})
    check(status == 200 and not os.path.exists("/mnt/data2/valkyrie-vms/civm"), "VM deleted with its folder")
    # The old copy of the moved disk, deleted from the Disks page.
    status, m = d.api("GET", "migrate")
    rec = next((r for r in m.get("history", []) if r.get("result") == "ok" and not r.get("deleted")), None)
    check(rec is not None and os.path.isdir(rec["holding"]), f"migration kept in the history after the reboot ({rec})")
    if rec:
        status, r = d.api("POST", "migrate/delete-old", {"id": rec["id"], "password": d.password})
        check(status == 200, f"delete old copy → {status} {r}")
        d.wait("migrate", lambda j: not j["status"].get("running"), "deleting the old copy", timeout=300)
        check(not os.path.exists(rec["holding"]), "old copy deleted")
    # With no VM using it, the ISO moves from the USB to the data disk.
    status, r = d.api("POST", "isos/move", {"id": "usb:ci.iso", "to": STORE})
    check(status == 200, f"ISO move started → {status} {r}")
    m = d.wait("vms", lambda j: any(i["id"] == STORE + ":ci.iso" and not i.get("moving") for i in j.get("isos", [])), "ISO move", timeout=300)
    check(m is not None and not os.path.exists("/media/usb/valkyrie-vms/iso/ci.iso"), "ISO moved to the data disk and removed from the USB")

    watchdog_smb(d)


def project_running():
    out = sh(f"docker ps --filter label=com.docker.compose.project={PROJECT} --format '{{{{.Names}}}}'").stdout
    return bool(out.strip())


def watchdog_smb(d):
    """A Watchdog monitor guarding the Compose project with an SMB share (this server's own
    Samba share): mounted, the project stopped when the share goes away and started again
    when it is back, manual starts refused meanwhile, then paused, unmounted and deleted.
    Also: trying checks without saving, a custom command run as the administrator account
    (never root), and the history API."""
    pw = d.password
    with open("/mnt/data2/share/ci-watchdog.txt", "w") as f:
        f.write("valkyrie-watchdog")
    mon = {"id": "cismb", "name": "CI share", "enabled": True, "interval": 10, "timeout": 8, "fail_after": 1, "recover_after": 1,
           # The workflow: on failure a notification and the guard; on success a command
           # (as the administrator account) and a notification.
           "flow": {"nodes": [{"id": "trigger", "type": "trigger", "x": 80, "y": 200},
                              {"id": "bell", "type": "notify", "x": 420, "y": 300, "level": "auto"},
                              {"id": "guard", "type": "guard", "x": 420, "y": 420, "targets": [{"kind": "project", "name": PROJECT, "storage": STORE2}]},
                              {"id": "cmd", "type": "command", "x": 420, "y": 60, "timeout": 20,
                               "command": "echo \"$(id -u) $WATCHDOG_NAME $WATCHDOG_STATE\" > /tmp/ci-watchdog-up.txt; echo written"},
                              {"id": "ok", "type": "notify", "x": 740, "y": 60, "level": "auto"}],
                    "edges": [{"from": "trigger", "port": "down", "to": "bell"}, {"from": "trigger", "port": "down", "to": "guard"},
                              {"from": "trigger", "port": "up", "to": "cmd"}, {"from": "cmd", "port": "next", "to": "ok"}]},
           "check": {"kind": "smb", "host": "127.0.0.1", "share": "cishare", "username": "ciuser", "domain": "",
                     "secret": "ci-share-pass1", "read_only": True, "uid": 1000, "gid": 1000, "mount": True}}
    status, r = d.api("POST", "watchdog/save", {"monitor": dict(mon, id="../x"), "old": "", "password": pw})
    check(status != 200, f"watchdog refuses a bad monitor ID → {status}")
    status, r = d.api("POST", "watchdog/test", {"monitor": mon, "password": pw})
    check(status == 200 and r.get("ok") and not os.path.ismount("/mnt/valkyrie-network/cismb"), f"trying the SMB check lists the share without mounting → {r}")
    status, r = d.api("POST", "watchdog/test", {"monitor": dict(mon, check=dict(mon["check"], secret="wrong-pass")), "password": pw})
    check(status == 200 and not r.get("ok"), f"a wrong share password fails the test → {r}")
    cmd = {"id": "cicmd", "name": "CI command", "check": {"kind": "command", "command": "id -un; id -u"}}
    status, r = d.api("POST", "watchdog/test", {"monitor": cmd, "password": pw})
    check(status == 200 and r.get("ok") and r.get("detail") not in ("0", "") , f"custom commands run as the administrator, not root → {r}")
    status, r = d.api("POST", "watchdog/test", {"monitor": dict(cmd, check={"kind": "disk_space", "path": "/media/usb", "free_pct": 1}), "password": pw})
    check(status == 200 and r.get("ok") and "free" in r.get("detail", ""), f"free space check of the boot USB → {r}")
    status, r = d.api("POST", "watchdog/test", {"monitor": dict(cmd, check={"kind": "ping", "host": "127.0.0.1", "count": 3, "max_loss": 0}), "password": pw})
    check(status == 200 and r.get("ok") and "3 of 3" in r.get("detail", ""), f"BusyBox ping with several packets → {r}")
    status, r = d.api("POST", "watchdog/save", {"monitor": mon, "old": "", "password": pw})
    if not check(status == 200, f"SMB watchdog saved for {PROJECT} → {status} {r}"):
        return
    mon_of = lambda j: next((x for x in j.get("monitors", []) if x["id"] == "cismb"), {})
    w = d.wait("watchdog", lambda j: mon_of(j).get("state") == "up" and mon_of(j).get("mounted"), "watchdog up", timeout=180)
    if not check(w is not None, "SMB dependency up and mounted"):
        return
    check("ci-share-pass1" not in json.dumps(w) and mon_of(w).get("has_secret"), "the SMB password is never returned")
    path = "/mnt/valkyrie-network/cismb"
    mounted = [l.split() for l in open("/proc/mounts") if l.split()[1:2] == [path]]
    check(bool(mounted) and mounted[0][2] == "cifs", f"CIFS mount at {path}")
    try:
        content = open(path + "/ci-watchdog.txt").read()
    except OSError as e:
        content = str(e)
    check(content == "valkyrie-watchdog", f"the share's files are readable through the mount ({content})")
    check(app_answers(), "the guarded project runs while the share is available")
    policies = sh(f"docker ps -aq --filter label=com.docker.compose.project={PROJECT} | xargs -r docker inspect -f '{{{{.HostConfig.RestartPolicy.Name}}}}'").stdout.split()
    check(bool(policies) and set(policies) == {"no"}, f"Docker's own restart policy turned off ({policies})")

    # The share goes away: the project is stopped and cannot be started by hand.
    sh("rc-service samba stop")
    w = d.wait("watchdog", lambda j: mon_of(j).get("state") == "down" and not project_running(), "project stopped", timeout=180)
    check(w is not None, "share gone: monitor down and project stopped")
    status, r = d.api("POST", "compose/projects/action", {"project": PROJECT, "storage": STORE2, "action": "start", "password": pw})
    check(status != 200 and not project_running(), f"manual start refused while the share is gone → {status} {r}")
    status, n = d.api("GET", "notifications")
    check(any(x.get("title", "").startswith("CI share is DOWN") for x in n.get("items", [])), "notification: CI share is DOWN")

    # Back again: started by the Watchdog.
    sh("rc-service samba start")
    w = d.wait("watchdog", lambda j: mon_of(j).get("state") == "up" and project_running(), "project started", timeout=240)
    check(w is not None and app_answers(), "share back: project started again by the Watchdog")
    status, h = d.api("GET", "watchdog/history?id=cismb&range=24h")
    check(status == 200 and sum(p["n"] for p in h.get("points", [])) >= 3 and any(e["type"] == "down" for e in h.get("events", [])),
          f"history records the checks and the outage → {status}")
    # The success branch ran: its command as the administrator (not root), then the bell.
    runs = h.get("runs", []) if status == 200 else []
    up_run = next((r for r in runs if r["branch"] == "up"), None)
    for _ in range(30):
        if up_run and up_run.get("status") != "running":
            break
        time.sleep(1)
        status, h = d.api("GET", "watchdog/history?id=cismb&range=24h")
        up_run = next((r for r in h.get("runs", []) if r["branch"] == "up"), None)
    try:
        written = open("/tmp/ci-watchdog-up.txt").read().strip().split(" ", 1)
    except OSError as e:
        written = [str(e)]
    check(up_run is not None and up_run.get("status") == "done" and [s["node"] for s in up_run.get("steps", [])] == ["cmd", "ok"],
          f"success branch ran command then notification → {up_run}")
    check(len(written) == 2 and written[0].isdigit() and written[0] != "0" and written[1] == "CI share up",
          f"workflow command ran as the administrator with the monitor's values ({written})")
    down_run = next((r for r in h.get("runs", []) if r["branch"] == "down"), None)
    check(down_run is not None and {s["node"] for s in down_run.get("steps", [])} >= {"bell", "guard"}, f"failure branch ran → {down_run}")
    status, n = d.api("GET", "notifications")
    check(any(x.get("title", "").startswith("CI share is UP") for x in n.get("items", [])), "notification: CI share is UP")

    # Pause (stops the project), unmount (never while the monitor runs), delete.
    status, r = d.api("POST", "watchdog/unmount", {"id": "cismb", "password": pw})
    check(status != 200, f"unmount refused while the monitor is active → {status}")
    paused = dict(mon, enabled=False, check=dict(mon["check"], secret=""))
    status, r = d.api("POST", "watchdog/save", {"monitor": paused, "old": "cismb", "password": pw})
    check(status == 200, f"monitor paused (password kept) → {status} {r}")
    w = d.wait("watchdog", lambda j: mon_of(j).get("state") == "paused" and not project_running(), "paused", timeout=120)
    check(w is not None and mon_of(w).get("has_secret"), "paused: project stopped, password kept")
    status, r = d.api("POST", "watchdog/delete", {"id": "cismb", "password": pw})
    check(status != 200, f"delete refused while the share is still mounted → {status}")
    status, r = d.api("POST", "watchdog/unmount", {"id": "cismb", "password": pw})
    check(status == 200 and not any(l.split()[1:2] == [path] for l in open("/proc/mounts")), f"unmounted → {status} {r}")
    status, r = d.api("POST", "watchdog/delete", {"id": "cismb", "password": pw})
    check(status == 200, f"monitor deleted → {status} {r}")


def main():
    phase, password = sys.argv[1], sys.argv[2]
    ip = sh("ip -4 -o addr show scope global | awk '{print $4}' | cut -d/ -f1 | head -n1").stdout.strip()
    with open("/etc/hosts") as f:
        hosts = f.read()
    if HOST not in hosts:
        with open("/etc/hosts", "a") as f:
            f.write(f"{ip} {HOST}\n")
    # The live listener is generated from the DHCP lease on both boots; the
    # old fixed-IP answers and persisted nginx config must not survive.
    from pathlib import Path
    active = Path("/run/valkyrie-https/active")
    for _ in range(30):
        if active.exists() and active.read_text().split()[:1] == [ip]:
            break
        time.sleep(1)
    check(active.exists() and active.read_text().split()[:1] == [ip],
          "HTTPS follows current LAN IP")
    check("VALKYRIE_IP=" not in Path("/etc/valkyrie/valkyrie.conf").read_text()
          and not Path("/etc/valkyrie-install/ip").exists()
          and not Path("/etc/valkyrie-https/nginx.conf").exists(),
          "no persisted DHCP address")
    # Network reliability (both boots: kept by the apk cache and lbu).
    wget_version = sh("wget --version 2>&1 | head -n 1").stdout
    check("GNU Wget" in wget_version, f"GNU wget installed: tries IPv4 when IPv6 fails ({wget_version.strip()})")
    awake = Path("/etc/local.d/valkyrie-wifi-awake.start")
    check(awake.exists() and os.access(awake, os.X_OK) and sh(f"sh {awake}").returncode == 0
          and "local" in sh("rc-update show default").stdout, "Wi-Fi power saving is turned off at every boot (local.d)")
    d = Dashboard(password)
    if not check(d.login(), "dashboard sign-in over HTTPS as admin"):
        sys.exit(1)
    {"install": phase_install, "reboot": phase_reboot}[phase](d)
    log(f"{len(failures)} failure(s)" + (": " + "; ".join(failures) if failures else ""))
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
