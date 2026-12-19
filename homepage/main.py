"""Serve the Django frontend on the socket the launcher bound (loopback port 80)."""
import os
import socket
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from homepage.wsgi import application
from waitress import serve

if __name__ == '__main__':
    listener = socket.socket(fileno=int(os.environ['HOME_FD']))
    serve(application, sockets=[listener], threads=4, max_request_body_size=8192,
          max_request_header_size=16384, channel_timeout=30)
