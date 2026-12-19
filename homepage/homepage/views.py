from .discovery import FEED, vm_status, container_status
from . import apps as appstore
import hmac
import json
import os
import re
import socket
from pathlib import Path
from django.http import JsonResponse
from django.shortcuts import render
from django.views.decorators.csrf import csrf_exempt
from django.views.decorators.http import require_safe, require_POST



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
    data['apps'], _ = appstore.build(data.get('services', []), data['containers'])
    data['editable'] = bool(EDIT_TOKEN)
    response = JsonResponse(data)
    response['Cache-Control'] = 'no-store'
    return response


@require_safe
def deployments(request):
    from .deployments import history
    response = JsonResponse(history())
    response['Cache-Control'] = 'no-store'
    return response


# Set by the trusted launcher only when the dashboard sits behind the signed-in HTTPS portal.
# The portal adds it to the requests it forwards, so nothing else on the host can edit apps.
EDIT_TOKEN = os.environ.get('HOME_EDIT_TOKEN', '')


def _json(data, status=200):
    response = JsonResponse(data, status=status)
    response['Cache-Control'] = 'no-store'
    return response


@require_safe
def logos(request):
    """Logo images (data: URLs) by id; fetched only when the page sees a new id."""
    data = snapshot()
    _, found = appstore.build(data.get('services', []), container_status())
    return _json({'logos': found})


@require_safe
def icons(request):
    if not EDIT_TOKEN:
        return _json({'error': 'Editing is available on the signed-in HTTPS dashboard.'}, 403)
    query = request.GET.get('q', '')[:40]
    return _json({'icons': appstore.search(query), 'library': bool(appstore.icon_index())})


@csrf_exempt
@require_POST
def edit_app(request):
    if not EDIT_TOKEN or not hmac.compare_digest(request.headers.get('X-Valkyrie-Edit', ''), EDIT_TOKEN):
        return _json({'error': 'Editing is available on the signed-in HTTPS dashboard.'}, 403)
    if request.content_type != 'application/json':
        return _json({'error': 'Expected JSON.'}, 415)
    try:
        body = json.loads(request.body)
        if not isinstance(body, dict):
            raise ValueError('Expected an object.')
        appstore.update(body)
    except (ValueError, TypeError) as exc:
        return _json({'error': str(exc) or 'Invalid request.'}, 400)
    except OSError:
        return _json({'error': 'Could not save the change.'}, 500)
    return _json({'ok': True})
