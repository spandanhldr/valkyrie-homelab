from pathlib import Path
import socket
import secrets
import psutil

BASE_DIR = Path(__file__).resolve().parent.parent
SECRET_KEY = secrets.token_urlsafe(50)  # No sessions or signed persistent data in this app.
DEBUG = False
name = socket.gethostname().lower()
ALLOWED_HOSTS = ['valkyrie','valkyrie.local','localhost', '127.0.0.1', '[::1]', name, name + '.local']
from .address import local_ipv4s
ALLOWED_HOSTS.extend(local_ipv4s())
ROOT_URLCONF = 'homepage.urls'
WSGI_APPLICATION = 'homepage.wsgi.application'
INSTALLED_APPS = []
MIDDLEWARE = ['django.middleware.security.SecurityMiddleware', 'django.middleware.common.CommonMiddleware']
TEMPLATES = [{'BACKEND': 'django.template.backends.django.DjangoTemplates', 'DIRS': [BASE_DIR / 'templates'], 'APP_DIRS': False}]
SECURE_CONTENT_TYPE_NOSNIFF = True
SECURE_REFERRER_POLICY = 'no-referrer'
USE_TZ = True

from ipaddress import ip_address, ip_network
from django.http import HttpResponseForbidden

def lan_only(get_response):
    nets = [ip_network(s) for s in ('127.0.0.0/8','10.0.0.0/8','172.16.0.0/12','192.168.0.0/16')]
    def middleware(request):
        address = ip_address(request.META['REMOTE_ADDR'])
        if not any(address in net for net in nets):
            return HttpResponseForbidden()
        host = request.META.get('HTTP_HOST','').split(':')[0]
        if host not in ALLOWED_HOSTS and host in local_ipv4s():
            ALLOWED_HOSTS.append(host)
        return get_response(request)
    return middleware

MIDDLEWARE.insert(0,'homepage.settings.lan_only')
