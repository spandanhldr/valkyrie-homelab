"""Discover local HTTP(S) listeners. Never accepts remote scan targets from users.

Runs inside the unprivileged API. Listening sockets come from /proc (psutil); container
names and published ports come from the system agent's sanitized Docker inventory.
"""
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import http.client
import json
import ssl
import threading

import psutil

from . import settings
from .address import local_ipv4s

# The HTTPS dashboard and legacy service ports are never shown as apps.
RESERVED = {80, 443, 9444, 9445, 9446, 9447}
DEFAULTS = {'title': 'Valkyrie', 'scan_interval_seconds': 30, 'lan_ip': '', 'links': [], 'exclude_ports': []}
LOCK = threading.Lock()
STATE = {'services': [], 'scanned_at': None, 'error': None, 'title': DEFAULTS['title']}
TLS = ssl._create_unverified_context()  # Only local discovery; the browser still validates TLS.


def cache_file():
    return settings.STATE / 'discovered.json'


def read_config():
    """First readable, valid config file wins; otherwise defaults."""
    for path in settings.CONFIG_FILES:
        try:
            raw = json.loads(path.read_text(encoding='utf-8-sig'))
        except (OSError, ValueError):
            continue
        try:
            return validate(raw)
        except (ValueError, KeyError, TypeError):
            continue
    return validate(dict(DEFAULTS))


def validate(raw):
    if not isinstance(raw, dict):
        raise ValueError('Configuration must be a JSON object.')
    config = {**DEFAULTS, **{k: raw[k] for k in DEFAULTS if k in raw}}
    if not isinstance(config['title'], str) or not isinstance(config['lan_ip'], str):
        raise ValueError('title and lan_ip must be strings.')
    config['title'] = config['title'][:80] or 'Valkyrie'
    config['scan_interval_seconds'] = max(10, int(config['scan_interval_seconds']))
    if not isinstance(config['links'], list) or not isinstance(config['exclude_ports'], list):
        raise ValueError('links and exclude_ports must be lists.')
    config['exclude_ports'] = sorted({int(p) for p in config['exclude_ports'] if 1 <= int(p) <= 65535} | RESERVED)
    links = []
    for item in config['links'][:100]:
        item = {'icon': 'WEB', 'category': 'Other', 'scheme': 'http', **item}
        item['port'] = int(item['port'])
        if not 1 <= item['port'] <= 65535 or item['scheme'] not in ('http', 'https'):
            raise ValueError('Invalid link port or scheme.')
        if any(not isinstance(item[k], str) for k in ('name', 'category', 'icon')):
            raise ValueError('Link name, category and icon must be strings.')
        links.append({k: item[k] for k in ('name', 'port', 'scheme', 'category', 'icon')})
    config['links'] = links
    return config


def listeners(config, excluded):
    local = local_ipv4s()
    selected = config.get('lan_ip', '').strip()
    if selected and selected not in local:
        raise ValueError('Configured lan_ip is not assigned to this computer.')
    result = {}
    for c in psutil.net_connections(kind='tcp'):
        if c.status != psutil.CONN_LISTEN or not c.laddr:
            continue
        addr, port = c.laddr.ip, c.laddr.port
        if port in excluded:
            continue
        if addr == '0.0.0.0':
            targets = [selected or '127.0.0.1']
        elif addr == '::':
            targets = [selected or '::1']
        elif addr in local and (not selected or addr == selected):
            targets = [addr]
        else:
            continue  # Do not advertise localhost-only services.
        result.setdefault(port, set()).update(targets)
    return result


def container_ports(docker, running_only=True):
    """Host TCP port -> container name, for ports published on the LAN."""
    names = {}
    for c in (docker or {}).get('containers', []):
        if running_only and c.get('state') != 'running':
            continue
        for p in c.get('ports', []):
            if p.get('proto') == 'tcp' and not p.get('local'):
                names[p['host']] = c['name']
    return names


def vm_ports(vms):
    names = {}
    for vm in (vms or {}).get('vms', []):
        for f in (vm.get('network') or {}).get('forwards', []):
            if f.get('proto') == 'tcp' and isinstance(f.get('host'), int):
                names[f['host']] = f"{vm['name']} · port {f.get('guest')}"
    return names


def probe(target, port, scheme):
    conn = None
    try:
        if scheme == 'https':
            conn = http.client.HTTPSConnection(target, port, timeout=0.65, context=TLS)
        else:
            conn = http.client.HTTPConnection(target, port, timeout=0.65)
        # HEAD is read-only and avoids downloading bodies. Never follow redirects.
        conn.request('HEAD', '/', headers={'User-Agent': 'Valkyrie-Discovery/2.0', 'Connection': 'close'})
        return 100 <= conn.getresponse().status <= 599
    except (OSError, http.client.HTTPException, ValueError):
        return False
    finally:
        if conn:
            conn.close()


def detect(port, targets, known):
    preferred = known.get(port, {}).get('scheme', 'https' if port in (443, 8443, 9443) else 'http')
    for target in sorted(targets, key=lambda x: (':' in x, x)):
        for scheme in (preferred, 'https' if preferred == 'http' else 'http'):
            if probe(target, port, scheme):
                return scheme
    return None


def load_cache():
    try:
        records = json.loads(cache_file().read_text(encoding='utf-8'))
        return {x['port']: x for x in records if type(x['port']) is int
                and 1 <= x['port'] <= 65535 and x['scheme'] in ('http', 'https')
                and all(isinstance(x[k], str) for k in ('name', 'category', 'icon'))}
    except (OSError, ValueError, KeyError, TypeError):
        return {}


def write_json(path, value):
    text = json.dumps(value, sort_keys=True)
    try:
        if path.read_text() == text:
            return
    except OSError:
        pass
    tmp = path.with_suffix('.tmp')
    tmp.write_text(text, encoding='utf-8')
    tmp.replace(path)


def scan_once(discovered, docker, vms):
    """One discovery pass. Returns the updated discovered-port cache."""
    config = read_config()
    excluded = set(config['exclude_ports'])
    known = {item['port']: item for item in config['links'] if item['port'] not in excluded}
    ports = listeners(config, excluded)
    names, vm_names = container_ports(docker), vm_ports(vms)
    # Docker may publish through NAT without a userspace listening socket.
    for p in names:
        if p not in excluded:
            ports.setdefault(p, set()).add(config.get('lan_ip') or '127.0.0.1')
    with ThreadPoolExecutor(max_workers=12) as pool:
        results = dict(zip(ports, pool.map(lambda p: detect(p, ports[p], known), ports)))
    discovered = {p: item for p, item in discovered.items() if p not in excluded and p not in known}
    # Forget a found app once it is offline and nothing owns its port any more (its container
    # or VM port forward was removed). Without an answer from Docker or libvirt, keep them.
    def owned(port, item):
        if port in ports:
            return True  # something still listens: status decides, not ownership
        if item.get('category') == 'Virtual machines':
            return vms is None or port in vm_names
        if (docker or {}).get('available') is not True:
            return True
        return port in container_ports(docker, running_only=False) or port in vm_names
    discovered = {p: item for p, item in discovered.items() if owned(p, item)}
    for port, scheme in results.items():
        if not scheme or port in known or port in excluded:
            continue
        previous = discovered.get(port, {})
        if port in vm_names:
            discovered[port] = {'name': vm_names[port], 'port': port, 'scheme': scheme, 'category': 'Virtual machines', 'icon': 'VM'}
        else:
            discovered[port] = {'name': names.get(port) or previous.get('name') or f'Web service {port}', 'port': port,
                                'scheme': scheme, 'category': 'Discovered', 'icon': 'WEB'}
    items = []
    for p, item in {**known, **discovered}.items():
        scheme = results.get(p)
        status = 'online' if scheme else ('unverified' if p in ports else 'offline')
        items.append({**item, 'scheme': scheme or item['scheme'], 'status': status,
                      'source': 'configured' if p in known else 'discovered'})
    items.sort(key=lambda x: (x['status'] != 'online', x['category'], x['name'].lower()))
    error = None
    try:
        if discovered or cache_file().exists():
            write_json(cache_file(), list(discovered.values()))
    except (OSError, UnicodeError):
        error = 'Could not save discovered apps. New discoveries are held in memory.'
    with LOCK:
        STATE.update(services=items, scanned_at=datetime.now(timezone.utc).isoformat(), error=error, title=config['title'])
    return discovered, config['scan_interval_seconds']


def run(stop, inventory, vm_status):
    """Background loop. inventory() and vm_status() return the agent's latest data."""
    discovered = load_cache()
    while not stop.is_set():
        interval = 30
        try:
            discovered, interval = scan_once(discovered, inventory(), vm_status())
        except Exception as exc:  # keep scanning; report the failure on the dashboard
            with LOCK:
                STATE['error'] = f'Scan failed: {type(exc).__name__}.'
        stop.wait(interval)


def snapshot():
    with LOCK:
        return dict(STATE, services=list(STATE['services']))
