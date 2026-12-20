from pathlib import Path
import socket
import secrets

BASE_DIR = Path(__file__).resolve().parent.parent
SECRET_KEY = secrets.token_urlsafe(50)  # No sessions or signed persistent data in this app.
DEBUG = False
import os
# This server's name (the gateway sends Host: <name>.local). VALKYRIE_HOSTNAME is only for
# tests; on the server it is the machine's hostname, set by setup-alpine.
name = (os.environ.get('VALKYRIE_HOSTNAME') or socket.gethostname()).split('.')[0].lower()
# Django is reached only through the signed-in HTTPS gateway on loopback.
ALLOWED_HOSTS = ['localhost', '127.0.0.1', '[::1]', name + '.local']
ROOT_URLCONF = 'homepage.urls'
WSGI_APPLICATION = 'homepage.wsgi.application'
INSTALLED_APPS = []
MIDDLEWARE = ['django.middleware.security.SecurityMiddleware', 'django.middleware.common.CommonMiddleware']
TEMPLATES = [{'BACKEND': 'django.template.backends.django.DjangoTemplates', 'DIRS': [BASE_DIR / 'templates'], 'APP_DIRS': False}]
SECURE_CONTENT_TYPE_NOSNIFF = True
SECURE_REFERRER_POLICY = 'no-referrer'
USE_TZ = True

from ipaddress import ip_address
from django.http import HttpResponseForbidden

def loopback_only(get_response):
    def middleware(request):
        if not ip_address(request.META['REMOTE_ADDR']).is_loopback:
            return HttpResponseForbidden()
        return get_response(request)
    return middleware

MIDDLEWARE.insert(0,'homepage.settings.loopback_only')
