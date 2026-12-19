import json, os, shutil, subprocess

def docker_names():
    exe = shutil.which('docker')
    if not exe:
        return {}, 'CLI unavailable'
    try:
        options = {'capture_output': True, 'text': True, 'timeout': 5, 'check': True}
        base = [exe, '-H', 'unix:///var/run/docker.sock']
        ids = subprocess.run(base + ['ps', '-q'], **options).stdout.split()
        if not ids:
            return {}, 'Available · no running containers'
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
        return names, 'Available'
    except (OSError, subprocess.SubprocessError, ValueError, KeyError):
        return {}, 'Unavailable · using local listener discovery'

