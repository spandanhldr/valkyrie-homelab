"""Valkyrie file manager on port 9447.

Trusted service installed only by alpine/install.sh (component "files"), never by homepage
CI/CD. Privilege separation:

* The process starts as root only to bind the port, load the installer's TLS key and fork a
  tiny root helper whose single job is checking the Alpine password with PAM.
* The web server then drops to the admin user (like an SFTP login) for good. Every file
  operation runs with that user's permissions and is additionally confined to its home folder.

The current homepage release supplies only a sandboxed workspace document, read after the
privilege drop. The installed shell keeps authentication, tokens and API calls outside that frame.
A correct password unlocks a random 30-minute token held in memory. Downloads use single-use
30-second tickets because a browser download cannot send an Authorization header.
"""
import hmac
import json
import mimetypes
import os
import pwd
import re
import secrets
import shutil
import signal
import ssl
import stat
import struct
import subprocess
import sys
import threading
import time
import zipfile
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, quote

ROOT_DIR = Path(__file__).resolve().parent
INSTALLER = Path('/etc/valkyrie-install')
ADMIN = 'bubun'
HOSTNAME = 'valkyrie.local'
PORT = 9447
MAX_UPLOAD = 64 * 2**30
WORKSPACE = Path('/run/valkyrie-home/app/files-ui.html')
WORKSPACE_LIMIT = 512 * 1024
WORKSPACE_MARKER = b'<!-- valkyrie-files-workspace:v1 -->'
PREVIEW_LIMIT = 1 << 20
RESERVE = 256 * 2**20          # keep free for the host (home is usually RAM)

LOCK = threading.Lock()
TOKENS = {}
TICKETS = {}
AUTH = {}                      # pipe to the root password helper
PAGE = {}                      # trusted shell and recovery page only, read while still root
BAD_NAME = re.compile(r'[\x00-\x1f/\\]')


def log(*args):
    print(time.strftime('%Y-%m-%d %H:%M:%S'), *args, file=sys.stderr, flush=True)


# ------------------------------------------------------------- root helper ---
def password_helper(requests, replies):
    """Runs as root. Reads length-prefixed passwords, answers 1/0. Rate-limited itself, so a
    compromised web process cannot brute-force faster than 5 tries a minute."""
    failures = []
    while True:
        head = os.read(requests, 2)
        if len(head) < 2:
            os._exit(0)
        n = struct.unpack('!H', head)[0]
        password = b''
        while len(password) < n:
            chunk = os.read(requests, n - len(password))
            if not chunk:
                os._exit(0)
            password += chunk
        now = time.monotonic()
        failures[:] = [t for t in failures if t > now - 60]
        ok = False
        if len(failures) < 5 and 0 < n <= 512 and not any(c in password for c in (0, 10, 13)):
            try:
                ok = subprocess.run([sys.executable, '-IB', str(INSTALLER / 'auth.py')], input=password + b'\n',
                                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=12).returncode == 0
            except (OSError, subprocess.TimeoutExpired):
                ok = False
            if not ok:
                failures.append(now)
        os.write(replies, b'1' if ok else b'0')


def check_password(password):
    with AUTH['lock']:
        os.write(AUTH['w'], struct.pack('!H', len(password)) + password)
        return os.read(AUTH['r'], 1) == b'1'


def token_ok(header):
    token = header[7:] if header.startswith('Bearer ') else ''
    now = time.monotonic()
    with LOCK:
        for t, exp in list(TOKENS.items()):
            if exp < now:
                del TOKENS[t]
        return bool(token) and any(hmac.compare_digest(token, t) for t in TOKENS)


# ------------------------------------------------------------------- paths ---
def home():
    return Path(os.path.realpath(pwd.getpwnam(ADMIN).pw_dir))


def parts(rel):
    rel = str(rel or '').strip('/')
    if not rel:
        return []
    items = rel.split('/')
    for p in items:
        if p in ('', '.', '..') or BAD_NAME.search(p) or len(p) > 255:
            raise ValueError('Invalid path')
    return items


def resolve(rel, must_exist=True):
    """Absolute path for a home-relative path; never escapes home (symlinks included)."""
    root = home()
    path = root.joinpath(*parts(rel))
    real = Path(os.path.realpath(path))
    if real != root and root not in real.parents:
        raise ValueError('That location is outside your home folder.')
    if must_exist and not os.path.lexists(path):
        raise ValueError('Not found: ' + (rel or '/'))
    return path


def name_ok(name):
    name = str(name or '')
    if name in ('', '.', '..') or BAD_NAME.search(name) or len(name) > 255:
        raise ValueError('Names cannot be empty, "." or "..", or contain / or control characters.')
    return name


def child(directory, name):
    path = directory / name_ok(name)
    real = Path(os.path.realpath(path.parent))
    root = home()
    if real != root and root not in real.parents:
        raise ValueError('That location is outside your home folder.')
    return path


def storage_info(path):
    st = os.statvfs(path)
    fstype, best = '', ''
    for line in Path('/proc/mounts').read_text().splitlines():
        _, target, fs, *_ = line.split()
        target = target.replace('\\040', ' ')
        if (str(path) == target or str(path).startswith(target.rstrip('/') + '/')) and len(target) >= len(best):
            best, fstype = target, fs
    return {'free': st.f_bavail * st.f_frsize, 'total': st.f_blocks * st.f_frsize, 'fstype': fstype,
            'ram': fstype in ('tmpfs', 'ramfs', 'rootfs')}


def entry(path):
    lst = path.lstat()
    link = stat.S_ISLNK(lst.st_mode)
    try:
        st = path.stat() if link else lst
    except OSError:                       # broken symbolic link
        st = None
    mode = st.st_mode if st else 0
    kind = 'dir' if stat.S_ISDIR(mode) else 'file' if stat.S_ISREG(mode) else 'broken' if st is None else 'other'
    return {'name': path.name, 'type': kind, 'link': link, 'size': st.st_size if kind == 'file' else None,
            'mtime': int((st or lst).st_mtime), 'mode': stat.filemode(lst.st_mode)}


def listing(rel):
    path = resolve(rel)
    if not path.is_dir():
        raise ValueError('Not a folder')
    items = []
    with os.scandir(path) as it:
        for e in it:
            try:
                items.append(entry(Path(e.path)))
            except OSError:
                continue
            if len(items) >= 20000:
                break
    return {'path': '/'.join(parts(rel)), 'entries': items, 'home': str(home()), 'storage': storage_info(path),
            'writable': os.access(path, os.W_OK)}


# --------------------------------------------------------------- operations ---
def mkdir(rel, name):
    target = child(resolve(rel), name)
    target.mkdir()


def rename(rel, name, new):
    folder = resolve(rel)
    src, dst = child(folder, name), child(folder, new)
    if not os.path.lexists(src):
        raise ValueError('Not found: ' + name)
    if os.path.lexists(dst):
        raise ValueError(f'"{new}" already exists here.')
    os.rename(src, dst)


def delete(rel, names):
    folder = resolve(rel)
    for name in names:
        path = child(folder, name)
        if path.is_symlink() or not path.is_dir():
            path.unlink()
        else:
            shutil.rmtree(path)


def move(rel, names, dest):
    folder, target = resolve(rel), resolve(dest)
    if not target.is_dir():
        raise ValueError('Destination is not a folder')
    plans = []
    for name in dict.fromkeys(names):
        src, dst = child(folder, name), child(target, name)
        if not os.path.lexists(src):
            raise ValueError(f'Not found: {name}')
        if src == target or Path(os.path.realpath(target)).is_relative_to(os.path.realpath(src)):
            raise ValueError(f'Cannot move "{name}" into itself.')
        if os.path.lexists(dst):
            raise ValueError(f'"{name}" already exists in the destination.')
        plans.append((src, dst))
    for src, dst in plans:
        shutil.move(str(src), str(dst))


@contextmanager
def directory_fd(rel):
    """Open each home-relative directory without following symbolic links."""
    fd = os.open(home(), os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        for component in parts(rel):
            nxt = os.open(component, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = nxt
        yield fd
    finally:
        os.close(fd)


def copy_items(rel, names, dest):
    """Copy ordinary files/folders, never overwrite or follow links, preserve free space."""
    names = list(dict.fromkeys(name_ok(n) for n in names))
    source_parts, dest_parts = parts(rel), parts(dest)
    if any(dest_parts[:len(source_parts) + 1] == source_parts + [n] for n in names):
        raise ValueError('Cannot copy a folder into itself.')
    remaining = 20000

    def check_space(fd, size):
        st = os.fstatvfs(fd)
        if size + RESERVE > st.f_bavail * st.f_frsize:
            raise ValueError('Not enough space; keeping 256 MB free for the server.')

    def inspect(fd, name, depth=0):
        nonlocal remaining
        remaining -= 1
        if remaining < 0 or depth > 64:
            raise ValueError('Copy is limited to 20,000 items and 64 folder levels per operation.')
        st = os.stat(name, dir_fd=fd, follow_symlinks=False)
        if stat.S_ISREG(st.st_mode):
            return st.st_size
        if not stat.S_ISDIR(st.st_mode):
            raise ValueError('Copy supports ordinary files and folders only (no symbolic links or special files).')
        sub = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
        try:
            return sum(inspect(sub, n, depth + 1) for n in os.listdir(sub))
        finally:
            os.close(sub)

    def copy_one(src, dst, name, depth=0):
        if depth > 64:
            raise ValueError('Folder nesting is too deep.')
        st = os.stat(name, dir_fd=src, follow_symlinks=False)
        if stat.S_ISDIR(st.st_mode):
            a = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=src)
            try:
                os.mkdir(name, 0o700, dir_fd=dst)
                try:
                    b = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=dst)
                    try:
                        for n in os.listdir(a):
                            copy_one(a, b, n, depth + 1)
                    finally:
                        os.close(b)
                except Exception:
                    shutil.rmtree(name, dir_fd=dst)
                    raise
            finally:
                os.close(a)
        elif stat.S_ISREG(st.st_mode):
            a = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=src)
            with os.fdopen(a, 'rb') as source:
                if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
                    raise ValueError('Source is not an ordinary file.')
                b = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=dst)
                try:
                    with os.fdopen(b, 'wb') as target:
                        while chunk := source.read(1 << 20):
                            check_space(dst, len(chunk))
                            target.write(chunk)
                        os.fchmod(target.fileno(), 0o600 | (stat.S_IMODE(st.st_mode) & 0o100))
                except Exception:
                    os.unlink(name, dir_fd=dst)
                    raise
        else:
            raise ValueError('Copy does not follow symbolic links or special files.')

    with directory_fd(rel) as src, directory_fd(dest) as dst:
        existing = set(os.listdir(dst))
        for name in names:
            if name in existing:
                raise ValueError(f'"{name}" already exists in the destination.')
        check_space(dst, sum(inspect(src, name) for name in names))
        completed = []
        try:
            for name in names:
                copy_one(src, dst, name)
                completed.append(name)
        except Exception:
            for name in reversed(completed):
                if stat.S_ISDIR(os.stat(name, dir_fd=dst, follow_symlinks=False).st_mode):
                    shutil.rmtree(name, dir_fd=dst)
                else:
                    os.unlink(name, dir_fd=dst)
            raise


def exists(rel, names):
    folder = resolve(rel)
    return [n for n in names if os.path.lexists(child(folder, n))]


def preview(rel):
    path = resolve(rel)
    if not path.is_file():
        raise ValueError('Not a file')
    if path.stat().st_size > PREVIEW_LIMIT:
        return {'kind': 'large'}
    data = path.read_bytes()
    if b'\x00' in data[:8192]:
        return {'kind': 'binary'}
    try:
        return {'kind': 'text', 'text': data.decode('utf-8')}
    except UnicodeDecodeError:
        return {'kind': 'binary'}


def upload_target(rel_dir, relname):
    """Folder uploads send 'photos/2024/a.jpg': create the folders, refuse anything odd."""
    folder = resolve(rel_dir)
    names = parts(relname)
    if not names:
        raise ValueError('Missing file name')
    for name in names[:-1]:
        folder = child(folder, name)
        if folder.is_symlink():
            raise ValueError('Refusing to upload through a symbolic link.')
        folder.mkdir(exist_ok=True)
    return child(folder, names[-1])


# -------------------------------------------------------------------- web ---
class ZipStream:
    """Minimal unseekable writer so zipfile can stream straight to the socket."""
    def __init__(self, out):
        self.out, self.pos = out, 0

    def write(self, data):
        self.out.write(data)
        self.pos += len(data)
        return len(data)

    def tell(self):
        return self.pos

    def flush(self):
        self.out.flush()


def read_workspace():
    """Read only a bounded regular release document, never while running as root.

    The homepage launcher owns and extracts this path. The file is data, never
    imported, evaluated or executed on the host. Invalid/missing releases fall
    back to the independently installed recovery UI.
    """
    if os.geteuid() == 0:
        raise RuntimeError('Workspace must be read after the privilege drop')
    try:
        fd = os.open(WORKSPACE, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, 'rb') as f:
            st = os.fstat(f.fileno())
            if (not stat.S_ISREG(st.st_mode) or st.st_size > WORKSPACE_LIMIT
                    or st.st_uid != 0 or st.st_mode & 0o022):
                return None
            data = f.read(WORKSPACE_LIMIT + 1)
    except OSError:
        return None
    if len(data) > WORKSPACE_LIMIT or not data.startswith(WORKSPACE_MARKER):
        return None
    return data


class Handler(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'

    def handle(self):
        try:
            super().handle()
        except (ssl.SSLError, ConnectionError, TimeoutError):
            pass

    def log_message(self, *args):
        pass

    def headers_common(self, embedded=False, shell=False, workspace=False):
        self.send_header('Cache-Control', 'no-store')
        self.send_header('X-Content-Type-Options', 'nosniff')
        self.send_header('Referrer-Policy', 'no-referrer')
        dashboard = f'https://{HOSTNAME} https://{self.server.ip}'
        backend = f'https://{HOSTNAME}:{PORT} https://{self.server.ip}:{PORT}'
        if workspace:
            # Even opening /workspace directly gives the release an opaque origin.
            # It cannot read the installed shell, its session storage or its password.
            csp = ("default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; "
                   f"img-src {backend} blob: data:; media-src {backend}; connect-src 'none'; "
                   f"frame-ancestors {backend} {dashboard}; sandbox allow-scripts allow-downloads allow-modals; "
                   "base-uri 'none'; form-action 'none'")
        else:
            ancestors = dashboard if embedded else "'none'"
            frame = "frame-src 'self'; " if shell else ""
            csp = ("default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src 'self' blob: data:; "
                   f"media-src 'self'; connect-src 'self'; {frame}frame-ancestors {ancestors}; base-uri 'none'; form-action 'none'")
        self.send_header('Content-Security-Policy', csp)

    def reply(self, status, body, mime='text/plain; charset=utf-8', embedded=False, shell=False, workspace=False):
        body = body.encode() if isinstance(body, str) else body
        self.send_response(status)
        self.send_header('Content-Type', mime)
        self.headers_common(embedded, shell, workspace)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def json(self, data, status=200):
        self.reply(status, json.dumps(data), 'application/json')

    def host_ok(self):
        return self.headers.get('Host', '') in self.server.hosts

    def do_GET(self):
        path, _, query = self.path.partition('?')
        if not self.host_ok():
            return self.reply(403, 'Use the configured Valkyrie address.')
        if path == '/workspace':
            page = read_workspace()
            if page is None:
                return self.reply(503, 'Workspace not available. Reload or use the recovery interface.', workspace=True)
            return self.reply(200, page, 'text/html; charset=utf-8', workspace=True)
        if path in ('/', '/embedded', '/recovery', '/recovery-embedded'):
            embedded = path in ('/embedded', '/recovery-embedded')
            # Check for a compatible release before choosing the trusted shell.
            # The installed recovery UI remains usable without GitHub or homepage.
            use_shell = path in ('/', '/embedded') and read_workspace() is not None
            page = PAGE['shell' if use_shell else 'index']
            if embedded:
                page = page.replace(b'<html lang="en">', b'<html lang="en" class="embedded">', 1)
            return self.reply(200, page, 'text/html; charset=utf-8', embedded=embedded, shell=use_shell)
        if path == '/dl':
            return self.download(parse_qs(query))
        self.reply(404, 'Not found')

    def download(self, query):
        ticket = (query.get('ticket') or [''])[0]
        with LOCK:
            rel, exp, owner = TICKETS.pop(ticket, (None, 0, ''))
        if rel is None or exp < time.monotonic() or not token_ok('Bearer ' + owner):
            return self.reply(401, 'Download link expired. Try again.')
        inline = (query.get('inline') or ['0'])[0] == '1'
        try:
            path = resolve(rel)
        except ValueError as exc:
            return self.reply(404, str(exc))
        name = path.name or 'home'
        if path.is_dir():
            self.send_response(200)
            self.send_header('Content-Type', 'application/zip')
            self.send_header('Content-Disposition', f"attachment; filename*=UTF-8''{quote(name + '.zip')}")
            self.send_header('Connection', 'close')
            self.headers_common()
            self.end_headers()
            self.close_connection = True
            root = home()
            try:
                with zipfile.ZipFile(ZipStream(self.wfile), 'w', zipfile.ZIP_STORED, allowZip64=True) as z:
                    for folder, dirs, files in os.walk(path):
                        dirs[:] = [d for d in dirs if not Path(folder, d).is_symlink()]
                        for f in files:
                            full = Path(folder, f)
                            if full.is_symlink() or not full.is_file():
                                continue
                            real = Path(os.path.realpath(full))
                            if root not in real.parents:
                                continue
                            try:
                                z.write(full, str(full.relative_to(path.parent)))
                            except OSError:
                                continue
            except (OSError, ssl.SSLError):
                pass
            return
        if not path.is_file():
            return self.reply(404, 'Not a file')
        mime = mimetypes.guess_type(name)[0] or 'application/octet-stream'
        safe_inline = inline and mime.split('/')[0] in ('image', 'video', 'audio') and mime != 'image/svg+xml'
        size = path.stat().st_size
        self.send_response(200)
        self.send_header('Content-Type', mime if safe_inline else 'application/octet-stream')
        self.send_header('Content-Disposition', ('inline' if safe_inline else 'attachment') + f"; filename*=UTF-8''{quote(name)}")
        self.send_header('Content-Length', str(size))
        self.headers_common()
        self.end_headers()
        try:
            with open(path, 'rb') as f:
                shutil.copyfileobj(f, self.wfile, 1 << 20)
        except (OSError, ssl.SSLError):
            self.close_connection = True

    def do_POST(self):
        host = self.headers.get('Host', '')
        if host not in self.server.hosts or self.headers.get('Origin') != 'https://' + host:
            return self.reply(403, 'Use the configured Valkyrie address.')
        path, _, query = self.path.partition('?')
        length = self.headers.get('Content-Length', '')
        if not length.isdigit():
            return self.reply(411, 'Length required')
        length = int(length)
        if path == '/api/unlock':
            if not 1 < length <= 513:
                return self.reply(400, 'Enter the Alpine password.')
            body = self.rfile.read(length)
            if not body.endswith(b'\n') or not check_password(body[:-1]):
                return self.reply(401, 'Incorrect password. After five failures wait one minute.')
            token = secrets.token_urlsafe(32)
            with LOCK:
                TOKENS[token] = time.monotonic() + 1800
                while len(TOKENS) > 16:
                    TOKENS.pop(next(iter(TOKENS)))
            return self.json({'token': token, 'expires_in': 1800, 'user': ADMIN})
        if not token_ok(self.headers.get('Authorization', '')):
            self.close_connection = True
            return self.reply(401, 'Locked. Enter your password again.')
        if path == '/api/lock':
            if length > 1024:
                self.close_connection = True
                return self.reply(413, 'Request too large')
            self.rfile.read(length)
            with LOCK:
                TOKENS.pop(self.headers.get('Authorization', '')[7:], None)
            return self.json({'ok': True})
        if path == '/api/upload':
            return self.upload(parse_qs(query), length)
        if length > 1 << 20:
            return self.reply(413, 'Request too large')
        try:
            data = json.loads(self.rfile.read(length) or b'{}')
            result = self.api(path, data)
        except (ValueError, KeyError, TypeError) as exc:
            return self.reply(400, str(exc) or 'Invalid request')
        except PermissionError:
            return self.reply(403, f'Permission denied: {ADMIN} cannot change this item.')
        except FileExistsError:
            return self.reply(409, 'An item with that name already exists.')
        except OSError as exc:
            return self.reply(500, exc.strerror or 'File system error')
        self.json(result if result is not None else {'ok': True})

    def api(self, path, data):
        names = [name_ok(n) for n in data.get('names', [])][:5000]
        if path == '/api/list':
            return listing(data.get('path', ''))
        if path == '/api/mkdir':
            return mkdir(data.get('path', ''), data['name'])
        if path == '/api/rename':
            return rename(data.get('path', ''), data['name'], data['new'])
        if path == '/api/delete':
            return delete(data.get('path', ''), names)
        if path == '/api/move':
            return move(data.get('path', ''), names, data.get('dest', ''))
        if path == '/api/copy':
            return copy_items(data.get('path', ''), names, data.get('dest', ''))
        if path == '/api/exists':
            return {'existing': exists(data.get('path', ''), names)}
        if path == '/api/preview':
            return preview(data.get('path', ''))
        if path == '/api/ticket':
            resolve(data.get('path', ''))
            ticket = secrets.token_urlsafe(24)
            with LOCK:
                now = time.monotonic()
                for t, (_, exp, _) in list(TICKETS.items()):
                    if exp < now:
                        del TICKETS[t]
                TICKETS[ticket] = ('/'.join(parts(data.get('path', ''))), now + 30, self.headers.get('Authorization', '')[7:])
            return {'ticket': ticket}
        raise ValueError('Unknown action')

    def upload(self, query, length):
        q = lambda k: (query.get(k) or [''])[0]
        try:
            if length > MAX_UPLOAD:
                raise ValueError('Files must be under 64 GiB.')
            target = upload_target(q('dir'), q('name'))
            free = storage_info(target.parent)['free']
            if length + RESERVE > free:
                raise ValueError(f'Not enough space: {length >> 20} MiB needed, {max(0, free - RESERVE) >> 20} MiB free.')
            if os.path.lexists(target) and (q('replace') != '1' or target.is_dir() or target.is_symlink()):
                raise FileExistsError
        except FileExistsError:
            self.close_connection = True
            return self.reply(409, 'Already exists')
        except PermissionError:
            self.close_connection = True
            return self.reply(403, f'Permission denied: {ADMIN} cannot write here.')
        except (ValueError, OSError) as exc:
            self.close_connection = True
            return self.reply(400, str(exc))
        tmp = target.with_name('.' + target.name[:200] + '.' + secrets.token_hex(4) + '.part')
        done = 0
        try:
            fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o644)
            with os.fdopen(fd, 'wb') as f:
                while done < length:
                    chunk = self.rfile.read(min(1 << 20, length - done))
                    if not chunk:
                        raise OSError('Upload interrupted')
                    f.write(chunk)
                    done += len(chunk)
            mtime = q('mtime')
            if mtime.isdigit():
                os.utime(tmp, (int(mtime) / 1000, int(mtime) / 1000))
            os.replace(tmp, target)
        except OSError as exc:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            self.close_connection = True
            return self.reply(400, str(exc))
        self.json({'ok': True})


class Server(ThreadingHTTPServer):
    daemon_threads = True

    def get_request(self):
        sock, addr = super().get_request()
        sock.settimeout(60)
        return self.context.wrap_socket(sock, server_side=True, do_handshake_on_connect=False), addr


def drop_privileges():
    user = pwd.getpwnam(ADMIN)
    os.setgroups(os.getgrouplist(ADMIN, user.pw_gid))
    os.setgid(user.pw_gid)
    os.setuid(user.pw_uid)
    if os.getuid() == 0 or os.geteuid() == 0:
        raise SystemExit('Could not drop root privileges')
    os.environ.update(HOME=user.pw_dir, USER=ADMIN, LOGNAME=ADMIN)
    os.chdir(user.pw_dir)
    os.umask(0o022)


def main():
    ip = (INSTALLER / 'ip').read_text().strip()
    # Only these installer-owned files are ever read before dropping privileges.
    PAGE['index'] = (ROOT_DIR / 'index.html').read_bytes()
    PAGE['shell'] = (ROOT_DIR / 'shell.html').read_bytes()
    srv = Server((ip, PORT), Handler)
    srv.ip = ip
    srv.hosts = {f'{ip}:{PORT}', f'{HOSTNAME}:{PORT}'}
    srv.context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    srv.context.load_cert_chain(INSTALLER / 'cert.pem', INSTALLER / 'key.pem')
    if os.getuid() == 0:
        req_r, req_w = os.pipe()
        rep_r, rep_w = os.pipe()
        if os.fork() == 0:
            srv.socket.close()
            os.close(req_w)
            os.close(rep_r)
            signal.signal(signal.SIGTERM, signal.SIG_DFL)
            password_helper(req_r, rep_w)
        os.close(req_r)
        os.close(rep_w)
        AUTH.update(w=req_w, r=rep_r, lock=threading.Lock())
        drop_privileges()
    else:
        raise SystemExit('Start as root so the password helper and privilege drop can be set up.')
    log('Valkyrie file manager listening on', ip, PORT, 'as', ADMIN, 'in', home())
    srv.serve_forever()


if __name__ == '__main__':
    main()
