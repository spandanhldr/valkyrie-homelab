"""Read-only host resource metrics for the overview page.

Only aggregate numbers leave this module: no process names, command lines,
interface addresses or device serials are exposed to the browser.
"""
import os
import re
import shutil
import subprocess
import threading
import time
from pathlib import Path

import psutil

# Virtual interfaces would double-count traffic that also crosses the physical NIC.
VIRTUAL_PREFIXES = ('lo', 'veth', 'docker', 'br-', 'virbr', 'tun', 'tap', 'wg')
# Pseudo and RAM-backed filesystems are not "storage" on this diskless host.
SKIP_FSTYPES = {'tmpfs', 'devtmpfs', 'squashfs', 'overlay', 'proc', 'sysfs', 'devpts',
                'cgroup', 'cgroup2', 'iso9660', 'ramfs', 'nsfs', 'autofs'}
MAX_MOUNTS = 6

_lock = threading.Lock()
_last_net = None  # (monotonic time, rx bytes, tx bytes)


def _network():
    global _last_net
    counters = psutil.net_io_counters(pernic=True) or {}
    rx = tx = 0
    for name, c in counters.items():
        if name.startswith(VIRTUAL_PREFIXES):
            continue
        rx += c.bytes_recv
        tx += c.bytes_sent
    now = time.monotonic()
    with _lock:
        previous, _last_net = _last_net, (now, rx, tx)
    rx_rate = tx_rate = 0.0
    if previous:
        elapsed = now - previous[0]
        if elapsed > 0.2:
            # Counters reset when an interface goes away; never report negative rates.
            rx_rate = max(0, rx - previous[1]) / elapsed
            tx_rate = max(0, tx - previous[2]) / elapsed
    return {'rx_rate': round(rx_rate), 'tx_rate': round(tx_rate), 'rx_total': rx, 'tx_total': tx}


def _storage():
    mounts, seen = [], set()
    try:
        partitions = psutil.disk_partitions(all=False)
    except OSError:
        partitions = []
    for p in partitions:
        if p.fstype in SKIP_FSTYPES or p.device in seen or p.mountpoint.startswith(('/proc', '/sys', '/dev', '/run')):
            continue
        try:
            usage = psutil.disk_usage(p.mountpoint)
        except (OSError, PermissionError):
            continue
        if usage.total <= 0:
            continue
        seen.add(p.device)
        mounts.append({'mount': p.mountpoint, 'fstype': p.fstype, 'used': usage.used,
                       'total': usage.total, 'percent': round(usage.percent, 1)})
    mounts.sort(key=lambda m: m['total'], reverse=True)
    mounts = mounts[:MAX_MOUNTS]
    used = sum(m['used'] for m in mounts)
    total = sum(m['total'] for m in mounts)
    return {'percent': round(used * 100 / total, 1) if total else 0.0,
            'used': used, 'total': total, 'mounts': mounts}


# ------------------------------------------------------------------- GPU ---
# Read from world-readable sysfs files so the unprivileged homepage needs no
# extra permissions. NVIDIA is read through nvidia-smi when it is installed.
DRM = Path('/sys/class/drm')
VENDORS = {'0x8086': 'Intel', '0x1002': 'AMD', '0x10de': 'NVIDIA'}
_rc6 = {}  # card -> (monotonic time, rc6 residency ms) for Intel busy estimate


def _read(path, cast=str):
    try:
        return cast(Path(path).read_text().strip())
    except (OSError, ValueError):
        return None


def _hwmon(device):
    """Temperature (C) and power (W) from the card's hwmon, when exposed."""
    temp = power = None
    for mon in sorted((device / 'hwmon').glob('hwmon*')):
        t = _read(mon / 'temp1_input', int)
        if t is not None and temp is None:
            temp = round(t / 1000, 1)
        for name in ('power1_average', 'power1_input'):
            w = _read(mon / name, int)
            if w is not None and power is None:
                power = round(w / 1e6, 1)
    return temp, power


def _amd(card, device, gpu):
    gpu['util'] = _read(device / 'gpu_busy_percent', int)
    gpu['vram_used'] = _read(device / 'mem_info_vram_used', int)
    gpu['vram_total'] = _read(device / 'mem_info_vram_total', int)
    sclk = _read(device / 'pp_dpm_sclk') or ''
    levels = [int(m.group(1)) for m in re.finditer(r'(\d+)\s*Mhz', sclk, re.I)]
    current = re.search(r'(\d+)\s*Mhz\s*\*', sclk, re.I)
    if current:
        gpu['freq'] = int(current.group(1))
    if levels:
        gpu['freq_max'] = max(levels)


def _intel(card, device, gpu):
    gpu['freq'] = _read(card / 'gt_act_freq_mhz', int) or _read(card / 'gt_cur_freq_mhz', int)
    gpu['freq_max'] = _read(card / 'gt_RP0_freq_mhz', int) or _read(card / 'gt_max_freq_mhz', int)
    # Busy % = share of time the GPU was NOT in its RC6 sleep state since the last sample.
    rc6 = _read(card / 'power' / 'rc6_residency_ms', int)
    if rc6 is not None:
        now = time.monotonic()
        with _lock:
            previous, _rc6[card.name] = _rc6.get(card.name), (now, rc6)
        if previous and now - previous[0] > 0.2:
            idle = (rc6 - previous[1]) / ((now - previous[0]) * 1000)
            gpu['util'] = round(min(100, max(0, (1 - idle) * 100)))


def _drm_gpus():
    gpus = []
    for card in sorted(DRM.glob('card[0-9]*')):
        if not re.fullmatch(r'card\d+', card.name):
            continue  # card0-HDMI-A-1 etc. are connectors
        device = card / 'device'
        vendor = VENDORS.get(_read(device / 'vendor') or '')
        if not vendor or vendor == 'NVIDIA':
            continue
        driver = ''
        for line in (_read(device / 'uevent') or '').splitlines():
            if line.startswith('DRIVER='):
                driver = line[7:]
        gpu = {'name': {'Intel': 'Intel Graphics', 'AMD': 'AMD Radeon'}[vendor], 'vendor': vendor, 'driver': driver,
               'util': None, 'freq': None, 'freq_max': None,
               'vram_used': None, 'vram_total': None}
        (_amd if vendor == 'AMD' else _intel)(card, device, gpu)
        gpu['temp'], gpu['power'] = _hwmon(device)
        gpus.append(gpu)
    return gpus


def _nvidia():
    exe = shutil.which('nvidia-smi')
    if not exe:
        return []
    fields = 'name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw,clocks.gr,clocks.max.gr'
    try:
        out = subprocess.run([exe, '--query-gpu=' + fields, '--format=csv,noheader,nounits'],
                             capture_output=True, text=True, timeout=3, check=True).stdout
    except (OSError, subprocess.SubprocessError):
        return []
    def num(value, scale=1):
        try:
            return round(float(value) * scale, 1)
        except ValueError:
            return None  # "[N/A]"
    gpus = []
    for line in out.strip().splitlines():
        parts = [p.strip() for p in line.split(',')]
        if len(parts) != 8:
            continue
        mib = 1024 * 1024
        gpus.append({'name': parts[0].replace('NVIDIA ', '')[:60], 'vendor': 'NVIDIA', 'driver': 'nvidia', 'util': num(parts[1]),
                     'vram_used': num(parts[2], mib), 'vram_total': num(parts[3], mib),
                     'temp': num(parts[4]), 'power': num(parts[5]),
                     'freq': num(parts[6]), 'freq_max': num(parts[7])})
    return gpus


def _gpu():
    return (_drm_gpus() + _nvidia())[:4]


def _cpu_temp():
    try:
        sensors = psutil.sensors_temperatures()
    except (AttributeError, OSError):
        return None
    for name in ('coretemp', 'k10temp', 'zenpower', 'cpu_thermal', 'acpitz'):
        for entry in sensors.get(name, []):
            if entry.current:
                return round(entry.current, 1)
    return None


def system():
    """Return a JSON-serialisable snapshot. Each section degrades to None on error."""
    data = {'sampled_at': time.time()}
    try:
        load = os.getloadavg() if hasattr(os, 'getloadavg') else (0.0, 0.0, 0.0)
        data['cpu'] = {'percent': round(psutil.cpu_percent(interval=None), 1),
                       'cores': psutil.cpu_count() or 1,
                       'load': [round(x, 2) for x in load], 'temp': _cpu_temp()}
    except Exception:
        data['cpu'] = None
    try:
        vm = psutil.virtual_memory()
        data['memory'] = {'percent': round(vm.percent, 1), 'used': vm.total - vm.available,
                          'total': vm.total}
    except Exception:
        data['memory'] = None
    try:
        data['storage'] = _storage()
    except Exception:
        data['storage'] = None
    try:
        data['network'] = _network()
    except Exception:
        data['network'] = None
    try:
        data['gpu'] = _gpu()
    except Exception:
        data['gpu'] = None
    try:
        data['uptime'] = int(time.time() - psutil.boot_time())
    except Exception:
        data['uptime'] = None
    return data


# Prime the delta-based counters so the first request already has real values.
try:
    psutil.cpu_percent(interval=None)
    _network()
    _drm_gpus()
except Exception:
    pass

