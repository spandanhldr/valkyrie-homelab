"""Apps shown on the overview: built from what is actually running, plus your edits.

* One card per container (or VM, or bare listener), grouped from the discovered ports.
* Logos are matched automatically from the open-source homarr-labs/dashboard-icons
  collection (fetched server-side and cached; the browser only ever sees data: URLs).
* Edits (name, category, logo, which port/path opens, hidden) are stored in apps.json in
  the runtime state folder; the trusted launcher saves that file to the boot USB.
"""
import base64
import hashlib
import json
import re
import threading
import time
import urllib.request

from . import discovery, settings

CDN = 'https://cdn.jsdelivr.net/gh/homarr-labs/dashboard-icons'
SLUG = re.compile(r'[a-z0-9][a-z0-9-]{0,80}')
KEY = re.compile(r'(c|vm|port):[A-Za-z0-9_.-]{1,90}')
DATA_URI = re.compile(r'data:image/(png|jpeg|webp|svg\+xml);base64,([A-Za-z0-9+/=]+)')
MAX_ICON = 200 * 1024          # decoded bytes per logo
MAX_STORE = 4 * 1024 * 1024    # whole apps.json
INDEX_TTL = 24 * 3600
SUFFIXES = ('-ce', '-ee', '-oss', '-server', '-web', '-app', '-community', '-docker', '-official')
LOCK = threading.Lock()
FETCH = threading.Lock()


def state_dir():
    return settings.STATE


def store_path():
    return state_dir() / 'apps.json'


# -------------------------------------------------------------- your edits ---
def load_custom():
    try:
        data = json.loads(store_path().read_text())
        apps = data.get('apps', {})
        return {k: v for k, v in apps.items() if KEY.fullmatch(k) and isinstance(v, dict)}
    except (OSError, ValueError, AttributeError):
        return {}


def save_custom(apps):
    text = json.dumps({'version': 1, 'apps': apps}, sort_keys=True)
    if len(text) > MAX_STORE:
        raise ValueError('Too many custom logos stored. Remove some uploaded logos first.')
    path = store_path()
    tmp = path.with_suffix('.tmp')
    tmp.write_text(text)
    tmp.replace(path)


# ------------------------------------------------------------ icon library ---
def _get(url, limit):
    req = urllib.request.Request(url, headers={'User-Agent': 'Valkyrie-Homepage/1.0'})
    with urllib.request.urlopen(req, timeout=8) as r:
        if r.status != 200:
            raise OSError(f'HTTP {r.status}')
        data = r.read(limit + 1)
        if len(data) > limit:
            raise OSError('Too large')
        return data, r.headers.get('Content-Type', '')


def icon_index():
    """slug -> (base format, aliases). Cached in RAM for a day; empty when offline."""
    path = state_dir() / 'icon-index.json'
    try:
        if time.time() - path.stat().st_mtime < INDEX_TTL:
            return json.loads(path.read_text())
    except (OSError, ValueError):
        pass
    with FETCH:
        try:
            if time.time() - path.stat().st_mtime < INDEX_TTL:
                return json.loads(path.read_text())
        except (OSError, ValueError):
            pass
        try:
            raw, _ = _get(CDN + '/metadata.json', 8 * 1024 * 1024)
            meta = json.loads(raw)
            index = {slug: [v.get('base', 'svg'), [a.lower() for a in v.get('aliases', []) if isinstance(a, str)][:10]]
                     for slug, v in meta.items() if SLUG.fullmatch(slug) and isinstance(v, dict)}
            tmp = path.with_suffix('.tmp')
            tmp.write_text(json.dumps(index))
            tmp.replace(path)
            return index
        except (OSError, ValueError, AttributeError):
            try:                      # keep using a stale index rather than nothing
                return json.loads(path.read_text())
            except (OSError, ValueError):
                return {}


def fetch_icon(slug):
    """data: URL for a library icon, cached in RAM. None if unknown or offline."""
    if not SLUG.fullmatch(slug or ''):
        return None
    cache = state_dir() / 'icons'
    hit = cache / (slug + '.txt')
    try:
        cache.mkdir(exist_ok=True)
        if hit.is_file():
            return hit.read_text() or None
    except OSError:
        return None
    entry = icon_index().get(slug)
    if not entry:
        return None
    fmt = 'svg' if entry[0] == 'svg' else 'png'
    try:
        data, _ = _get(f'{CDN}/{fmt}/{slug}.{fmt}', MAX_ICON)
    except OSError:
        return None
    mime = 'image/svg+xml' if fmt == 'svg' else 'image/png'
    if fmt == 'png' and not data.startswith(b'\x89PNG'):
        return None
    if fmt == 'svg' and b'<svg' not in data[:2048].lower():
        return None
    uri = f'data:{mime};base64,' + base64.b64encode(data).decode()
    try:
        hit.write_text(uri)
    except OSError:
        pass
    return uri


def candidates(image, name):
    """Possible icon slugs for a container: from its image, then from its name."""
    out = []
    image = (image or '').split('@')[0]
    repo = image.rsplit(':', 1)[0] if ':' in image.rsplit('/', 1)[-1] else image
    parts = [p for p in repo.lower().split('/') if p]
    words = [] if '·' in (name or '') or (name or '').lower().startswith('web service') else (name or '').lower().split()[:1]
    words = [w for w in words if len(w) >= 3]
    # A page title like "qBittorrent WebUI" or "Plex - Home": its first word is a good guess too.
    for word in [parts[-1] if parts else '', (name or '').lower()] + (parts[-2:-1] if len(parts) > 1 else []) + words[:1]:
        word = re.sub(r'[^a-z0-9-]+', '-', word).strip('-')
        if not word:
            continue
        out.append(word)
        for suffix in SUFFIXES:
            if word.endswith(suffix):
                out.append(word[:-len(suffix)])
        out.append(word.replace('-', ''))
    seen = []
    for c in out:
        if c and c not in seen:
            seen.append(c)
    return seen


_ALIASES = {'id': None, 'map': {}}


def _alias_map(index):
    if _ALIASES['id'] is not index:
        aliases = {}
        for slug, (_, names) in index.items():
            for a in names:
                aliases.setdefault(a, slug)
        _ALIASES.update(id=index, map=aliases)
    return _ALIASES['map']


def guess_slug(image, name, index=None):
    index = icon_index() if index is None else index
    if not index:
        return None
    aliases = _alias_map(index)
    for c in candidates(image, name):
        if c in index:
            return c
        if c in aliases:
            return aliases[c]
    return None


def search(query, limit=12):
    q = re.sub(r'[^a-z0-9 -]+', '', (query or '').lower()).strip()
    if not q:
        return []
    index = icon_index()
    scored = []
    for slug, (_, aliases) in index.items():
        text = slug + ' ' + ' '.join(aliases)
        if q in text:
            scored.append((0 if slug == q else 1 if slug.startswith(q) else 2, len(slug), slug))
    results = []
    for _, _, slug in sorted(scored)[:limit]:
        uri = fetch_icon(slug)
        if uri:
            results.append({'slug': slug, 'logo': uri})
    return results


# ------------------------------------------------------------------- apps ---
# Proper spelling for popular self-hosted apps whose container names are lower case.
KNOWN = {'n8n': 'n8n', 'qbittorrent': 'qBittorrent', 'pihole': 'Pi-hole', 'pi-hole': 'Pi-hole',
         'adguardhome': 'AdGuard Home', 'adguard': 'AdGuard Home', 'homeassistant': 'Home Assistant',
         'home-assistant': 'Home Assistant', 'nextcloud': 'Nextcloud', 'jellyfin': 'Jellyfin', 'plex': 'Plex',
         'sonarr': 'Sonarr', 'radarr': 'Radarr', 'prowlarr': 'Prowlarr', 'lidarr': 'Lidarr', 'bazarr': 'Bazarr',
         'jellyseerr': 'Jellyseerr', 'overseerr': 'Overseerr', 'portainer': 'Portainer', 'grafana': 'Grafana',
         'prometheus': 'Prometheus', 'uptime-kuma': 'Uptime Kuma', 'uptimekuma': 'Uptime Kuma',
         'vaultwarden': 'Vaultwarden', 'immich': 'Immich', 'immich-server': 'Immich', 'nginx-proxy-manager': 'Nginx Proxy Manager',
         'npm': 'Nginx Proxy Manager', 'syncthing': 'Syncthing', 'gitea': 'Gitea', 'code-server': 'code-server',
         'transmission': 'Transmission', 'filebrowser': 'File Browser', 'kafka-ui': 'Kafka UI', 'pgadmin': 'pgAdmin',
         'airflow-webserver': 'Airflow', 'airflow': 'Airflow', 'minio': 'MinIO', 'mealie': 'Mealie', 'paperless': 'Paperless-ngx',
         'paperless-ngx': 'Paperless-ngx', 'photoprism': 'PhotoPrism', 'navidrome': 'Navidrome', 'traefik': 'Traefik'}


def pretty(name):
    known = KNOWN.get((name or '').lower())
    if known:
        return known
    name = re.sub(r'[-_]+', ' ', name or '').strip()
    return name[:1].upper() + name[1:] if name else 'App'


def logo_id(uri):
    return hashlib.sha256(uri.encode()).hexdigest()[:16]


def build(services, containers=None, vms=None):
    """Group discovered listeners into one card per container/VM/port and apply edits."""
    names = discovery.container_ports(containers)
    vm_ports = {}
    for vm in (vms or {}).get('vms', []):
        for f in (vm.get('network') or {}).get('forwards', []):
            if f.get('proto') == 'tcp' and isinstance(f.get('host'), int):
                vm_ports[f['host']] = vm['name']
    images = {c['name']: c for c in (containers or {}).get('containers', [])} if containers else {}
    custom = load_custom()
    groups = {}
    for s in services:
        port = s['port']
        if s.get('host') and s.get('vm'):  # an app inside a VM at the VM's own LAN address: a card per app
            key, label, category, kind = f"vm:{s['vm']}.{port}", s['name'], 'Virtual machines', 'vm'
        elif port in names:
            key, label, category, kind = 'c:' + names[port], names[port], 'Containers', 'container'
            info = images.get(names[port])
            if info and info.get('project'):
                category = pretty(info['project'])
        elif port in vm_ports:
            key, label, category, kind = 'vm:' + vm_ports[port], vm_ports[port], 'Virtual machines', 'vm'
        elif s.get('source') == 'configured':
            key, label, category, kind = 'port:' + str(port), s['name'], s.get('category') or 'Links', 'link'
        else:
            key, label, category, kind = 'port:' + str(port), s['name'], 'Discovered', 'listener'
        if not KEY.fullmatch(key[:94]):
            key = 'port:' + str(port) if not s.get('host') else 'port:' + s['host'] + '-' + str(port)
        shown = label if s.get('host') else pretty(label)  # a page title keeps its own spelling
        app = groups.setdefault(key, {'key': key, 'name': shown, 'detected_name': shown,
                                      'category': category, 'kind': kind, 'ports': [], 'status': 'offline',
                                      'source': s.get('source', 'discovered'), 'icon': s.get('icon', 'WEB'),
                                      'image': (images.get(label) or {}).get('image', '')})
        app['ports'].append({'port': port, 'scheme': s['scheme'], 'status': s['status'], **({'host': s['host']} if s.get('host') else {})})
        rank = {'online': 2, 'unverified': 1, 'offline': 0}
        if rank.get(s['status'], 0) > rank.get(app['status'], 0):
            app['status'] = s['status']
    apps, logos = [], {}
    for key, app in groups.items():
        app['ports'].sort(key=lambda p: ({'online': 0, 'unverified': 1}.get(p['status'], 2), p['port']))
        edit = custom.get(key, {})
        primary = app['ports'][0]
        chosen = next((p for p in app['ports'] if p['port'] == edit.get('port')), primary)
        app.update(detected_category=app['category'], icon_slug=edit.get('icon_slug', ''),
                   name=edit.get('title') or app['name'], category=edit.get('category') or app['category'],
                   port=chosen['port'], host=chosen.get('host', ''), vm=next((x['vm'] for x in services if x.get('host') and x.get('vm') and f"vm:{x['vm']}.{x['port']}" == key), ''), scheme=edit.get('scheme') or chosen['scheme'], path=edit.get('path') or '/',
                   hidden=bool(edit.get('hidden')), edited=bool(edit), icon_mode=edit.get('icon_mode', 'auto'))
        words = app['name'].split()
        app['icon'] = (''.join(w[0] for w in words[:2]) if len(words) > 1 else app['name'][:2]).upper() or 'AP'
        uri = None
        if app['icon_mode'] in ('library', 'upload'):
            uri = edit.get('icon_data')
        elif app['icon_mode'] == 'auto':
            slug = edit.get('auto_slug') if 'auto_slug' in edit else guess_slug(app['image'], app['detected_name'].lower(), _cached_index())
            app['auto_slug'] = slug
            uri = _cached_icon(slug) if slug else None
        if uri:
            lid = logo_id(uri)
            logos[lid] = uri
            app['logo'] = lid
        apps.append(app)
    apps.sort(key=lambda a: (a['status'] == 'offline', a['category'].lower(), a['name'].lower()))
    return apps, logos


_INDEX = {'mtime': None, 'data': {}}


def _cached_index():
    """Index only if already cached: building the services list must never wait on the network."""
    path = state_dir() / 'icon-index.json'
    try:
        mtime = path.stat().st_mtime_ns
        if time.time() - mtime / 1e9 > INDEX_TTL:
            _background(icon_index)
        if _INDEX['mtime'] != mtime:
            _INDEX.update(mtime=mtime, data=json.loads(path.read_text()))
        return _INDEX['data']
    except (OSError, ValueError):
        _background(icon_index)
        return {}


_RUNNING = set()


def _background(fn, *args):
    """At most one download of each kind in flight."""
    key = (fn.__name__,) + args
    with LOCK:
        if key in _RUNNING:
            return
        _RUNNING.add(key)

    def run():
        try:
            fn(*args)
        finally:
            _RUNNING.discard(key)
    threading.Thread(target=run, daemon=True).start()


def _cached_icon(slug):
    hit = state_dir() / 'icons' / (slug + '.txt')
    if hit.is_file():
        return hit.read_text() or None
    if time.time() - _MISSES.get(slug, 0) > 600:   # retry a failed download every 10 minutes
        _MISSES[slug] = time.time()
        _background(fetch_icon, slug)
    return None


_MISSES = {}


# ------------------------------------------------------------------ edits ---
def remove(key, containers, vms):
    """Forget an app that is not running any more, with the changes made to its card."""
    if not isinstance(key, str) or not KEY.fullmatch(key):
        raise ValueError('Unknown app.')
    app = next((a for a in build(discovery.snapshot()['services'], containers, vms)[0] if a['key'] == key), None)
    if not app:
        raise ValueError('That app is not in the list any more.')
    if app['source'] == 'configured':
        raise ValueError('This is a link you added. Remove it under Apps → Settings.')
    if app['status'] != 'offline':
        raise ValueError('This app is running. Stop or delete it first, or hide its card.')
    custom = load_custom()
    if custom.pop(key, None) is not None:
        save_custom(custom)
    discovery.forget(app['ports'])


def update(data):
    key = str(data.get('key', ''))
    if not KEY.fullmatch(key):
        raise ValueError('Unknown app.')
    apps = load_custom()
    if data.get('reset'):
        apps.pop(key, None)
        save_custom(apps)
        return
    edit = {}
    title = str(data.get('title', '')).strip()
    category = str(data.get('category', '')).strip()
    if len(title) > 40 or len(category) > 30 or any(ord(c) < 32 for c in title + category):
        raise ValueError('Name: up to 40 characters, category: up to 30.')
    if title:
        edit['title'] = title
    if category:
        edit['category'] = category
    port = data.get('port')
    if port not in (None, ''):
        if not isinstance(port, int) or not 1 <= port <= 65535:
            raise ValueError('Invalid port.')
        edit['port'] = port
    scheme = data.get('scheme') or ''
    if scheme:
        if scheme not in ('http', 'https'):
            raise ValueError('Scheme must be http or https.')
        edit['scheme'] = scheme
    path = str(data.get('path') or '').strip()
    if path and path != '/':
        if not re.fullmatch(r"/[A-Za-z0-9._~!$&'()*+,;=:@%/?#-]{0,200}", path) or path.startswith('//'):
            raise ValueError('Path must start with / (for example /web or /admin).')
        edit['path'] = path
    if data.get('hidden'):
        edit['hidden'] = True
    mode = data.get('icon_mode', 'auto')
    if mode not in ('auto', 'library', 'upload', 'none'):
        raise ValueError('Unknown logo option.')
    edit['icon_mode'] = mode
    if mode == 'library':
        uri = fetch_icon(str(data.get('slug', '')))
        if not uri:
            raise ValueError('That logo could not be downloaded. Check the server has internet access.')
        edit['icon_data'], edit['icon_slug'] = uri, data['slug']
    elif mode == 'upload':
        uri = str(data.get('icon_data', ''))
        m = DATA_URI.fullmatch(uri)
        if not m:
            raise ValueError('Upload a PNG, JPEG, WebP or SVG image.')
        raw = base64.b64decode(m.group(2), validate=True)
        if len(raw) > MAX_ICON:
            raise ValueError('Logos must be under 200 KB.')
        if m.group(1) == 'png' and not raw.startswith(b'\x89PNG'):
            raise ValueError('That file is not a PNG image.')
        if m.group(1) == 'svg+xml' and b'<svg' not in raw[:4096].lower():
            raise ValueError('That file is not an SVG image.')
        edit['icon_data'] = uri
    if edit == {'icon_mode': 'auto'}:
        apps.pop(key, None)
    else:
        apps[key] = edit
    save_custom(apps)
