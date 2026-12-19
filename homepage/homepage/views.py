"""Django is the frontend only: it renders pages. All data comes from the Backend API
through the signed-in HTTPS gateway (/__valkyrie/api/v1/...)."""
import json
import re
import socket
from pathlib import Path

from django.http import Http404, HttpResponse
from django.shortcuts import render
from django.views.decorators.http import require_safe

ROOT = Path(__file__).resolve().parents[1]
REPO_RE = re.compile(r'[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}')


def repository():
    """GitHub owner/name of the fork this release was built from (written by CI)."""
    try:
        repo = json.loads((ROOT / 'release.json').read_text()).get('repository', '')
    except (OSError, ValueError, AttributeError):
        return ''
    return repo if isinstance(repo, str) and REPO_RE.fullmatch(repo) else ''


def title():
    try:
        value = json.loads((ROOT / 'config.json').read_text(encoding='utf-8-sig')).get('title', '')
    except (OSError, ValueError, AttributeError):
        value = ''
    return value[:80] if isinstance(value, str) and value.strip() else 'Valkyrie'


@require_safe
def index(request):
    name = socket.gethostname().split('.')[0].lower()
    return render(request, 'index.html', {'title': title(), 'hostname': name.upper(),
                                          'host': name + '.local', 'repo': repository()})


@require_safe
def files_page(request):
    """The file manager document, loaded by the dashboard into a same-origin frame."""
    return HttpResponse((ROOT / 'pages' / 'files.html').read_bytes(), content_type='text/html; charset=utf-8')


@require_safe
def vms_page(request):
    """The virtual machine manager document (same-origin frame in the dashboard)."""
    return HttpResponse((ROOT / 'pages' / 'vms.html').read_bytes(), content_type='text/html; charset=utf-8')


NOVNC = Path('/usr/share/novnc')
NOVNC_PATH = re.compile(r'(?:[A-Za-z0-9_-][A-Za-z0-9_.-]{0,80}/){0,6}[A-Za-z0-9_-][A-Za-z0-9_.-]{0,80}')
NOVNC_TYPES = {'.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png',
               '.json': 'application/json', '.ico': 'image/x-icon'}


@require_safe
def novnc(request, path):
    """The browser VNC client from Alpine's novnc package (public library code, no data)."""
    if not NOVNC_PATH.fullmatch(path) or '..' in path:
        raise Http404()
    target = NOVNC / path
    kind = NOVNC_TYPES.get(target.suffix)
    try:
        real = target.resolve(strict=True)
    except OSError:
        raise Http404()
    if not kind or NOVNC.resolve() not in real.parents or not real.is_file() or real.stat().st_size > 4 << 20:
        raise Http404()
    response = HttpResponse(real.read_bytes(), content_type=kind)
    response['Cache-Control'] = 'private, max-age=3600'
    return response


STATIC = ROOT / 'static'
STATIC_TYPES = {'.js': 'text/javascript', '.css': 'text/css'}


@require_safe
def static(request, path):
    """Vendored browser libraries shipped with the release (xterm.js)."""
    if not NOVNC_PATH.fullmatch(path) or '..' in path:
        raise Http404()
    target = (STATIC / path)
    kind = STATIC_TYPES.get(target.suffix)
    try:
        real = target.resolve(strict=True)
    except OSError:
        raise Http404()
    if not kind or STATIC.resolve() not in real.parents or not real.is_file():
        raise Http404()
    response = HttpResponse(real.read_bytes(), content_type=kind)
    response['Cache-Control'] = 'private, max-age=3600'
    return response
