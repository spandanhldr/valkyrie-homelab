from .discovery import FEED, vm_status, container_status
import json
import re
import socket
from pathlib import Path
from django.http import JsonResponse
from django.shortcuts import render
from django.views.decorators.http import require_safe



def snapshot():
    try:
        return json.loads(FEED.read_text())
    except (OSError, ValueError):
        return dict(title='Valkyrie', services=[], docker='Checking', scanned_at=None,
                    error='Waiting for discovery.')

REPO_RE = re.compile(r'[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}')


def repository():
    """GitHub owner/name of the fork this release was built from (written by CI)."""
    try:
        repo = json.loads((Path(__file__).resolve().parents[1] / 'release.json').read_text()).get('repository', '')
    except (OSError, ValueError, AttributeError):
        return ''
    return repo if isinstance(repo, str) and REPO_RE.fullmatch(repo) else ''


@require_safe
def index(request):
    name = socket.gethostname().split('.')[0].lower()
    return render(request, 'index.html', {'title':snapshot()['title'], 'hostname':name.upper(),
                                          'host':name + '.local', 'repo':repository()})

@require_safe
def services(request):
    from .metrics import system
    data = snapshot()
    # Live host metrics ride on the existing endpoint, so the HTTPS portal allowlist needs no change.
    data['system'] = system()
    data['vms'] = vm_status()
    data['containers'] = container_status()
    response = JsonResponse(data)
    response['Cache-Control'] = 'no-store'
    return response


@require_safe
def deployments(request):
    from .deployments import history
    response = JsonResponse(history())
    response['Cache-Control'] = 'no-store'
    return response
