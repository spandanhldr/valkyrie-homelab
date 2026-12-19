"""Read a bounded, allowlisted deployment history from the existing Alpine launcher."""
from datetime import datetime, timezone
import json
from pathlib import Path
import re
import zipfile

LOG = Path('/var/log/valkyrie-home.log')
STORE = Path('/media/usb/valkyrie-home')
APP = Path(__file__).resolve().parents[1]
SHA = re.compile('[0-9a-f]{40}')
EVENT = re.compile(r'(Healthy homepage|Saved on USB|Rejecting release) ([0-9a-f]{40})(?: .*|$)')


def metadata(raw):
    try:
        data = json.loads(raw)
        sha = data['source']
        actor = data['actor']
        if SHA.fullmatch(sha) and re.fullmatch(r'[\w.\[\]-]{1,80}', actor):
            return {'source': sha, 'actor': actor}
    except (ValueError, TypeError, KeyError):
        pass
    return {}


def archive(path):
    with zipfile.ZipFile(path) as z:
        sha = z.comment.decode('ascii')
        if not SHA.fullmatch(sha):
            raise ValueError('Unknown archive format')
        info = {}
        if 'release.json' in z.namelist() and z.getinfo('release.json').file_size < 1024:
            info = metadata(z.read('release.json'))
        return sha, info


def history():
    # Insertion order reflects launcher events. An old release can become healthy again.
    records = {}
    active = None
    warnings = []
    def row(sha):
        return records.setdefault(sha, dict(id=sha, status='healthy', saved=False,
                                           time=None, actor=None, source=None))
    for name in ('previous','current'):
        path = STORE / (name + '.zip')
        try:
            sha, info = archive(path)
            entry = row(sha)
            entry.update(info, saved=True, status='saved')
            # Previous.zip is rewritten during rotation. Its mtime is not its deploy time.
            if name == 'current':
                entry['time'] = datetime.fromtimestamp(path.stat().st_mtime, timezone.utc).isoformat()
                try:
                    if info and metadata((APP/'release.json').read_bytes()) == info:
                        active = sha
                except OSError:
                    pass
        except FileNotFoundError:
            continue
        except (OSError, ValueError, zipfile.BadZipFile, RuntimeError):
            warnings.append('Cannot read the '+name+' USB archive.')
    try:
        with LOG.open('rb') as f:
            f.seek(max(0, f.seek(0,2)-131072))
            lines = f.read(131072).decode('utf-8','replace').splitlines()
        for line in lines:
            match = EVENT.fullmatch(line)
            if not match:
                continue
            kind, sha = match.groups()
            entry = row(sha)
            if kind == 'Healthy homepage':
                active = sha
                entry['status'] = 'healthy'
            elif kind == 'Saved on USB':
                entry.update(saved=True,status='saved')
            else:
                entry['status'] = 'rejected'
                if active == sha:
                    active = None
            records[sha] = records.pop(sha)
    except OSError:
        warnings.append('Launcher log unavailable. Showing USB records only.')
    if active:
        records[active]['status'] = 'active'
    rows = list(reversed(records.values()))
    return {'active': active, 'records': rows[:100], 'warnings': warnings}
