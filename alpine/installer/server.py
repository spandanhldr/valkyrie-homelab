"""Private Compose installer. Treat the access key as root access."""
import hmac
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import signal
import ssl
import subprocess
import threading

ROOT = Path(__file__).resolve().parent
WORK = Path('/run/valkyrie-install')
LOCK = threading.Lock()
STATE = dict(project='', phase='Ready', done=0, running=False, output='')
STEPS = [('Validate', ['config', '--quiet']),
         ('Pull images', ['pull', '--ignore-buildable']),
         ('Start services', ['up', '-d', '--wait', '--wait-timeout', '120'])]
DOCKER = '/usr/bin/docker'


def update(line='', **values):
    with LOCK:
        STATE.update(values)
        if line:
            STATE['output'] = (STATE['output'] + line)[-65536:]


def install(project, content):
    try:
        folder = WORK / project
        folder.mkdir(mode=0o700, exist_ok=True)
        tmp = folder / 'upload.tmp.yaml'
        tmp.write_bytes(content)
        for index, (phase, args) in enumerate(STEPS):
            update(f'\n[{index+1}/3] {phase}\n', phase=phase, done=index)
            if index == 1:
                tmp.replace(folder / 'compose.yaml')
            path = 'upload.tmp.yaml' if index == 0 else 'compose.yaml'
            cmd = [DOCKER, 'compose', '--ansi', 'never', '--progress', 'plain',
                   '-p', project, '-f', path, *args]
            with subprocess.Popen(cmd, cwd=folder, stdin=subprocess.DEVNULL,
                                  stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                  env={'PATH':'/usr/local/bin:/usr/bin:/bin', 'HOME':'/root'},
                                  start_new_session=True) as proc:
                timer = threading.Timer(1800, os.killpg, (proc.pid, signal.SIGKILL))
                timer.start()
                try:
                    while chunk := proc.stdout.read1(4096):
                        update(chunk.decode('utf-8', 'replace'))
                    code = proc.wait()
                finally:
                    timer.cancel()
                if code:
                    update(f'\n{phase} exited with code {code}.\n', phase=phase+' failed')
                    return
        update('\nServices are running.\n', phase='Installed', done=3)
    except Exception as exc:
        update(f'\nInstaller error: {exc}\n', phase='Failed')
    finally:
        update(running=False)


class Handler(BaseHTTPRequestHandler):
    def handle(self):
        try:
            super().handle()
        except (ssl.SSLError, ConnectionError, TimeoutError):
            pass

    def log_message(self, *args):
        pass

    def reply(self, status, body, mime='text/plain'):
        self.send_response(status)
        self.send_header('Content-Type', mime+'; charset=utf-8')
        self.send_header('Cache-Control', 'no-store')
        self.send_header('X-Content-Type-Options', 'nosniff')
        self.send_header('Content-Security-Policy', "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path != '/':
            return self.reply(404,b'Unknown path')
        self.reply(200,(ROOT/'index.html').read_bytes(),'text/html')

    def do_POST(self):
        host = self.headers.get('Host','')
        if host not in self.server.hosts or self.headers.get('Origin') != 'https://'+host:
            return self.reply(403,b'Use the configured Valkyrie address.')
        auth = self.headers.get('Authorization','').encode()
        if not hmac.compare_digest(auth, self.server.auth):
            return self.reply(401,b'Check your installer key.')
        if self.path == '/status':
            with LOCK:
                data = json.dumps(STATE).encode()
            return self.reply(200,data,'application/json')
        match = re.fullmatch('/install/([a-z0-9][a-z0-9_-]{0,62})',self.path)
        if not match:
            return self.reply(400,b'Invalid project name.')
        length = self.headers.get('Content-Length','')
        if not re.fullmatch('[0-9]{1,6}',length) or not 0 < int(length) <= 262144:
            return self.reply(413,b'Upload one YAML file up to 256 KiB.')
        content = self.rfile.read(int(length))
        if len(content) != int(length) or not content.strip():
            return self.reply(400,b'Incomplete or empty upload.')
        project = match[1]
        with LOCK:
            busy = STATE['running']
            if not busy:
                STATE.update(project=project,phase='Starting',done=0,running=True,output='')
        if busy:
            return self.reply(409,b'Another installation is running.')
        threading.Thread(target=install,args=(project,content),daemon=True).start()
        self.reply(202,b'Accepted')


class Server(ThreadingHTTPServer):
    def get_request(self):
        sock, addr = super().get_request()
        sock.settimeout(15)
        return self.context.wrap_socket(sock, server_side=True, do_handshake_on_connect=False), addr


if __name__ == '__main__':
    os.umask(0o077)
    WORK.mkdir(mode=0o700,exist_ok=True)
    ip = (ROOT/'ip').read_text().strip()
    srv = Server((ip,9444), Handler)
    srv.hosts = {ip+':9444','valkyrie.local:9444'}
    srv.auth = b'Bearer '+(ROOT/'token').read_bytes().strip()
    if len(srv.auth) < 39:
        raise ValueError('Missing installer key')
    srv.context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    srv.context.load_cert_chain(ROOT/'cert.pem',ROOT/'key.pem')
    srv.serve_forever()
