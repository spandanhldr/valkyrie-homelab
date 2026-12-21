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
COMPOSE = """services:
  web:
    image: public.ecr.aws/docker/library/busybox:latest
    command: ["sh", "-c", "mkdir -p /www && echo valkyrie-ci > /www/index.html && httpd -f -p 8080 -h /www"]
    ports:
      - "8099:8080"
    volumes:
      - ./data:/data
    restart: unless-stopped
"""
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


def app_answers():
    for _ in range(60):
        r = sh("wget -qO- -T 5 http://127.0.0.1:8099/")
        if "valkyrie-ci" in r.stdout:
            return True
        time.sleep(5)
    return False


def phase_install(d):
    services()
    pages(d)
    pw = d.password

    # Data disk (the VM's virtio disk, vda): partition table, ext4, mounted at boot.
    status, disks = d.api("GET", "disks")
    disk = next((x for x in disks.get("disks", []) if x.get("name") == DISK), None)
    if not check(disk is not None and not disk.get("protected"), f"data disk {DISK} listed and not protected"):
        log(str(disks)[:1500])
        return
    for op in ({"kind": "table", "device": DISK, "table": "gpt", "confirm": DISK},):
        status, r = d.api("POST", "disks/op", {**op, "password": pw})
        check(status == 200, f"disk op {op['kind']} → {status} {r}")
        d.wait("disks/job", lambda j: not j.get("running"), "disk job")
    status, disks = d.api("GET", "disks")
    disk = next(x for x in disks["disks"] if x["name"] == DISK)
    gap = max(disk.get("free") or [{"start": 1 << 20, "size": disk["size"] - (2 << 20)}], key=lambda g: g["size"])
    mib = 1 << 20
    start = -(-gap["start"] // mib) * mib
    size = (gap["start"] + gap["size"] - start) // mib * mib
    status, r = d.api("POST", "disks/op", {"kind": "create", "device": DISK, "start": start, "size": size,
                                           "fstype": "ext4", "label": "data", "confirm": DISK, "password": pw})
    check(status == 200, f"disk op create → {status} {r}")
    job = d.wait("disks/job", lambda j: not j.get("running"), "create partition")
    check(bool(job and job.get("done")), f"partition created ({job and job.get('error')})")
    status, r = d.api("POST", "disks/op", {"kind": "mount", "device": DISK + "1", "dir": "data", "persist": True, "password": pw})
    check(status == 200, f"disk op mount → {status} {r}")
    job = d.wait("disks/job", lambda j: not j.get("running"), "mount")
    check(bool(job and job.get("done")) and os.path.ismount("/mnt/data"), f"{DISK}1 mounted at /mnt/data and saved for boot")

    # Docker: a Compose project on the data disk, started again after a reboot.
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
                                      "iso": "usb:ci.iso"})
    check(status == 200, f"VM created on the data disk with the ISO from the USB → {status} {r}")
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

    # Everything above saved itself; save once more like the operator would.
    check(sh("lbu commit").returncode == 0, "lbu commit")


def phase_reboot(d):
    services()
    pages(d)
    check(os.path.ismount("/mnt/data"), "data disk mounted again at /mnt/data")
    s = d.wait("compose/projects", lambda j: any(x["name"] == PROJECT and x.get("running") for x in j.get("projects", [])),
               "project restored after reboot", timeout=900, every=10)
    check(s is not None, "Compose project started again after the reboot (images pulled again into RAM)")
    check(app_answers(), "the restored web server answers on port 8099")
    status, vms = d.api("GET", "vms")
    check(any(v.get("name") == "civm" for v in vms.get("vms", [])), "VM civm still listed (its disk survived)")
    status, shares = d.api("GET", "shares")
    check(any(x.get("name") == "cishare" for x in shares.get("shares", [])), "share cishare still there")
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
    status, r = d.api("POST", "vms/civm/delete", {"confirm": "civm"})
    check(status == 200 and not os.path.exists("/mnt/data/valkyrie-vms/civm"), "VM deleted with its folder")
    # With no VM using it, the ISO moves from the USB to the data disk.
    status, r = d.api("POST", "isos/move", {"id": "usb:ci.iso", "to": STORE})
    check(status == 200, f"ISO move started → {status} {r}")
    m = d.wait("vms", lambda j: any(i["id"] == STORE + ":ci.iso" and not i.get("moving") for i in j.get("isos", [])), "ISO move", timeout=300)
    check(m is not None and not os.path.exists("/media/usb/valkyrie-vms/iso/ci.iso"), "ISO moved to the data disk and removed from the USB")


def main():
    phase, password = sys.argv[1], sys.argv[2]
    ip = sh("ip -4 -o addr show scope global | awk '{print $4}' | cut -d/ -f1 | head -n1").stdout.strip()
    with open("/etc/hosts") as f:
        hosts = f.read()
    if HOST not in hosts:
        with open("/etc/hosts", "a") as f:
            f.write(f"{ip} {HOST}\n")
    d = Dashboard(password)
    if not check(d.login(), "dashboard sign-in over HTTPS as admin"):
        sys.exit(1)
    {"install": phase_install, "reboot": phase_reboot}[phase](d)
    log(f"{len(failures)} failure(s)" + (": " + "; ".join(failures) if failures else ""))
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
