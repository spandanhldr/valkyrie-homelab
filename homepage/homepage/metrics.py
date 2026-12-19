"""Read-only host resource metrics for the overview page.

Only aggregate numbers leave this module: no process names, command lines,
interface addresses or device serials are exposed to the browser.
"""
import os
import threading
import time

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


def system():
    """Return a JSON-serialisable snapshot. Each section degrades to None on error."""
    data = {'sampled_at': time.time()}
    try:
        load = os.getloadavg() if hasattr(os, 'getloadavg') else (0.0, 0.0, 0.0)
        data['cpu'] = {'percent': round(psutil.cpu_percent(interval=None), 1),
                       'cores': psutil.cpu_count() or 1,
                       'load': [round(x, 2) for x in load]}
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
        data['uptime'] = int(time.time() - psutil.boot_time())
    except Exception:
        data['uptime'] = None
    return data


# Prime the delta-based counters so the first request already has real values.
try:
    psutil.cpu_percent(interval=None)
    _network()
except Exception:
    pass
