"""Port 80 is already bound by OpenRC's local launcher."""
import os
import socket
import sys
from pathlib import Path

sys.path.insert(0,str(Path(__file__).resolve().parent))
from homepage.wsgi import application
from homepage import discovery
from waitress import serve
import threading

if __name__ == '__main__':
    listener = socket.socket(fileno=int(os.environ['HOME_FD']))
    threading.Thread(target=discovery.scan, daemon=True).start()
    serve(application, sockets=[listener], threads=4, max_request_body_size=400000,
          max_request_header_size=16384, channel_timeout=30)
