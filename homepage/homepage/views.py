"""Django is the frontend only: it renders pages. All data comes from the Backend API
through the signed-in HTTPS gateway (/__valkyrie/api/v1/...)."""
import json
import re
import socket
from pathlib import Path

from django.http import HttpResponse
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
