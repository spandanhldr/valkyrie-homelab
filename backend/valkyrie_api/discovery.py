"""Discover local HTTP(S) listeners. Never accepts remote scan targets from users.

Runs inside the unprivileged API. Listening sockets come from /proc (psutil); container
names and published ports come from the system agent's sanitized Docker inventory.
VMs with their own LAN address (routed or bridged cards): the ports listening inside the
guest come from the QEMU guest agent (through the system agent); without a guest agent the
VM's address is swept slowly in the background. Each port is then asked whether it serves a
web page. VM addresses come from the agent's VM inventory, never from a request.
"""
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import http.client
import ipaddress
import json
import re
import socket
import ssl
import threading
import time

import psutil

from . import settings
from .address import local_ipv4s

# The HTTPS dashboard and legacy service ports are never shown as apps.
RESERVED = {80, 443, 9444, 9445, 9446, 9447}
DEFAULTS = {'title': 'Valkyrie', 'scan_interval_seconds': 30, 'lan_ip': '', 'links': [], 'exclude_ports': [], 'vm_sweep': True}
SWEEP_EVERY = 30 * 60  # seconds between full sweeps of a VM without a guest agent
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
    if not all(isinstance(config[k], list) for k in ('links', 'exclude_ports')):
        raise ValueError('links and exclude_ports must be lists.')
    if not isinstance(config['vm_sweep'], bool):
        raise ValueError('vm_sweep must be true or false.')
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


def vm_lan_addresses(vms):
    """LAN IPv4 address -> VM name for running VMs reachable on the LAN by their own address:
    routed cards, and addresses the guest reports that are not behind NAT or internal-only."""
    return {ip: name for ip, (name, _) in vm_lan_targets(vms).items()}


def vm_lan_targets(vms):
    """LAN IPv4 address -> (VM name, listening ports from the guest agent or None)."""
    found = {}
    for vm in (vms or {}).get('vms', []):
        if vm.get('state') != 'running' or not isinstance(vm.get('name'), str):
            continue
        nics = [n for n in vm.get('nics') or [] if isinstance(n, dict)]
        hidden = {n.get('ip') for n in nics if n.get('mode') in ('nat', 'internal')}
        lan = [n.get('ip') for n in nics if n.get('mode') == 'routed' and n.get('ip')]
        if any(n.get('mode') in ('bridge', 'routed') for n in nics):
            lan += [ip for ip in vm.get('ips') or [] if isinstance(ip, str) and ip not in hidden]
        for ip in lan:
            try:
                a = ipaddress.IPv4Address(ip)
            except ValueError:
                continue
            if a.is_private and not (a.is_loopback or a.is_link_local or a.is_multicast or a.is_unspecified):
                # The guest agent's list of listening ports; while its first answer is pending: none yet.
                ports = vm.get('listening')
                if isinstance(ports, list):
                    ports = sorted({p for p in ports if type(p) is int and 1 <= p <= 65535})
                elif vm.get('listening_state') == 'pending':
                    ports = []
                else:
                    ports = None
                found.setdefault(str(a), (vm['name'], ports))
    return found


SWEEPS = {}  # ip -> {'started': time, 'done': time or None, 'open': set of ports}
SWEEP_LOCK = threading.Lock()


def sweep(ip):
    """Find open TCP ports of a VM without a guest agent: all 65535, paced, in the background."""
    found = set()
    with ThreadPoolExecutor(max_workers=64) as pool:
        for start in range(1, 65536, 4096):
            batch = range(start, min(start + 4096, 65536))
            found.update(p for p, ok in zip(batch, pool.map(lambda p: is_open(ip, p, 0.3), batch)) if ok)
    with SWEEP_LOCK:
        SWEEPS[ip].update(done=time.time(), open=found)


def swept_ports(ip, enabled):
    """Open ports from the last sweep of this address; starts a sweep when due."""
    now = time.time()
    with SWEEP_LOCK:
        st = SWEEPS.get(ip)
        due = enabled and (st is None or (st['done'] and now - st['done'] > SWEEP_EVERY))
        if due:
            SWEEPS[ip] = {'started': now, 'done': None, 'open': st['open'] if st else set()}
            threading.Thread(target=sweep, args=(ip,), daemon=True).start()
        return sorted(SWEEPS[ip]['open']) if ip in SWEEPS else []


def is_open(target, port, timeout=0.5):
    try:
        with socket.create_connection((target, port), timeout=timeout):
            return True
    except OSError:
        return False


TITLE = re.compile(rb'<title[^>]*>([^<]{1,120})</title>', re.I)


def web_page(target, port, scheme):
    """(is a web app, page title). GET / without following redirects: an answer below 400,
    or 401/403 (a sign-in), is a web app; 404 and other errors are services that only
    speak HTTP (Windows remote management, APIs), not something to open in a browser."""
    conn = None
    try:
        cls = http.client.HTTPSConnection if scheme == 'https' else http.client.HTTPConnection
        conn = cls(target, port, timeout=1.5, **({'context': TLS} if scheme == 'https' else {}))
        conn.request('GET', '/', headers={'User-Agent': 'Valkyrie-Discovery/2.0', 'Connection': 'close'})
        res = conn.getresponse()
        if not (res.status < 400 or res.status in (401, 403)):
            return False, ''
        if res.status != 200:  # "302 Found", "401 Unauthorized"…: not the app's name
            return True, ''
        m = TITLE.search(res.read(32768))
        title = ' '.join(m.group(1).decode('utf-8', 'replace').split()) if m else ''
        return True, ''.join(c for c in title if c.isprintable())[:40]
    except (OSError, http.client.HTTPException, ValueError):
        return False, ''
    finally:
        if conn:
            conn.close()


def vm_app(ip, port, known):
    """(scheme, title) of a web app on this VM port, or None."""
    preferred = known.get('scheme', 'http')
    for scheme in (preferred, 'https' if preferred == 'http' else 'http'):
        ok, title = web_page(ip, port, scheme)
        if ok:
            return scheme, title
    return None


def scan_vms(targets, discovered, excluded, pool, sweep_enabled=True):
    """Ask each port open in a VM whether it serves a web app: {"ip:port": (scheme, title)}."""
    pairs = []
    for ip, (_, listening) in targets.items():
        ports = listening if listening is not None else swept_ports(ip, sweep_enabled)
        pairs += [(ip, p) for p in ports if p not in excluded]
    now = time.time()
    # A port that is not a web app (file sharing, remote desktop…) is asked again after 10 minutes.
    pairs = [x for x in pairs if NOT_WEB.get(x, 0) < now]
    found = pool.map(lambda x: vm_app(x[0], x[1], discovered.get(f'{x[0]}:{x[1]}', {})), pairs)
    out = {}
    for pair, r in zip(pairs, found):
        if r:
            out[f'{pair[0]}:{pair[1]}'] = r
        elif f'{pair[0]}:{pair[1]}' not in discovered:  # a known app that stopped stays checked
            NOT_WEB[pair] = now + 600
    return out


NOT_WEB = {}  # (ip, port) -> time until which it is not asked again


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
        out = {}
        for x in records:
            if not (type(x['port']) is int and 1 <= x['port'] <= 65535 and x['scheme'] in ('http', 'https')
                    and all(isinstance(x[k], str) for k in ('name', 'category', 'icon'))):
                continue
            if 'host' in x:  # an app inside a VM, at the VM's own LAN address
                try:
                    ipaddress.IPv4Address(x['host'])
                except ValueError:
                    continue
                if not isinstance(x.get('vm'), str):
                    continue
                out[f"{x['host']}:{x['port']}"] = x
            else:
                out[x['port']] = x
        return out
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
    targets = vm_lan_targets(vms)
    vm_lan = {ip: name for ip, (name, _) in targets.items()}
    with ThreadPoolExecutor(max_workers=24) as pool:
        results = dict(zip(ports, pool.map(lambda p: detect(p, ports[p], known), ports)))
        vm_found = scan_vms(targets, discovered, excluded - RESERVED, pool, config['vm_sweep'])  # the reserved ports are this server's own
    vm_results = {k: scheme for k, (scheme, _) in vm_found.items()}
    titles = {k: title for k, (_, title) in vm_found.items()}
    discovered = {p: item for p, item in discovered.items() if p not in excluded and p not in known}
    # Forget a found app once it is offline and nothing owns its port any more (its container
    # or VM port forward was removed). Without an answer from Docker or libvirt, keep them.
    def owned(port, item):
        if isinstance(port, str):  # inside a VM: kept while a VM still has that address
            if vms is None:
                return True
            mine = {ip for vm in vms.get('vms', []) for ip in [n.get('ip') for n in vm.get('nics') or [] if isinstance(n, dict)] + list(vm.get('ips') or [])
                    if vm.get('name') == item.get('vm')}
            return item['host'] in mine or (port in vm_results)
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
    for key, scheme in vm_results.items():
        ip, port = key.rsplit(':', 1)
        previous = discovered.get(key, {})
        # Named after the page title ("qBittorrent WebUI") when first found; kept after that.
        name = previous.get('name') if previous.get('title_checked') else (titles.get(key) or f'{vm_lan[ip]} · port {port}')
        discovered[key] = {'name': name, 'port': int(port), 'host': ip, 'vm': vm_lan[ip], 'scheme': scheme,
                           'category': 'Virtual machines', 'icon': 'VM', 'title_checked': True}
    results.update(vm_results)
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
