from .discovery import FEED
import json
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

@require_safe
def index(request):
    return render(request, 'index.html', {'title':snapshot()['title'], 'hostname':socket.gethostname().upper()})

@require_safe
def services(request):
    from .metrics import system
    data = snapshot()
    # Live host metrics ride on the existing endpoint, so the HTTPS portal allowlist needs no change.
    data['system'] = system()
    response = JsonResponse(data)
    response['Cache-Control'] = 'no-store'
    return response


@require_safe
def deployments(request):
    from .deployments import history
    response = JsonResponse(history())
    response['Cache-Control'] = 'no-store'
    return response
