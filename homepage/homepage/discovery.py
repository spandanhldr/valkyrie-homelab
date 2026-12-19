"""Discover local HTTP(S) listeners. Never accepts remote scan targets from users."""
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
from pathlib import Path
import http.client
import ipaddress
import json
import os
import socket
import ssl
import threading
import time
import psutil

ROOT = Path(__file__).resolve().parent.parent
CONFIG_FILE = Path(os.environ.get('HOME_CONFIG', ROOT / 'config.json'))


def read_config():
    """Read and validate a complete configuration before applying it."""
    config = json.loads(CONFIG_FILE.read_text(encoding='utf-8-sig'))
    if not isinstance(config, dict):
        raise ValueError('Configuration must be a JSON object.')
    config.setdefault('lan_ip', '')
    config['dashboard_port'] = int(config['dashboard_port'])
    config['scan_interval_seconds'] = max(10, int(config['scan_interval_seconds']))
    if not 1 <= config['dashboard_port'] <= 65535:
        raise ValueError('Invalid dashboard port.')
    if not isinstance(config['title'], str) or not isinstance(config.get('lan_ip', ''), str):
        raise ValueError('title and lan_ip must be strings.')
    if not isinstance(config['links'], list) or not isinstance(config['exclude_ports'], list):
        raise ValueError('links and exclude_ports must be lists.')
    config['exclude_ports'] = [int(port) for port in config['exclude_ports']]
    if any(not 1 <= port <= 65535 for port in config['exclude_ports']):
        raise ValueError('Invalid excluded port.')
    # The HTTPS dashboard, installer, terminal and VM manager are reserved, even with local config overrides.
    config['exclude_ports'] = sorted(set(config['exclude_ports']) | {443, 9444, 9445, 9446, 9447})
    for item in config['links']:
        item.setdefault('icon','WEB')
        item.setdefault('category','Other')
        item.setdefault('scheme','http')
        item['port'] = int(item['port'])
        if not 1 <= item['port'] <= 65535 or item['scheme'] not in ('http', 'https'):
            raise ValueError('Invalid link port or scheme.')
        if any(not isinstance(item[key], str) for key in ('name', 'category', 'icon')):
            raise ValueError('Link name, category and icon must be strings.')
    if config['dashboard_port'] != 80:
        raise ValueError('The local launcher reserves port 80.')
    return config


CONFIG = read_config()  # Keep this dictionary for views.py's existing import.
PORT = CONFIG['dashboard_port']  # Waitress binds this port at startup.
RUNTIME = Path(os.getenv('HOME_STATE','/run/valkyrie-home/state'))
CACHE = RUNTIME / 'discovered.json'
FEED = RUNTIME / 'services.json'
LOCK = threading.Lock()
STATE = {'services': [], 'scanned_at': None, 'docker': 'Checking', 'error': None}
TLS = ssl._create_unverified_context()  # Only local discovery; browser still validates TLS.

from .address import local_ipv4s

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
            # Dual-stack listeners may accept IPv4 or only IPv6.
            targets = [selected or '::1']
        elif addr in local and (not selected or addr == selected):
            targets = [addr]
        else:
            continue  # Do not advertise localhost-only services.
        result.setdefault(port, set()).update(targets)
    return result

def docker_names():
    try:
        names, status = json.loads((RUNTIME.parent / "docker.json").read_text())[:2]
        return {int(k): v for k,v in names.items()}, status
    except (ValueError, OSError, TypeError):
        return {}, "Unavailable"


def _text(value, limit):
    return value[:limit] if isinstance(value, str) else ''


def _num(value):
    return value if isinstance(value, (int, float)) and not isinstance(value, bool) and value >= 0 else None


def container_status():
    """Containers as reported by the trusted launcher (alpine/metadata.py).
    None: Docker absent. {'available': False}: launcher too old to report containers."""
    try:
        raw = json.loads((RUNTIME.parent / "docker.json").read_text())
    except (OSError, ValueError):
        return None
    if not isinstance(raw, list) or len(raw) < 2 or raw[1] == 'CLI unavailable':
        return None
    if len(raw) < 3 or not isinstance(raw[2], list):
        return {'available': False, 'containers': []}
    containers = []
    for c in raw[2][:200]:
        if not isinstance(c, dict) or not _text(c.get('name'), 80):
            continue
        ports = [{'host': p['host'], 'guest': p['guest'], 'proto': _text(p.get('proto'), 3)}
                 for p in (c.get('ports') or [])[:12]
                 if isinstance(p, dict) and isinstance(p.get('host'), int) and isinstance(p.get('guest'), int)]
        containers.append({'name': _text(c['name'], 80), 'image': _text(c.get('image'), 120),
                           'state': _text(c.get('state'), 20) or 'unknown', 'status': _text(c.get('status'), 60),
                           'project': _text(c.get('project'), 60), 'ports': ports,
                           'cpu': _num(c.get('cpu')), 'mem': _num(c.get('mem')), 'mem_limit': _num(c.get('mem_limit'))})
    return {'available': True, 'containers': containers}

VM_STATUS = Path('/run/valkyrie-vms/status.json')


def vm_status():
    """Read-only summary written by the trusted VM manager. None when it is not installed."""
    try:
        data = json.loads(VM_STATUS.read_text())
        fresh = time.time() - float(data.get('updated', 0)) < 30
        vms = []
        for vm in data.get('vms', [])[:64]:
            net = vm.get('network') or {}
            vms.append({'name': str(vm.get('name', ''))[:40], 'state': str(vm.get('state', 'unknown'))[:20],
                        'cpus': vm.get('cpus'), 'memory': vm.get('memory'), 'cpu': vm.get('cpu'),
                        'rss': vm.get('rss'), 'started': vm.get('started'), 'accel': vm.get('accel'),
                        'storage': vm.get('storage'), 'autostart': bool(vm.get('autostart')),
                        'network': {'mode': net.get('mode'), 'ip': net.get('ip', ''),
                                    'forwards': [f for f in net.get('forwards', []) if isinstance(f, dict)][:16]}})
        return {'fresh': fresh, 'vms': vms}
    except (OSError, ValueError, TypeError, AttributeError):
        return None


def vm_names():
    """Host ports forwarded into VMs (NAT mode), so discovery can label them by VM."""
    names = {}
    for vm in (vm_status() or {}).get('vms', []):
        for f in vm['network']['forwards']:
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
        conn.request('HEAD', '/', headers={'User-Agent': 'Local-Homepage/1.0', 'Connection': 'close'})
        response = conn.getresponse()
        return 100 <= response.status <= 599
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
        records = json.loads(CACHE.read_text(encoding='utf-8'))
        return {x['port']: x for x in records if type(x['port']) is int
                and 1 <= x['port'] <= 65535 and x['scheme'] in ('http','https')
                and all(isinstance(x[k], str) for k in ('name','category','icon'))}
    except (OSError, ValueError, KeyError, TypeError):
        return {}


def write_json(path, value):
    text = json.dumps(value, sort_keys=True)
    if path.is_file() and path.read_text() == text:
        return
    tmp = path.with_suffix('.tmp')
    tmp.write_text(text, encoding='utf-8')
    tmp.replace(path)


def publish():
    write_json(FEED, dict(STATE, title=CONFIG['title']))


def scan():
    discovered = load_cache()
    publish()
    while True:
        config_error = None
        try:
            candidate = read_config()
            # Reject a non-local scan target before replacing the valid config.
            selected = candidate.get('lan_ip', '').strip()
            if selected and selected not in local_ipv4s():
                raise ValueError('Configured lan_ip is not assigned to this computer.')
            with LOCK:
                CONFIG.update(candidate)
        except (OSError, ValueError, KeyError, TypeError, AttributeError, OverflowError) as exc:
            config_error = 'Invalid config.json; using last valid configuration.'
            print('Config reload error:', repr(exc), flush=True)

        with LOCK:
            config = dict(CONFIG)
        # Exclusions take precedence over both configured and discovered links.
        excluded = set(config['exclude_ports']) | {PORT}
        known = {item['port']: item for item in config['links']
                 if item['port'] not in excluded}
        try:
            ports = listeners(config, excluded)
            names, docker = docker_names()
            vm_ports = vm_names()
            # Docker may publish through NAT without a userspace listening socket.
            for p in names:
                if p not in excluded:
                    ports.setdefault(p, set()).add(config.get('lan_ip') or '127.0.0.1')
            with ThreadPoolExecutor(max_workers=12) as pool:
                results = dict(zip(ports, pool.map(lambda p: detect(p, ports[p], known), ports)))
            # Remove cached exclusions and configured links before rendering.
            discovered = {p: item for p, item in discovered.items()
                          if p not in excluded and p not in known}
            for port, scheme in results.items():
                if not scheme or port in known or port in excluded:
                    continue
                name = names.get(port)
                previous = discovered.get(port, {})
                if port in vm_ports:
                    discovered[port] = {'name': vm_ports[port], 'port': port, 'scheme': scheme, 'category': 'Virtual machines', 'icon': 'VM'}
                    continue
                discovered[port] = {'name': name or previous.get('name') or f'Web service {port}', 'port': port, 'scheme': scheme, 'category': 'Discovered', 'icon': 'WEB'}
            items = []
            for p, item in {**known, **discovered}.items():
                scheme = results.get(p)
                status = 'online' if scheme else ('unverified' if p in ports else 'offline')
                items.append({**item, 'scheme': scheme or item['scheme'], 'status': status, 'source': 'configured' if p in known else 'discovered'})
            items.sort(key=lambda x: (x['status'] != 'online', x['category'], x['name'].lower()))
            error = config_error
            try:
                if discovered or CACHE.exists():
                    write_json(CACHE, list(discovered.values()))
            except (OSError, UnicodeError):
                message = 'USB cache unavailable. New discoveries are held in RAM.'
                error = ' '.join(filter(None, (error, message)))
            with LOCK:
                STATE.update(services=items, scanned_at=datetime.now(timezone.utc).isoformat(), docker=docker, error=error)
        except Exception as exc:
            with LOCK:
                STATE['error'] = ' '.join(filter(None, (config_error, f'Scan failed: {type(exc).__name__}. Check console and permissions.')))
            print('Discovery error:', repr(exc), flush=True)
        publish()
        # Notice edits during long scan intervals. A partial save keeps the last valid links.
        def stamp():
            try:
                return CONFIG_FILE.stat().st_mtime_ns
            except OSError:
                return None
        last = stamp()
        for _ in range(config['scan_interval_seconds']):
            time.sleep(1)
            if stamp() != last:
                break
