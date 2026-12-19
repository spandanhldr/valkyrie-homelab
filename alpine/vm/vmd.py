"""Valkyrie VM manager: QEMU/KVM virtual machines on port 9446.

Trusted root service, installed only by alpine/install.sh (component "vm"), never by
homepage CI/CD. Every change needs the Alpine administrator password (PAM, via the
Compose installer's auth.py), which unlocks a 30-minute in-memory token.

QEMU itself runs as the unprivileged "valvm" user inside a seccomp sandbox. Its control
(QMP) and console (VNC) sockets live in root-only directories; the browser console is a
websocket relayed by this service after a single-use ticket check. No TCP port is
opened for consoles. A read-only summary is written to /run/valkyrie-vms/status.json
for the unprivileged dashboard.
"""
import base64
import hashlib
import hmac
import ipaddress
import json
import os
import pwd
import re
import secrets
import select
import shutil
import signal
import socket
import ssl
import struct
import subprocess
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parent
INSTALLER = Path('/etc/valkyrie-install')        # certificate, LAN IP and PAM helper
RUN = Path('/run/valkyrie-vms')
SOCKETS = RUN / 'sock'
STATUS = RUN / 'status.json'
# RAM VMs and ISOs live on their own RAM disk. /run itself is a small tmpfs (about 10 % of
# memory on Alpine), far too small for installer ISOs. The cap keeps half of the memory for
# the host, which also runs from RAM; a tmpfs only uses memory for what is stored in it.
STORES = {'ssd': Path('/mnt/ssd'), 'ram': RUN / 'ramstore'}
LEGACY_RAM = RUN / 'ram'
RAM_STORE_SHARE = 0.5
NOVNC = Path('/usr/share/novnc')
QEMU = shutil.which('qemu-system-x86_64') or '/usr/bin/qemu-system-x86_64'
QEMU_IMG = shutil.which('qemu-img') or '/usr/bin/qemu-img'
IP_CMD = '/sbin/ip' if Path('/sbin/ip').exists() else (shutil.which('ip') or 'ip')
VM_USER = 'valvm'
HOSTNAME = 'valkyrie.local'
PORT = 9446
BRIDGE = 'br0'
RESERVED_PORTS = {22, 80, 443, 5353, 9443, 9444, 9445, 9446}
NAME = re.compile(r'[a-z0-9][a-z0-9-]{0,30}')
ISO_NAME = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,99}\.iso')
OVMF = [('/usr/share/OVMF/OVMF_CODE.fd', '/usr/share/OVMF/OVMF_VARS.fd'),
        ('/usr/share/OVMF/OVMF_CODE_4M.fd', '/usr/share/OVMF/OVMF_VARS_4M.fd'),
        ('/usr/share/ovmf/x64/OVMF_CODE.fd', '/usr/share/ovmf/x64/OVMF_VARS.fd'),
        ('/usr/share/OVMF/OVMF.fd', None), ('/usr/share/ovmf/OVMF.fd', None)]
# Secure Boot firmware with Microsoft's keys enrolled (needed by Windows 11).
OVMF_SECBOOT = [('/usr/share/OVMF/OVMF_CODE.secboot.fd', '/usr/share/OVMF/OVMF_VARS.ms.fd'),
                ('/usr/share/OVMF/OVMF_CODE_4M.secboot.fd', '/usr/share/OVMF/OVMF_VARS_4M.ms.fd'),
                ('/usr/share/OVMF/OVMF_CODE.secboot.fd', '/usr/share/OVMF/OVMF_VARS.secboot.fd'),
                ('/usr/share/edk2/ovmf/OVMF_CODE.secboot.fd', '/usr/share/edk2/ovmf/OVMF_VARS.secboot.fd')]
SWTPM = shutil.which('swtpm') or '/usr/bin/swtpm'
HYPERV = ('hv_relaxed,hv_vapic,hv_spinlocks=0x1fff,hv_time,hv_vpindex,hv_synic,hv_stimer,'
          'hv_frequencies,hv_reset,hv_runtime,hv_tlbflush,hv_ipi')

LOCK = threading.RLock()
PROCS = {}        # name -> dict(proc, started, sockdir, net cleanup, cpu sample)
ERRORS = {}       # name -> last start/stop error, shown in the UI
TOKENS = {}       # token -> expiry
TICKETS = {}      # console ticket -> (vm name, expiry)
AUTH_LOCK = threading.Lock()
FAILURES = []
SHUTTING_DOWN = threading.Event()


def log(*args):
    print(time.strftime('%Y-%m-%d %H:%M:%S'), *args, file=sys.stderr, flush=True)


# ---------------------------------------------------------------- helpers ---
def trusted(path):
    st = path.lstat()
    if path.is_symlink() or st.st_uid != 0 or st.st_mode & 0o022:
        raise ValueError('Expected root ownership and no group or public writes on ' + str(path))


def mounted(path):
    return any(line.split()[1] == str(path) for line in Path('/proc/mounts').read_text().splitlines())


def human(n):
    for unit in ('B', 'KiB', 'MiB', 'GiB', 'TiB'):
        if n < 1024 or unit == 'TiB':
            return f'{n:.1f} {unit}' if unit not in ('B', 'KiB') else f'{int(n)} {unit}'
        n /= 1024


def ram_store_size():
    return max(2**30, int(meminfo().get('MemTotal', 0) * RAM_STORE_SHARE)) // 2**20 * 2**20


def mount_ram_store():
    """Mount the RAM disk for RAM VMs/ISOs and move over files from the old /run location."""
    target = STORES['ram']
    target.mkdir(mode=0o700, parents=True, exist_ok=True)
    if not mounted(target):
        run('mount', '-t', 'tmpfs', '-o', f'size={ram_store_size() // 2**20}m,mode=0700,nosuid,nodev,noexec',
            'valkyrie-vm-ram', str(target))
    os.chmod(target, 0o700)
    if LEGACY_RAM.is_dir() and not LEGACY_RAM.is_symlink():
        for item in list(LEGACY_RAM.iterdir()):
            if not (target / item.name).exists():
                shutil.move(str(item), str(target / item.name))
        try:
            LEGACY_RAM.rmdir()
        except OSError:
            log('Leftovers kept in', LEGACY_RAM)


def store_root(kind):
    """Folder for VMs on the chosen storage, validated like the Compose installer."""
    if kind == 'ram':
        base = STORES['ram']
        if not mounted(base):
            raise ValueError('RAM storage is not mounted. Restart the service: doas rc-service valkyrie-vm restart')
        trusted(base)
        return base
    if kind != 'ssd':
        raise ValueError('Unknown storage')
    mount = STORES['ssd']
    for line in Path('/proc/mounts').read_text().splitlines():
        dev, target, fs, options, *_ = line.split()
        if target == str(mount) and dev.startswith('/dev/') and fs in ('ext4', 'xfs', 'btrfs') \
                and 'rw' in options.split(','):
            trusted(mount)
            base = mount / 'valkyrie-vms'
            if base.exists():
                trusted(base)
            return base
    raise ValueError('No writable Linux filesystem mounted at /mnt/ssd')


def stores_available():
    result = {}
    for kind in STORES:
        try:
            store_root(kind)
            result[kind] = True
        except (OSError, ValueError):
            result[kind] = False
    return result


def free_bytes(path):
    while not path.exists():
        path = path.parent
    st = os.statvfs(path)
    return st.f_bavail * st.f_frsize


def meminfo():
    info = {}
    for line in Path('/proc/meminfo').read_text().splitlines():
        key, value = line.split(':', 1)
        info[key] = int(value.split()[0]) * 1024
    return info


def lan_ip():
    return (INSTALLER / 'ip').read_text().strip()


def run(*cmd, check=True, timeout=30):
    result = subprocess.run(list(cmd), stdin=subprocess.DEVNULL, capture_output=True, text=True,
                            timeout=timeout, env={'PATH': '/usr/sbin:/usr/bin:/sbin:/bin'})
    if check and result.returncode:
        raise ValueError(f"{Path(cmd[0]).name} failed: {(result.stderr or result.stdout).strip()[-300:]}")
    return result


def sysctl(key, value):
    Path('/proc/sys/' + key.replace('.', '/')).write_text(str(value))


def uplink():
    """(interface, host IPv4 interface, gateway) of the default route."""
    out = run(IP_CMD, '-4', 'route', 'show', 'default').stdout.split()
    if 'dev' not in out:
        raise ValueError('No default route')
    dev = out[out.index('dev') + 1]
    gw = out[out.index('via') + 1] if 'via' in out else None
    addrs = run(IP_CMD, '-4', '-o', 'addr', 'show', 'dev', dev).stdout.split()
    iface = ipaddress.ip_interface(addrs[addrs.index('inet') + 1])
    return dev, iface, gw


def capabilities():
    kvm = os.access('/dev/kvm', os.R_OK | os.W_OK)
    cpu = Path('/proc/cpuinfo').read_text()
    flags = set()
    for line in cpu.splitlines():
        if line.startswith('flags'):
            flags = set(line.split(':', 1)[1].split())
            break
    iommu = any(Path('/sys/class/iommu').glob('*')) if Path('/sys/class/iommu').exists() else False
    try:
        dev, iface, gw = uplink()
        wireless = Path(f'/sys/class/net/{dev}/wireless').exists()
        net = {'uplink': dev, 'wireless': wireless, 'subnet': str(iface.network), 'host_ip': str(iface.ip), 'gateway': gw}
    except (ValueError, OSError, IndexError):
        net = {'uplink': None, 'wireless': False, 'subnet': None, 'host_ip': None, 'gateway': None}
    mem = meminfo()
    return {'kvm': kvm, 'cpu_virt': bool(flags & {'vmx', 'svm'}), 'iommu': iommu,
            'cpus': os.cpu_count() or 1, 'memory': mem.get('MemTotal', 0), 'mem_available': mem.get('MemAvailable', 0),
            'stores': stores_available(), 'bridge': Path(f'/sys/class/net/{BRIDGE}/bridge').exists(),
            'uefi': bool(ovmf_files()[0]), 'console': (NOVNC / 'core' / 'rfb.js').is_file(),
            'secure_boot': bool(secboot_files()[0]), 'tpm': Path(SWTPM).exists(),
            'qemu': Path(QEMU).exists(), 'net': net}


def secboot_files():
    for code, vars_ in OVMF_SECBOOT:
        if Path(code).is_file() and Path(vars_).is_file():
            return code, vars_
    return None, None


def ovmf_files():
    for code, vars_ in OVMF:
        if Path(code).is_file() and (vars_ is None or Path(vars_).is_file()):
            return code, vars_
    return None, None


# ------------------------------------------------------------ VM configs ---
def vm_dirs():
    """Yield (store, folder) for every saved VM."""
    for kind in STORES:
        try:
            base = store_root(kind)
        except (OSError, ValueError):
            continue
        if not base.is_dir():
            continue
        for folder in sorted(base.iterdir()):
            if NAME.fullmatch(folder.name) and (folder / 'vm.json').is_file():
                yield kind, folder


def load(name):
    for kind, folder in vm_dirs():
        if folder.name == name:
            trusted(folder)
            cfg = json.loads((folder / 'vm.json').read_text())
            cfg['storage'] = kind
            return cfg, folder
    raise ValueError('No such VM')


def save(cfg, folder):
    tmp = folder / 'vm.json.tmp'
    tmp.write_text(json.dumps({k: v for k, v in cfg.items() if k != 'storage'}, indent=2))
    os.chmod(tmp, 0o600)
    os.replace(tmp, folder / 'vm.json')


def iso_dir(kind):
    return store_root(kind) / 'iso'


def isos():
    result = []
    for kind in STORES:
        try:
            folder = iso_dir(kind)
        except (OSError, ValueError):
            continue
        if folder.is_dir():
            for f in sorted(folder.glob('*.iso')):
                if ISO_NAME.fullmatch(f.name) and f.is_file():
                    result.append({'id': f'{kind}:{f.name}', 'store': kind, 'name': f.name, 'size': f.stat().st_size})
    return result


def iso_path(ref):
    if not ref:
        return None
    kind, _, name = ref.partition(':')
    if kind not in STORES or not ISO_NAME.fullmatch(name):
        raise ValueError('Invalid ISO')
    path = iso_dir(kind) / name
    if not path.is_file() or path.is_symlink():
        raise ValueError('ISO not found: ' + name)
    return path


def validate(data, existing=None):
    """Return a clean VM config from user input. Raises ValueError with a readable message."""
    caps = capabilities()
    cfg = dict(existing or {})
    if existing is None:
        name = str(data.get('name', ''))
        if not NAME.fullmatch(name) or name == 'iso':
            raise ValueError('Name: lowercase letters, digits and hyphens, up to 31 characters (not "iso").')
        kind = data.get('storage')
        if kind not in STORES or not caps['stores'].get(kind):
            raise ValueError('Choose available storage (SSD needs a Linux filesystem at /mnt/ssd).')
        cfg.update(name=name, storage=kind, created=int(time.time()),
                   mac='52:54:00:%02x:%02x:%02x' % tuple(secrets.token_bytes(3)))
        try:
            disk = int(data.get('disk_gb', 0))
        except (TypeError, ValueError):
            disk = 0
        limit = free_bytes(STORES[kind]) // 2**30
        if kind == 'ram':
            limit = min(limit, caps['mem_available'] // 2 // 2**30)
        if not 1 <= disk <= max(1, limit) or disk > 16384:
            raise ValueError(f'Disk size: 1 to {max(1, limit)} GiB on {kind.upper()}.')
        cfg['disk_gb'] = disk
        cfg['os'] = 'windows' if data.get('os') == 'windows' else 'linux'
        cfg['firmware'] = 'uefi' if data.get('firmware') == 'uefi' or cfg['os'] == 'windows' else 'bios'
        if cfg['firmware'] == 'uefi' and not caps['uefi']:
            raise ValueError('UEFI firmware (ovmf) is not installed. Re-run the installer'
                             + (' with the vm component.' if cfg['os'] == 'windows' else ' or choose BIOS.'))
        if cfg['os'] == 'windows':
            if disk < 32:
                raise ValueError('Windows needs a disk of at least 32 GiB (Windows 11: 64 GiB).')
            cfg['secure_boot'] = caps['secure_boot']
            cfg['tpm'] = caps['tpm']
    try:
        cpus, memory = int(data.get('cpus', cfg.get('cpus', 1))), int(data.get('memory', cfg.get('memory', 1024)))
    except (TypeError, ValueError):
        raise ValueError('CPU and memory must be numbers.')
    if not 1 <= cpus <= caps['cpus']:
        raise ValueError(f"CPUs: 1 to {caps['cpus']}.")
    max_mem = max(256, caps['memory'] // 2**20 - 1024)
    if not 128 <= memory <= max_mem:
        raise ValueError(f'Memory: 128 to {max_mem} MiB (1 GiB stays reserved for the host, which runs in RAM).')
    if cfg.get('os') == 'windows' and memory < 2048:
        raise ValueError('Windows needs at least 2048 MiB of memory (Windows 11: 4096 MiB).')
    cfg.update(cpus=cpus, memory=memory, autostart=bool(data.get('autostart', cfg.get('autostart', False))))
    if cfg['autostart'] and cfg['storage'] == 'ram':
        raise ValueError('VMs in RAM are lost at reboot and cannot start automatically.')
    iso = str(data.get('iso', cfg.get('iso', '')) or '')
    if iso and iso != cfg.get('iso'):      # a missing, already-attached ISO must not block other edits
        iso_path(iso)
    cfg['iso'] = iso
    net = data.get('network', cfg.get('network') or {'mode': 'nat'})
    mode = net.get('mode', 'nat')
    if mode not in ('nat', 'bridge', 'routed', 'none'):
        raise ValueError('Unknown network mode.')
    clean = {'mode': mode, 'forwards': [], 'ip': ''}
    if mode == 'nat':
        seen = set()
        for fwd in net.get('forwards', [])[:16]:
            try:
                proto, host, guest = str(fwd['proto']), int(fwd['host']), int(fwd['guest'])
            except (KeyError, TypeError, ValueError):
                raise ValueError('Port forward: host and guest ports must be numbers.')
            if proto not in ('tcp', 'udp') or not 1024 <= host <= 65535 or not 1 <= guest <= 65535 \
                    or host in RESERVED_PORTS or (proto, host) in seen:
                raise ValueError(f'Port forward {host}: use a free host port from 1024 to 65535 '
                                 f'(not {", ".join(map(str, sorted(p for p in RESERVED_PORTS if p >= 1024)))}).')
            seen.add((proto, host))
            clean['forwards'].append({'proto': proto, 'host': host, 'guest': guest})
        for other_kind, folder in vm_dirs():
            if folder.name == cfg['name']:
                continue
            other = json.loads((folder / 'vm.json').read_text()).get('network', {})
            taken = {(f['proto'], f['host']) for f in other.get('forwards', [])}
            if seen & taken:
                raise ValueError(f'A port forward is already used by VM {folder.name}.')
    elif mode == 'bridge':
        if not caps['bridge']:
            raise ValueError('Bridge br0 does not exist. Create it with: doas sh vm/bridge.sh <ethernet-interface>')
    elif mode == 'routed':
        info = caps['net']
        if not info['subnet']:
            raise ValueError('No network uplink found.')
        try:
            ip = ipaddress.ip_address(str(net.get('ip', '')))
        except ValueError:
            raise ValueError('LAN IP: enter a free address in ' + info['subnet'])
        subnet = ipaddress.ip_network(info['subnet'])
        if ip not in subnet or ip in (subnet.network_address, subnet.broadcast_address) \
                or str(ip) in (info['host_ip'], info['gateway']):
            raise ValueError(f'LAN IP must be a free address in {subnet}, not the server or router.')
        for other_kind, folder in vm_dirs():
            if folder.name != cfg['name'] and json.loads((folder / 'vm.json').read_text()).get('network', {}).get('ip') == str(ip):
                raise ValueError(f'{ip} is already assigned to VM {folder.name}.')
        clean['ip'] = str(ip)
    cfg['network'] = clean
    return cfg


# ---------------------------------------------------------------- network ---
def tap_name(name):
    return 'vv' + hashlib.sha1(name.encode()).hexdigest()[:10]


def firewall(action, *rule):
    """Docker sets FORWARD to DROP; allow VM traffic in DOCKER-USER (or FORWARD)."""
    exe = shutil.which('iptables')
    if not exe:
        return
    chain = 'DOCKER-USER' if run(exe, '-n', '-L', 'DOCKER-USER', check=False).returncode == 0 else 'FORWARD'
    exists = run(exe, '-C', chain, *rule, check=False).returncode == 0
    if action == 'add' and not exists:
        run(exe, '-I', chain, *rule)
    elif action == 'del' and exists:
        run(exe, '-D', chain, *rule, check=False)


def net_up(cfg, sockdir):
    """Prepare host networking. Returns (qemu netdev args, cleanup callable)."""
    net, mac = cfg['network'], cfg['mac']
    # Windows has an inbox driver for Intel e1000e but none for virtio.
    model = 'e1000e' if cfg.get('os') == 'windows' else 'virtio-net-pci'
    device = ['-device', f'{model},netdev=n0,mac={mac}']
    if net['mode'] == 'none':
        return [], lambda: None
    if net['mode'] == 'nat':
        ip = lan_ip()
        fwd = ''.join(f",hostfwd={f['proto']}:{ip}:{f['host']}-:{f['guest']}" for f in net['forwards'])
        return ['-netdev', 'user,id=n0' + fwd] + device, lambda: None
    tap = tap_name(cfg['name'])
    run(IP_CMD, 'link', 'del', tap, check=False)
    run(IP_CMD, 'tuntap', 'add', 'dev', tap, 'mode', 'tap', 'user', VM_USER)
    vhost = ',vhost=on' if os.path.exists('/dev/vhost-net') else ''
    args = ['-netdev', f'tap,id=n0,ifname={tap},script=no,downscript=no{vhost}'] + device
    if net['mode'] == 'bridge':
        run(IP_CMD, 'link', 'set', tap, 'master', BRIDGE, 'up')
        if Path('/proc/sys/net/bridge/bridge-nf-call-iptables').exists() and \
                Path('/proc/sys/net/bridge/bridge-nf-call-iptables').read_text().strip() == '1':
            firewall('add', '-i', BRIDGE, '-o', BRIDGE, '-j', 'ACCEPT')

        def cleanup():
            run(IP_CMD, 'link', 'del', tap, check=False)
        return args, cleanup
    # Routed LAN IP with proxy ARP: works over Wi-Fi, where a layer-2 bridge cannot.
    dev, iface, gw = uplink()
    vm_ip = net['ip']
    run(IP_CMD, 'addr', 'add', f'{iface.ip}/{iface.network.prefixlen}', 'dev', tap, 'noprefixroute')
    run(IP_CMD, 'link', 'set', tap, 'up')
    run(IP_CMD, 'route', 'replace', f'{vm_ip}/32', 'dev', tap)
    sysctl('net.ipv4.ip_forward', 1)
    for name in (dev, tap):
        sysctl(f'net.ipv4.conf.{name}.proxy_arp', 1)
    sysctl(f'net.ipv4.conf.{tap}.rp_filter', 0)
    firewall('add', '-i', tap, '-j', 'ACCEPT')
    firewall('add', '-o', tap, '-j', 'ACCEPT')
    dns = gw or str(iface.ip)
    dhcp = subprocess.Popen(['dnsmasq', '-k', '--conf-file=/dev/null', '--port=0', f'--interface={tap}',
                             '--bind-interfaces', '--except-interface=lo',
                             f'--dhcp-range={vm_ip},{vm_ip},{iface.network.netmask},12h',
                             f'--dhcp-host={mac},{vm_ip}', f'--dhcp-option=option:router,{gw or iface.ip}',
                             f'--dhcp-option=option:dns-server,{dns}',
                             f'--dhcp-leasefile={sockdir / "dhcp.leases"}', '--log-facility=-'],
                            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                            stderr=open(sockdir / 'dhcp.log', 'ab'), start_new_session=True)

    def cleanup():
        try:
            dhcp.terminate()
            dhcp.wait(5)
        except (OSError, subprocess.TimeoutExpired):
            dhcp.kill()
        firewall('del', '-i', tap, '-j', 'ACCEPT')
        firewall('del', '-o', tap, '-j', 'ACCEPT')
        run(IP_CMD, 'route', 'del', f'{vm_ip}/32', 'dev', tap, check=False)
        run(IP_CMD, 'link', 'del', tap, check=False)
    return args, cleanup


# -------------------------------------------------------------- lifecycle ---
def qmp(name, command, arguments=None, timeout=5):
    path = SOCKETS / name / 'qmp.sock'
    with socket.socket(socket.AF_UNIX) as s:
        s.settimeout(timeout)
        s.connect(str(path))
        f = s.makefile('rw')
        f.readline()
        for cmd in ({'execute': 'qmp_capabilities'}, {'execute': command, **({'arguments': arguments} if arguments else {})}):
            f.write(json.dumps(cmd) + '\n')
            f.flush()
            while True:
                reply = json.loads(f.readline())
                if 'return' in reply or 'error' in reply:
                    break
        if 'error' in reply:
            raise ValueError(reply['error'].get('desc', 'QMP error'))
        return reply['return']


_HELP = {}


def qemu_help():
    if 'text' not in _HELP:
        _HELP['text'] = run(QEMU, '-help', check=False).stdout
    return _HELP['text']


def sandbox_args():
    return ['-sandbox', 'on,obsolete=deny,spawn=deny,resourcecontrol=deny'] if '-sandbox' in qemu_help() else []


def drop_privilege_args():
    """Ask QEMU itself which option drops root: QEMU 9.1 deprecated -runas and 10.0 removed it
    in favour of -run-with user=. Options are parsed before -version prints, so this succeeds
    only if the option exists in this build and the user is valid."""
    if 'drop' not in _HELP:
        errors = []
        for args in (['-run-with', 'user=' + VM_USER], ['-runas', VM_USER]):
            result = run(QEMU, *args, '-version', check=False)
            if result.returncode == 0:
                _HELP['drop'] = args
                break
            errors.append((result.stderr or result.stdout).strip().splitlines()[-1:] or ['no output'])
        else:
            raise ValueError('QEMU cannot switch to the unprivileged valvm user, so VMs will not be started as '
                             'root. QEMU said: ' + ' | '.join(e[0] for e in errors)
                             + '. Check that the valvm account exists (re-run the installer with vm).')
    return _HELP['drop']


def build_command(cfg, folder, sockdir, net_args):
    kvm = os.access('/dev/kvm', os.R_OK | os.W_OK)
    windows = cfg.get('os') == 'windows'
    secure = cfg['firmware'] == 'uefi' and cfg.get('secure_boot')
    cpu = ('host,' + HYPERV if windows else 'host') if kvm else 'max'
    disk = f"file={folder / 'disk.qcow2'},format=qcow2,cache=writeback,discard=unmap"
    if windows:   # SATA (AHCI): the Windows installer sees it without extra drivers
        disk_args = ['-drive', disk + ',if=none,id=disk0', '-device', 'ide-hd,drive=disk0,bus=ide.0,rotation_rate=1,bootindex=1']
    else:
        disk_args = ['-drive', disk + ',if=virtio']
    cmd = [QEMU, '-name', f"guest={cfg['name']},process=vm-{cfg['name']}",
           '-machine', 'q35,accel=' + ('kvm' if kvm else 'tcg') + (',smm=on' if secure else ''),
           '-cpu', cpu, '-smp', f"{cfg['cpus']},sockets=1,cores={cfg['cpus']},threads=1", '-m', str(cfg['memory']),
           '-nodefaults', '-no-user-config', '-device', 'VGA', '-device', 'qemu-xhci', '-device', 'usb-tablet',
           *disk_args,
           '-qmp', f"unix:{sockdir / 'qmp.sock'},server=on,wait=off",
           '-vnc', f"unix:{sockdir / 'vnc.sock'}", '-pidfile', str(sockdir / 'qemu.pid'),
           *drop_privilege_args(), *sandbox_args(), *net_args]
    if windows:
        cmd += ['-rtc', 'base=localtime']
        if kvm:
            cmd += ['-global', 'kvm-pit.lost_tick_policy=discard']
    if cfg.get('tpm'):
        cmd += ['-chardev', f"socket,id=chrtpm,path={sockdir / 'tpm' / 'swtpm.sock'}",
                '-tpmdev', 'emulator,id=tpm0,chardev=chrtpm', '-device', 'tpm-tis,tpmdev=tpm0']
    if cfg['firmware'] == 'uefi':
        code, vars_template = secboot_files() if secure else ovmf_files()
        if not code:
            raise ValueError('Secure Boot firmware is missing; reinstall ovmf.' if secure else 'UEFI firmware (ovmf) is missing.')
        if secure:
            cmd += ['-global', 'driver=cfi.pflash01,property=secure,value=on']
        if vars_template:
            cmd += ['-drive', f'if=pflash,format=raw,readonly=on,file={code}',
                    '-drive', f"if=pflash,format=raw,file={folder / 'efivars.fd'}"]
        else:
            cmd += ['-drive', f"if=pflash,format=raw,file={folder / 'efivars.fd'}"]
    iso = iso_path(cfg.get('iso'))
    if iso:
        cmd += ['-drive', f'file={iso},media=cdrom,readonly=on,if=none,id=cd0',
                '-device', 'ide-cd,drive=cd0,bus=ide.2,bootindex=0', '-boot', 'menu=on']
    return cmd, kvm


def start_tpm(folder, sockdir):
    """Per-VM software TPM 2.0. Its state stays in the VM folder (BitLocker, Windows Hello)."""
    if not Path(SWTPM).exists():
        raise ValueError('swtpm is not installed. Re-run the installer with the vm component.')
    user = pwd.getpwnam(VM_USER)
    state, sock = folder / 'tpm', sockdir / 'tpm'
    # swtpm drops to valvm: let it pass through (not list or read) the root-owned folders
    # above its own state and socket folders. Disks stay 0600 root.
    for path in (folder.parent, folder, sockdir.parent, sockdir):
        trusted(path)
        os.chmod(path, 0o711)
    for path in (state, sock):
        path.mkdir(mode=0o700, exist_ok=True)
        os.chown(path, user.pw_uid, user.pw_gid)
    proc = subprocess.Popen([SWTPM, 'socket', '--tpm2', '--tpmstate', f'dir={state},mode=0600',
                             '--ctrl', f"type=unixio,path={sock / 'swtpm.sock'},mode=0600",
                             '--log', f"file={sock / 'swtpm.log'},level=1", '--terminate', '--runas', VM_USER],
                            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                            start_new_session=True, env={'PATH': '/usr/bin:/bin'})
    for _ in range(50):
        if (sock / 'swtpm.sock').exists() or proc.poll() is not None:
            break
        time.sleep(0.1)
    if proc.poll() is not None or not (sock / 'swtpm.sock').exists():
        proc.kill()
        raise ValueError('The virtual TPM (swtpm) did not start.')
    return proc


def start(name):
    with LOCK:
        if name in PROCS:
            raise ValueError('Already running')
        cfg, folder = load(name)
        need = cfg['memory'] * 2**20 + 256 * 2**20
        if meminfo().get('MemAvailable', 0) < need:
            raise ValueError(f"Not enough free RAM for {cfg['memory']} MiB plus the host's 256 MiB reserve. "
                             'Stop another VM or lower its memory.')
        sockdir = SOCKETS / name
        shutil.rmtree(sockdir, ignore_errors=True)
        sockdir.mkdir(mode=0o700, parents=True)
        net_args, net_cleanup = net_up(cfg, sockdir)
        tpm = None
        try:
            if cfg.get('tpm'):
                tpm = start_tpm(folder, sockdir)
        except Exception:
            net_cleanup()
            raise

        def cleanup():
            if tpm and tpm.poll() is None:
                tpm.terminate()
                try:
                    tpm.wait(5)
                except subprocess.TimeoutExpired:
                    tpm.kill()
            net_cleanup()
        try:
            cmd, kvm = build_command(cfg, folder, sockdir, net_args)
            logf = open(sockdir / 'qemu.log', 'ab')
            proc = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=logf, stderr=logf, cwd=str(sockdir),
                                    start_new_session=True, env={'PATH': '/usr/bin:/bin'})
        except Exception:
            cleanup()
            raise
        PROCS[name] = {'proc': proc, 'started': time.time(), 'cleanup': cleanup, 'kvm': kvm,
                       'cfg': cfg, 'cpu': None}
        ERRORS.pop(name, None)
    for _ in range(100):
        if (sockdir / 'qmp.sock').exists() or proc.poll() is not None:
            break
        time.sleep(0.1)
    if proc.poll() is not None:
        reap(name)
        tail = (sockdir / 'qemu.log').read_text(errors='replace').strip().splitlines()[-3:]
        raise ValueError('QEMU stopped: ' + (' '.join(tail) or 'no output'))
    threading.Thread(target=watch, args=(name, proc), daemon=True).start()
    log('Started VM', name, 'kvm' if kvm else 'tcg')


def watch(name, proc):
    proc.wait()
    reap(name)
    if proc.returncode not in (0, None, -signal.SIGTERM) and not SHUTTING_DOWN.is_set():
        tail = (SOCKETS / name / 'qemu.log').read_text(errors='replace').strip().splitlines()[-2:]
        ERRORS[name] = f'Exited with code {proc.returncode}. ' + ' '.join(tail)
    log('VM stopped', name, proc.returncode)
    write_status()


def reap(name):
    """Undo host networking, then forget the VM. It stays in PROCS until cleanup is done,
    so a service stop waits for it instead of exiting half-way."""
    with LOCK:
        entry = PROCS.get(name)
        if not entry or entry.get('reaping'):
            return
        entry['reaping'] = True
    try:
        entry['cleanup']()
    except Exception as exc:
        log('Network cleanup failed', name, exc)
    finally:
        with LOCK:
            PROCS.pop(name, None)


def shutdown(name, force=False):
    entry = PROCS.get(name)
    if not entry:
        raise ValueError('Not running')
    if force:
        entry['proc'].terminate()
        try:
            entry['proc'].wait(10)
        except subprocess.TimeoutExpired:
            entry['proc'].kill()
    else:
        qmp(name, 'system_powerdown')


def create(data):
    cfg = validate(data)
    with LOCK:
        for _, folder in vm_dirs():
            if folder.name == cfg['name']:
                raise ValueError('A VM with this name already exists.')
        base = store_root(cfg['storage'])
        base.mkdir(mode=0o700, exist_ok=True)
        folder = base / cfg['name']
        folder.mkdir(mode=0o700)
    try:
        run(QEMU_IMG, 'create', '-q', '-f', 'qcow2', str(folder / 'disk.qcow2'), f"{cfg['disk_gb']}G", timeout=60)
        if cfg['firmware'] == 'uefi':
            code, vars_template = secboot_files() if cfg.get('secure_boot') else ovmf_files()
            shutil.copyfile(vars_template or code, folder / 'efivars.fd')
        save(cfg, folder)
    except Exception:
        shutil.rmtree(folder, ignore_errors=True)
        raise
    log('Created VM', cfg['name'], cfg['storage'])


def edit(name, data):
    if name in PROCS:
        raise ValueError('Shut the VM down before changing it.')
    cfg, folder = load(name)
    save(validate(data, cfg), folder)


def delete(name):
    if name in PROCS:
        raise ValueError('Shut the VM down before deleting it.')
    cfg, folder = load(name)
    shutil.rmtree(folder)
    ERRORS.pop(name, None)
    log('Deleted VM', name)


def listing():
    result = []
    for kind, folder in vm_dirs():
        try:
            cfg = json.loads((folder / 'vm.json').read_text())
        except (OSError, ValueError):
            continue
        name = folder.name
        entry = PROCS.get(name)
        state = 'running' if entry else 'stopped'
        item = {'name': name, 'storage': kind, 'state': state, 'cpus': cfg['cpus'], 'memory': cfg['memory'],
                'disk_gb': cfg['disk_gb'], 'firmware': cfg.get('firmware', 'bios'), 'iso': cfg.get('iso', ''),
                'os': cfg.get('os', 'linux'), 'secure_boot': bool(cfg.get('secure_boot')), 'tpm': bool(cfg.get('tpm')),
                'autostart': cfg.get('autostart', False), 'network': cfg.get('network', {}),
                'error': ERRORS.get(name, '')}
        try:
            item['disk_used'] = (folder / 'disk.qcow2').stat().st_blocks * 512
        except OSError:
            item['disk_used'] = None
        if entry:
            item.update(started=entry['started'], accel='kvm' if entry['kvm'] else 'tcg', **usage(entry))
            try:
                status = qmp(name, 'query-status', timeout=1)['status']
                item['state'] = {'running': 'running', 'paused': 'paused'}.get(status, status)
            except (OSError, ValueError):
                pass
        result.append(item)
    return result


def usage(entry):
    """CPU % (of the VM's vCPUs) and resident memory of the QEMU process."""
    pid = entry['proc'].pid
    try:
        fields = Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()
        ticks = int(fields[11]) + int(fields[12])
        rss = int(next(l for l in Path(f'/proc/{pid}/status').read_text().splitlines()
                       if l.startswith('VmRSS')).split()[1]) * 1024
    except (OSError, ValueError, StopIteration, IndexError):
        return {'cpu': None, 'rss': None}
    now, hz = time.monotonic(), os.sysconf('SC_CLK_TCK')
    with LOCK:   # the status loop and the web page both sample; keep one 2-second window
        previous = entry['cpu']
        if previous is None:
            entry['cpu'] = (now, ticks, None)
        elif now - previous[0] >= 2:
            value = round(min(100, (ticks - previous[1]) / hz / (now - previous[0]) / entry['cfg']['cpus'] * 100), 1)
            entry['cpu'] = (now, ticks, value)
        return {'cpu': entry['cpu'][2], 'rss': rss}


def write_status():
    """Public summary for the unprivileged dashboard: names, state and sizes only."""
    try:
        vms = [{k: v for k, v in vm.items() if k in ('name', 'state', 'storage', 'cpus', 'memory', 'started',
                                                    'cpu', 'rss', 'accel', 'autostart', 'os')}
               | {'network': {'mode': vm['network'].get('mode'), 'ip': vm['network'].get('ip', ''),
                              'forwards': vm['network'].get('forwards', [])}}
               for vm in listing()]
        data = json.dumps({'updated': time.time(), 'host_ip': lan_ip(), 'vms': vms}).encode()
        tmp = STATUS.with_suffix('.tmp')
        tmp.write_bytes(data)
        os.chmod(tmp, 0o644)
        os.replace(tmp, STATUS)
    except Exception as exc:
        log('Status write failed', exc)


def status_loop():
    while not SHUTTING_DOWN.is_set():
        write_status()
        SHUTTING_DOWN.wait(3)


def autostart():
    for kind, folder in vm_dirs():
        try:
            if kind != 'ram' and json.loads((folder / 'vm.json').read_text()).get('autostart'):
                start(folder.name)
        except Exception as exc:
            ERRORS[folder.name] = f'Autostart failed: {exc}'
            log('Autostart failed', folder.name, exc)


def cleanup_stale():
    """After a crash or power cut: remove leftover VM taps, routes and firewall rules."""
    for link in Path('/sys/class/net').glob('vv*'):
        if re.fullmatch(r'vv[0-9a-f]{10}', link.name):
            run(IP_CMD, 'link', 'del', link.name, check=False)
    exe = shutil.which('iptables')
    if exe:
        for chain in ('DOCKER-USER', 'FORWARD'):
            rules = run(exe, '-S', chain, check=False).stdout.splitlines()
            for rule in rules:
                if re.fullmatch(r'-A \S+ -[io] vv[0-9a-f]{10} -j ACCEPT', rule):
                    run(exe, '-D', *rule.split()[1:], check=False)


def stop_all(*_):
    """OpenRC stop / host shutdown: ask every guest to power off, then force after 60 s."""
    SHUTTING_DOWN.set()
    for name in list(PROCS):
        try:
            shutdown(name)
        except Exception:
            pass
    deadline = time.monotonic() + 60
    while PROCS and time.monotonic() < deadline:
        time.sleep(1)
    for name in list(PROCS):
        log('Forcing VM off', name)
        try:
            shutdown(name, force=True)
        except Exception:
            pass
    for name in list(PROCS):
        reap(name)
    deadline = time.monotonic() + 15
    while PROCS and time.monotonic() < deadline:   # watch threads finishing their cleanup
        time.sleep(0.2)
    try:
        STATUS.unlink()
    except OSError:
        pass
    os._exit(0)


# ------------------------------------------------------------------- auth ---
def authenticate(password):
    if not password or len(password) > 512 or any(c in password for c in (0, 10, 13)):
        return False
    if not AUTH_LOCK.acquire(False):
        return False
    try:
        now = time.monotonic()
        FAILURES[:] = [t for t in FAILURES if t > now - 60]
        if len(FAILURES) >= 5:
            return False
        result = subprocess.run([sys.executable, '-IB', str(INSTALLER / 'auth.py')], input=password + b'\n',
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=12,
                                start_new_session=True)
        if result.returncode == 0:
            FAILURES.clear()
            return True
        FAILURES.append(now)
        return False
    except (OSError, subprocess.TimeoutExpired):
        return False
    finally:
        AUTH_LOCK.release()


def token_ok(header):
    token = header[7:] if header.startswith('Bearer ') else ''
    now = time.monotonic()
    with LOCK:
        for t, expiry in list(TOKENS.items()):
            if expiry < now:
                del TOKENS[t]
        return any(hmac.compare_digest(token, t) for t in TOKENS)


# ------------------------------------------------------- websocket relay ---
def ws_frame(opcode, payload=b''):
    n = len(payload)
    if n < 126:
        header = bytes([0x80 | opcode, n])
    elif n < 65536:
        header = bytes([0x80 | opcode, 126]) + struct.pack('!H', n)
    else:
        header = bytes([0x80 | opcode, 127]) + struct.pack('!Q', n)
    return header + payload


def ws_parse(buf):
    """Return (opcode, payload, consumed) for one complete masked client frame, or None."""
    if len(buf) < 2:
        return None
    if not buf[1] & 0x80:
        raise ValueError('Unmasked client frame')
    n, pos = buf[1] & 0x7F, 2
    if n == 126:
        if len(buf) < 4:
            return None
        n, pos = struct.unpack('!H', buf[2:4])[0], 4
    elif n == 127:
        if len(buf) < 10:
            return None
        n, pos = struct.unpack('!Q', buf[2:10])[0], 10
    if n > 16 * 2**20:
        raise ValueError('Frame too large')
    if len(buf) < pos + 4 + n:
        return None
    mask = buf[pos:pos + 4]
    data = bytes(b ^ mask[i % 4] for i, b in enumerate(buf[pos + 4:pos + 4 + n]))
    return buf[0] & 0x0F, data, pos + 4 + n


def ws_relay(client, vnc_path):
    """Relay browser websocket frames to the VM's VNC unix socket and back (one thread,
    because an OpenSSL connection must not be read and written from two threads)."""
    vnc = socket.socket(socket.AF_UNIX)
    vnc.connect(str(vnc_path))
    buf = bytearray()
    try:
        while True:
            ready = [client] if client.pending() else select.select([client, vnc], [], [], 30)[0]
            if not ready:
                client.sendall(ws_frame(9))           # keep idle consoles alive
                continue
            if vnc in ready:
                data = vnc.recv(262144)
                if not data:
                    break
                client.sendall(ws_frame(2, data))
            if client in ready:
                data = client.recv(262144)
                if not data:
                    break
                buf += data
                while (frame := ws_parse(buf)):
                    opcode, payload, used = frame
                    del buf[:used]
                    if opcode == 8:
                        client.sendall(ws_frame(8))
                        return
                    if opcode == 9:
                        client.sendall(ws_frame(10, payload))
                    elif opcode in (0, 1, 2):
                        vnc.sendall(payload)
    except (OSError, ValueError, struct.error):
        pass
    finally:
        vnc.close()


# -------------------------------------------------------------------- web ---
MIME = {'.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png',
        '.html': 'text/html', '.json': 'application/json', '.ico': 'image/x-icon'}


def iso_precheck(kind, name, length):
    """Shared by the upload itself and the page's check before it starts sending."""
    if kind not in STORES or not ISO_NAME.fullmatch(name):
        raise ValueError('Use a file name ending in .iso (letters, digits, dot, dash, underscore).')
    folder = iso_dir(kind)
    if not 0 < length <= 64 * 2**30:
        raise ValueError('ISO must be under 64 GiB.')
    reserve = 512 * 2**20 if kind == 'ram' else 256 * 2**20
    free = free_bytes(folder.parent)
    if length + reserve > free:
        where = (f'RAM storage (capped at {human(ram_store_size())}, half of the server memory)' if kind == 'ram'
                 else 'the SSD')
        raise ValueError(f'Not enough space in {where}: this ISO needs {human(length)}, '
                         f'{human(max(0, free - reserve))} is free.')
    if kind == 'ram':
        available = meminfo().get('MemAvailable', 0)
        if length + 2**30 > available:
            raise ValueError(f'Not enough free memory: this ISO needs {human(length)} plus 1 GiB for the host, '
                             f'{human(available)} is available. Stop VMs or containers, or use the SSD.')
    if (folder / name).exists():
        raise ValueError('An ISO with this name already exists. Delete it first or rename the file.')
    return folder


class Handler(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def handle(self):
        try:
            super().handle()
        except (ssl.SSLError, ConnectionError, TimeoutError):
            pass

    def log_message(self, *args):
        pass

    def reply(self, status, body, mime='text/plain', *, embedded=False, cache=False):
        if isinstance(body, str):
            body = body.encode()
        self.send_response(status)
        self.send_header('Content-Type', mime + ('; charset=utf-8' if mime.startswith('text') or mime.endswith('json') else ''))
        self.send_header('Cache-Control', 'public, max-age=3600' if cache else 'no-store')
        self.send_header('X-Content-Type-Options', 'nosniff')
        host = self.server.hosts_list
        ancestors = f'https://{HOSTNAME} https://{host[0]}' if embedded else "'none'"
        self.send_header('Content-Security-Policy',
                         "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; "
                         "img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self' wss:; "
                         f"frame-ancestors {ancestors}; base-uri 'none'; form-action 'none'")
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def json(self, status, data):
        self.reply(status, json.dumps(data), 'application/json')

    def host_ok(self):
        return self.headers.get('Host', '') in self.server.hosts

    def do_GET(self):
        path, _, query = self.path.partition('?')
        if path in ('/', '/embedded'):
            if not self.host_ok():
                return self.reply(403, 'Use the configured Valkyrie address.')
            page = (ROOT / 'index.html').read_bytes()
            if path == '/embedded':
                page = page.replace(b'<html lang="en">', b'<html lang="en" class="embedded">', 1)
            return self.reply(200, page, 'text/html', embedded=path == '/embedded')
        if path.startswith('/novnc/'):
            target = (NOVNC / path[7:]).resolve()
            if not str(target).startswith(str(NOVNC.resolve()) + '/') or not target.is_file():
                return self.reply(404, 'Not found')
            return self.reply(200, target.read_bytes(), MIME.get(target.suffix, 'application/octet-stream'), cache=True)
        if path == '/ws':
            return self.websocket(query)
        self.reply(404, 'Not found')

    def websocket(self, query):
        if not self.host_ok() or self.headers.get('Origin') != 'https://' + self.headers.get('Host', '') \
                or self.headers.get('Upgrade', '').lower() != 'websocket':
            return self.reply(403, 'Forbidden')
        ticket = dict(p.split('=', 1) for p in query.split('&') if '=' in p).get('ticket', '')
        now = time.monotonic()
        with LOCK:
            name, expiry = TICKETS.pop(ticket, (None, 0))
        if not name or expiry < now or name not in PROCS:
            return self.reply(401, 'Console ticket expired. Reopen the console.')
        key = self.headers.get('Sec-WebSocket-Key', '')
        accept = base64.b64encode(hashlib.sha1((key + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11').encode()).digest()).decode()
        self.send_response(101)
        self.send_header('Upgrade', 'websocket')
        self.send_header('Connection', 'Upgrade')
        self.send_header('Sec-WebSocket-Accept', accept)
        protocols = [p.strip() for p in self.headers.get('Sec-WebSocket-Protocol', '').split(',') if p.strip()]
        if protocols:
            self.send_header('Sec-WebSocket-Protocol', 'binary' if 'binary' in protocols else protocols[0])
        self.end_headers()
        self.wfile.flush()
        self.connection.settimeout(None)
        ws_relay(self.connection, SOCKETS / name / 'vnc.sock')
        self.close_connection = True

    def do_POST(self):
        host = self.headers.get('Host', '')
        if host not in self.server.hosts or self.headers.get('Origin') != 'https://' + host:
            return self.reply(403, 'Use the configured Valkyrie address.')
        path = self.path.partition('?')[0]
        length = self.headers.get('Content-Length', '0')
        if not length.isdigit():
            return self.reply(411, 'Length required')
        length = int(length)
        if path == '/api/unlock':
            if length > 513:
                return self.reply(400, 'Enter the Alpine administrator password.')
            body = self.rfile.read(length)
            if not body.endswith(b'\n') or not authenticate(body[:-1]):
                return self.reply(401, 'Incorrect password. After five failures wait one minute.')
            token = secrets.token_urlsafe(32)
            with LOCK:
                TOKENS[token] = time.monotonic() + 1800
                while len(TOKENS) > 16:
                    TOKENS.pop(next(iter(TOKENS)))
            return self.json(200, {'token': token, 'expires_in': 1800})
        if not token_ok(self.headers.get('Authorization', '')):
            self.close_connection = True
            return self.reply(401, 'Locked. Enter your password again.')
        upload = re.fullmatch(r'/api/iso/(ssd|ram)/([A-Za-z0-9][A-Za-z0-9._-]{0,99}\.iso)', path)
        if upload:
            return self.iso_upload(upload[1], upload[2], length)
        if length > 65536:
            return self.reply(413, 'Request too large')
        try:
            data = json.loads(self.rfile.read(length) or b'{}')
        except ValueError:
            return self.reply(400, 'Invalid JSON')
        try:
            result = self.api(path, data)
        except ValueError as exc:
            return self.reply(400, str(exc))
        except Exception as exc:
            log('API error', path, repr(exc))
            return self.reply(500, 'Unexpected error: ' + type(exc).__name__)
        write_status()
        self.json(200, result if result is not None else {'ok': True})

    def api(self, path, data):
        if path == '/api/list':
            return {'vms': listing(), 'isos': isos(), 'caps': capabilities()}
        if path == '/api/create':
            return create(data)
        if path == '/api/iso/check':
            iso_precheck(str(data.get('store')), str(data.get('name')), int(data.get('size', 0)))
            return None
        if path == '/api/iso/delete':
            p = iso_path(str(data.get('id', '')))
            users = [vm['name'] for vm in listing() if vm['iso'] == data['id']]
            if users:
                raise ValueError('Detach the ISO first (Edit → Boot ISO: None) from: ' + ', '.join(users))
            p.unlink()
            return None
        action = re.fullmatch(r'/api/vm/([a-z0-9][a-z0-9-]{0,30})/(start|shutdown|stop|reset|edit|delete|console)', path)
        if not action:
            raise ValueError('Unknown action')
        name, verb = action.groups()
        if verb == 'start':
            start(name)
        elif verb == 'shutdown':
            shutdown(name)
        elif verb == 'stop':
            shutdown(name, force=True)
        elif verb == 'reset':
            if name not in PROCS:
                raise ValueError('Not running')
            qmp(name, 'system_reset')
        elif verb == 'edit':
            edit(name, data)
        elif verb == 'delete':
            if data.get('confirm') != name:
                raise ValueError('Type the VM name to confirm deletion.')
            delete(name)
        elif verb == 'console':
            if name not in PROCS:
                raise ValueError('Start the VM first.')
            ticket = secrets.token_urlsafe(24)
            with LOCK:
                now = time.monotonic()
                for t, (_, exp) in list(TICKETS.items()):
                    if exp < now:
                        del TICKETS[t]
                TICKETS[ticket] = (name, now + 30)
            return {'ticket': ticket}
        return None

    def iso_upload(self, kind, name, length):
        try:
            folder = iso_precheck(kind, name, length)
        except (OSError, ValueError) as exc:
            self.close_connection = True
            return self.reply(409, str(exc))
        folder.parent.mkdir(mode=0o700, exist_ok=True)
        folder.mkdir(mode=0o700, exist_ok=True)
        trusted(folder)
        final, tmp = folder / name, folder / (name + '.part')
        done = 0
        try:
            with open(tmp, 'xb') as f:
                while done < length:
                    chunk = self.rfile.read(min(1 << 20, length - done))
                    if not chunk:
                        raise OSError('Upload interrupted')
                    f.write(chunk)
                    done += len(chunk)
                f.flush()
                os.fsync(f.fileno())
            os.replace(tmp, final)
        except OSError as exc:
            tmp.unlink(missing_ok=True)
            self.close_connection = True
            return self.reply(400, str(exc))
        log('ISO uploaded', kind, name, length)
        self.json(200, {'ok': True})


class Server(ThreadingHTTPServer):
    daemon_threads = True

    def get_request(self):
        sock, addr = super().get_request()
        sock.settimeout(30)
        return self.context.wrap_socket(sock, server_side=True, do_handshake_on_connect=False), addr


def main():
    os.umask(0o077)
    RUN.mkdir(mode=0o755, exist_ok=True)
    os.chmod(RUN, 0o755)
    SOCKETS.mkdir(mode=0o700, exist_ok=True)
    mount_ram_store()
    cleanup_stale()
    ip = lan_ip()
    srv = Server((ip, PORT), Handler)
    srv.hosts = {f'{ip}:{PORT}', f'{HOSTNAME}:{PORT}'}
    srv.hosts_list = [ip]
    srv.context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    srv.context.load_cert_chain(INSTALLER / 'cert.pem', INSTALLER / 'key.pem')
    signal.signal(signal.SIGTERM, lambda *_: threading.Thread(target=stop_all).start())
    threading.Thread(target=status_loop, daemon=True).start()
    threading.Thread(target=autostart, daemon=True).start()
    log('Valkyrie VM manager listening on', ip, PORT)
    srv.serve_forever()


if __name__ == '__main__':
    main()
