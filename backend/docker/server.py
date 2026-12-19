"""Private Compose installer. Authenticate installation using the local Alpine account."""
import http.client
import socket
import hmac
import secrets
import sys
import time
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


MOUNTS = {'usb':Path('/media/usb'), 'ssd':Path('/mnt/ssd')}
PROJECT = re.compile('[a-z0-9][a-z0-9_-]{0,62}')
AUTH_LOCK = threading.Lock()
FAILURES = []
SESSION = None
POWER_PENDING = False
AGENT_POWER_ENABLED = Path('/etc/valkyrie-agent/power-enabled')
AGENT_SOCKET = '/run/valkyrie-agent/agent.sock'
POWER_COMMANDS = {'reboot': '/sbin/reboot', 'poweroff': '/sbin/poweroff'}


def authenticate(password):
    if not password or len(password)>512 or any(c in password for c in (0,10,13)):
        return False
    if not AUTH_LOCK.acquire(False):
        return False
    try:
        now = time.monotonic()
        FAILURES[:] = [t for t in FAILURES if t > now-60]
        if len(FAILURES) >= 5:
            return False
        result = subprocess.run([sys.executable,'-IB',ROOT/'auth.py'],
            input=password+b'\n',stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,
            timeout=12, start_new_session=True)
        if result.returncode == 0:
            FAILURES.clear()
            return True
        FAILURES.append(now)
        return False
    except (OSError,subprocess.TimeoutExpired):
        return False
    finally:
        AUTH_LOCK.release()


def trusted(path):
    st = path.lstat()
    if path.is_symlink() or st.st_uid != 0 or st.st_mode & 0o022:
        raise ValueError('Expected root ownership and no group or public writes on '+str(path))


def storage(kind):
    if kind == 'ram':
        trusted(WORK)
        return WORK
    mount = MOUNTS[kind]
    allowed = {'ext4','xfs','btrfs'} if kind=='ssd' else {'vfat','ext4'}
    for line in Path('/proc/mounts').read_text().splitlines():
        dev,target,fs,options,*_ = line.split()
        if target==str(mount) and dev.startswith('/dev/') and fs in allowed and 'rw' in options.split(','):
            trusted(mount)
            if kind=='usb' and not (mount/'valkyrie.apkovl.tar.gz').is_file():
                break
            base = mount/'valkyrie-stacks'
            if base.exists():
                trusted(base)
            return base
    raise ValueError('No supported writable mount at '+str(mount))


def available():
    result = {'ram':True}
    for kind in MOUNTS:
        try:
            storage(kind)
            result[kind]=True
        except (OSError,ValueError):
            result[kind]=False
    return result


def deploy(project, kind, content=None, auto=False):
    try:
        base = storage(kind)
        folder = base/project
        if content is not None:
            for other, online in available().items():
                if other != kind and online and (storage(other)/project/'compose.yaml').exists():
                    raise ValueError('Project already saved on '+other+'. Choose another name or the original storage.')
            base.mkdir(mode=0o700,exist_ok=True)
            trusted(base)
            folder.mkdir(mode=0o700,exist_ok=True)
        trusted(base)
        trusted(folder)
        saved = folder/'compose.yaml'
        marker = folder/'.restore'
        tmp = folder/'upload.tmp.yaml'
        if content is None:
            trusted(saved)
            trusted(marker)
            if not saved.is_file() or not marker.is_file():
                raise ValueError('Invalid restore files')
            path = saved.name
        else:
            if saved.exists():
                trusted(saved)
            tmp.unlink(missing_ok=True)
            with tmp.open('xb') as f:
                f.write(content)
                f.flush()
                os.fsync(f.fileno())
            path = tmp.name
        update(f'Project directory: {folder}\n')
        for index, (phase, args) in enumerate(STEPS):
            update(f'\n[{index+1}/3] {phase}\n', phase=phase, done=index)
            if storage(kind) != base:
                raise ValueError('Storage changed during deployment')
            if index==1:
                if content is None:
                    update('Using local images when available. Missing images will be pulled at startup.\n')
                    continue
                marker.unlink(missing_ok=True)
                tmp.replace(saved)
                path = saved.name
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
        if content is not None:
            if auto and kind!='ram':
                marker.touch(exist_ok=False)
                update('Restore at boot enabled.\n')
        update('\nServices are running.\n', phase='Installed', done=3)
    except Exception as exc:
        update(f'\nInstaller error: {exc}\n', phase='Failed')
    finally:
        if content is not None and 'tmp' in locals() and base.exists():
            try:
                tmp.unlink(missing_ok=True)
            except OSError:
                pass


def install(*args):
    try:
        deploy(*args)
    finally:
        update(running=False)


def restore():
    try:
        for kind in MOUNTS:
            try:
                base = storage(kind)
                if not base.is_dir():
                    continue
                for folder in sorted(base.iterdir()):
                    if PROJECT.fullmatch(folder.name) and (folder/'.restore').is_file():
                        update(project=folder.name,done=0,phase='Restoring')
                        deploy(folder.name,kind)
            except (OSError,ValueError) as exc:
                update(str(exc)+'\n')
    finally:
        update(running=False)


class UnixPowerHTTP(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(AGENT_SOCKET)


def agent_power(action):
    """Call a fixed root-only endpoint; never fall back after an agent failure."""
    conn = UnixPowerHTTP('localhost', timeout=18)
    try:
        conn.request('POST', '/internal/power', body=action.encode('ascii'))
        response = conn.getresponse()
        if response.status != 202 or json.loads(response.read(4097)).get('ok') is not True:
            raise OSError('Agent did not confirm power action')
    except (ValueError, AttributeError, http.client.HTTPException) as exc:
        raise OSError('Invalid agent response') from exc
    finally:
        conn.close()


def request_power(action):
    """Run only a normal OpenRC/BusyBox host power action. Never pass user text to a shell."""
    global POWER_PENDING
    if action not in POWER_COMMANDS:
        return 400, b'Invalid power action.'
    with LOCK:
        if STATE['running'] or POWER_PENDING:
            return 409, b'Wait for the current installation, restore or power action to finish.'
        POWER_PENDING = True
    try:
        if AGENT_POWER_ENABLED.is_file():
            agent_power(action)
        else:
            subprocess.run([POWER_COMMANDS[action]], stdin=subprocess.DEVNULL,
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                           timeout=15, check=True)
    except (OSError, subprocess.SubprocessError) as exc:
        print('Power action failed:', action, type(exc).__name__, file=sys.stderr, flush=True)
        with LOCK:
            POWER_PENDING = False
        return 500, b'Power command could not be confirmed. Check the service log and server.'
    return 202, (b'Reboot requested. Reconnect when Valkyrie is back online.' if action=='reboot'
                 else b'Power-off requested. Valkyrie will go offline.')


class Handler(BaseHTTPRequestHandler):
    def handle(self):
        try:
            super().handle()
        except (ssl.SSLError, ConnectionError, TimeoutError):
            pass

    def log_message(self, *args):
        pass

    def reply(self, status, body, mime='text/plain', *, embedded=False):
        self.send_response(status)
        self.send_header('Content-Type', mime+'; charset=utf-8')
        self.send_header('Cache-Control', 'no-store')
        self.send_header('X-Content-Type-Options', 'nosniff')
        # Only the explicit installer panel may be framed, and only by the local HTTPS dashboard.
        ancestors = "https://valkyrie.local https://192.168.1.100" if embedded else "'none'"
        self.send_header('Content-Security-Policy', "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors "+ancestors+"; base-uri 'none'; form-action 'none'")
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == '/storage':
            return self.reply(200,json.dumps(available()).encode(),'application/json')
        if self.path in ('/power/reboot','/power/poweroff'):
            return self.reply(200,(ROOT/'power.html').read_bytes(),'text/html')
        if self.path == '/embedded':
            if self.headers.get('Host','') not in self.server.hosts:
                return self.reply(403,b'Use the configured Valkyrie address.')
            page = (ROOT/'index.html').read_bytes().replace(b'<html lang="en">',b'<html lang="en" class="embedded">',1)
            return self.reply(200,page,'text/html',embedded=True)
        if self.path != '/':
            return self.reply(404,b'Unknown path')
        self.reply(200,(ROOT/'index.html').read_bytes(),'text/html')

    def do_POST(self):
        host = self.headers.get('Host','')
        if host not in self.server.hosts or self.headers.get('Origin') != 'https://'+host:
            return self.reply(403,b'Use the configured Valkyrie address.')
        global SESSION
        power = re.fullmatch('/power/(reboot|poweroff)',self.path)
        if power:
            length = self.headers.get('Content-Length','')
            if not re.fullmatch('[0-9]{1,3}',length) or not 1 < int(length) <= 513:
                return self.reply(400,b'Enter the Alpine administrator password.')
            body = self.rfile.read(int(length))
            if len(body)!=int(length) or not body.endswith(b'\n') or not authenticate(body[:-1]):
                return self.reply(401,b'Incorrect or unavailable Alpine password. Try again later.')
            del body
            status, message = request_power(power[1])
            return self.reply(status,message)
        if self.path == '/status':
            token = self.headers.get('Authorization','')
            session = SESSION
            if not session or time.monotonic()>session[1] or not hmac.compare_digest(token.encode(), ('Bearer '+session[0]).encode()):
                return self.reply(401,b'Use View latest output to sign in again.')
            with LOCK:
                data = json.dumps(STATE).encode()
            return self.reply(200,data,'application/json')
        match = re.fullmatch('/install/(ram|usb|ssd)/(0|1)/([a-z0-9][a-z0-9_-]{0,62})',self.path)
        if not match and self.path != '/watch':
            return self.reply(400,b'Invalid project or storage.')
        length = self.headers.get('Content-Length','')
        if not re.fullmatch('[0-9]{1,6}',length) or not 0 < int(length) <= 262657:
            return self.reply(413,b'Upload one YAML file up to 256 KiB.')
        body = self.rfile.read(int(length))
        password, sep, content = body.partition(b'\n')
        if not sep or len(body)!=int(length) or (match and (not content.strip() or len(content)>262144)):
            return self.reply(400,b'Incomplete or invalid upload.')
        del body
        if not authenticate(password):
            return self.reply(401,b'Check the bubun password. After five failures wait one minute.')
        del password
        ticket = secrets.token_urlsafe(32)
        if match:
            kind,auto,project = match.groups()
            if not available()[kind] or (kind=='ram' and auto=='1'):
                return self.reply(409,b'Storage unavailable. Refresh and check the mount.')
            with LOCK:
                busy = STATE['running'] or POWER_PENDING
                if not busy:
                    STATE.update(project=project,phase='Starting',done=0,running=True,output='')
            if busy:
                return self.reply(409,b'Another installation, restore or power action is running.')
            threading.Thread(target=install,args=(project,kind,content,auto=='1'),daemon=True).start()
        SESSION = (ticket,time.monotonic()+3600)
        self.reply(202,json.dumps({'watch':ticket}).encode(),'application/json')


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
    srv.context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    srv.context.load_cert_chain(ROOT/'cert.pem',ROOT/'key.pem')
    update(running=True)
    threading.Thread(target=restore,daemon=True).start()
    srv.serve_forever()

