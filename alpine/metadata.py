import json, os, re, shutil, subprocess

PORT = re.compile(r'(?:\d{1,3}(?:\.\d{1,3}){3}|\[?::\]?):(\d+)->(\d+)/(tcp|udp)')
SIZE = re.compile(r'([\d.]+)\s*([KMGT]?i?B)', re.I)
UNITS = {'b': 1, 'kb': 1e3, 'mb': 1e6, 'gb': 1e9, 'tb': 1e12, 'kib': 2**10, 'mib': 2**20, 'gib': 2**30, 'tib': 2**40}


def _size(text):
    m = SIZE.match((text or '').strip())
    return int(float(m.group(1)) * UNITS.get(m.group(2).lower(), 1)) if m else None


def _containers(base, options):
    """Summary of every container for the dashboard. Only public facts leave root: no
    environment variables, commands, mounts or labels other than the Compose project."""
    lines = subprocess.run(base + ['ps', '-a', '--no-trunc', '--format', '{{json .}}'], **options).stdout.splitlines()
    result = {}
    for line in lines[:200]:
        c = json.loads(line)
        name = c.get('Names', '').split(',')[0][:80]
        if not name:
            continue
        project = ''
        for label in c.get('Labels', '').split(','):
            if label.startswith('com.docker.compose.project='):
                project = label.split('=', 1)[1][:60]
        ports = sorted({(int(h), int(g), p) for h, g, p in PORT.findall(c.get('Ports', ''))})
        result[name] = {'name': name, 'image': c.get('Image', '')[:120], 'state': c.get('State', '')[:20],
                        'status': c.get('Status', '')[:60], 'project': project,
                        'ports': [{'host': h, 'guest': g, 'proto': p} for h, g, p in ports][:12],
                        'cpu': None, 'mem': None, 'mem_limit': None}
    running = [n for n, c in result.items() if c['state'] == 'running']
    if running:
        try:
            stats = subprocess.run(base + ['stats', '--no-stream', '--format', '{{json .}}'] + running,
                                   **dict(options, timeout=8)).stdout.splitlines()
            for line in stats:
                s = json.loads(line)
                c = result.get(s.get('Name', ''))
                if not c:
                    continue
                try:
                    c['cpu'] = round(float(s.get('CPUPerc', '').rstrip('%')), 1)
                except ValueError:
                    pass
                used, _, limit = s.get('MemUsage', '').partition('/')
                c['mem'], c['mem_limit'] = _size(used), _size(limit)
        except (OSError, subprocess.SubprocessError, ValueError):
            pass   # names and states are still useful without live usage
    return list(result.values())


def docker_names():
    exe = shutil.which('docker')
    if not exe:
        return {}, 'CLI unavailable', None
    try:
        options = {'capture_output': True, 'text': True, 'timeout': 5, 'check': True}
        base = [exe, '-H', 'unix:///var/run/docker.sock']
        try:
            containers = _containers(base, options)
        except (OSError, subprocess.SubprocessError, ValueError, KeyError):
            containers = None
        ids = subprocess.run(base + ['ps', '-q'], **options).stdout.split()
        if not ids:
            return {}, 'Available · no running containers', containers
        # Fetch only name and port metadata, not environment variables or secrets.
        fmt = '{{json .Name}}\t{{json .NetworkSettings.Ports}}'
        output = subprocess.run(base + ['inspect', '--format', fmt, *ids], **options).stdout
        names = {}
        for line in output.splitlines():
            raw_name, raw_ports = line.split('\t', 1)
            name = json.loads(raw_name).lstrip('/')
            for internal, bindings in (json.loads(raw_ports) or {}).items():
                if not internal.endswith('/tcp'):
                    continue
                for binding in bindings or []:
                    if binding['HostIp'] in ('0.0.0.0','::',''):
                        names[int(binding['HostPort'])] = name
        return names, 'Available', containers
    except (OSError, subprocess.SubprocessError, ValueError, KeyError):
        return {}, 'Unavailable · using local listener discovery', None
