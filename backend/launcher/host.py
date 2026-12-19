"""Installed locally. GitHub releases run as an unprivileged account."""
import http.client
import io
import json
import os
import pwd
import secrets
import shutil
import signal
import socket
import stat
import subprocess
import sys
import time
import zipfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
from metadata import docker_names

WORK=Path('/run/valkyrie-home')
DATA=WORK/'state'
USB=Path('/media/usb/valkyrie-home')
KEY=HERE/'deploy_key'
REMOTE='git@github.com:spandanhldr/valkyrie-homelab.git'
REF='refs/heads/deploy/homepage'
PORT=80
USER='valhome'
POLL=120

def atomic(path, data):
    tmp=path.with_suffix('.partial')
    with tmp.open('wb') as f:
        f.write(data)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp,path)

def git(*args):
    env=dict(os.environ, GIT_TERMINAL_PROMPT='0', GIT_SSH_COMMAND=(
        f'ssh -F /dev/null -i {KEY} -o BatchMode=yes -o IdentitiesOnly=yes '
        f'-o UserKnownHostsFile={HERE}/known_hosts -o StrictHostKeyChecking=yes '
        '-o HostKeyAlgorithms=ssh-ed25519 -o ConnectTimeout=10'))
    return subprocess.check_output(['git',*args],cwd=WORK,env=env,timeout=40)

def fetch(active):
    sha=git('ls-remote','--exit-code',REMOTE,REF).decode().split()[0]
    if sha==active or (WORK/'failed').read_text().strip()==sha:
        return None
    if not (WORK/'repo.git').exists():
        git('init','--bare','-q','repo.git')
    git('-C','repo.git','fetch','--quiet','--depth=1','--no-tags',REMOTE,REF)
    if git('-C','repo.git','rev-parse','FETCH_HEAD').decode().strip()!=sha:
        return None
    return git('-C','repo.git','archive','--format=zip',sha)

def unpack(data):
    folder=WORK/'app'
    if folder.exists():
        shutil.rmtree(folder)
    folder.mkdir()
    with zipfile.ZipFile(io.BytesIO(data)) as z:
        if sum(i.file_size for i in z.infolist())>16*1024*1024:
            raise ValueError('Homepage exceeds 16 MiB unpacked')
        for item in z.infolist():
            name=Path(item.filename)
            if name.is_absolute() or '..' in name.parts or stat.S_ISLNK(item.external_attr>>16):
                raise ValueError('Invalid release entry')
            if item.is_dir():
                continue
            target=folder/name
            target.parent.mkdir(parents=True,exist_ok=True)
            target.write_bytes(z.read(item))
        return z.comment.decode()

def stop(proc):
    if proc is None:
        return
    try:
        os.killpg(proc.pid,signal.SIGTERM)
        proc.wait(6)
    except ProcessLookupError:
        proc.wait()
    except subprocess.TimeoutExpired:
        os.killpg(proc.pid,signal.SIGKILL)
        proc.wait()

def health():
    for path in ('/','/api/services/'):
        con=http.client.HTTPConnection('127.0.0.1',PORT,timeout=2)
        try:
            con.request('GET',path)
            r=con.getresponse()
            body=r.read(1048576)
            if r.status!=200:
                return False
            if path!='/' and (not json.loads(body).get('scanned_at') or json.loads(body).get('error')):
                return False
        except (OSError,http.client.HTTPException,ValueError):
            return False
        finally:
            con.close()
    return True

def launch(blob,account):
    rev=unpack(blob)
    (DATA/'services.json').unlink(missing_ok=True)
    env={'PATH':'/usr/bin:/bin','HOME_STATE':str(DATA),'HOME':'/nonexistent'}
    if (HERE/'local.json').is_file():
        env['HOME_CONFIG']=str(HERE/'local.json')
    token=WORK/'edit-token'
    token.unlink(missing_ok=True)
    if (HERE/'private-dashboard').is_file():
        # Only the signed-in HTTPS portal (root) can read this, so only it can save app edits.
        env['HOME_EDIT_TOKEN']=secrets.token_urlsafe(32)
        fd=os.open(token,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)
        with os.fdopen(fd,'w') as f:
            f.write(env['HOME_EDIT_TOKEN'])
    with socket.socket() as sock:
        sock.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1)
        sock.bind(('127.0.0.1' if (HERE/'private-dashboard').is_file() else '0.0.0.0',PORT))
        sock.listen(64)
        fd=sock.fileno()
        env['HOME_FD']=str(fd)
        opts={}
        if os.getuid()==0:
            opts=dict(user=account.pw_uid,group=account.pw_gid,extra_groups=[])
        proc=subprocess.Popen([sys.executable,'-IBu','main.py'],cwd=WORK/'app',
                              pass_fds=(fd,),env=env,start_new_session=True,**opts)
    try:
        for _ in range(40):
            time.sleep(1)
            if proc.poll() is not None:
                break
            if health():
                print('Healthy homepage',rev)
                return proc,rev
        raise RuntimeError('Homepage health check failed')
    except BaseException:
        stop(proc)
        raise

# Files the unprivileged homepage keeps in RAM that are copied to the USB stick:
# discovered services, and your Apps edits (names, logos, hidden cards).
SAVED={'discovered.json':(list,1048576),'apps.json':(dict,5*1048576)}

def save_cache():
    for name,(kind,limit) in SAVED.items():
        src=DATA/name
        if not src.exists():
            continue
        try:
            fd=os.open(src,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK)
        except OSError:
            continue
        with os.fdopen(fd,'rb') as f:
            if not stat.S_ISREG(os.fstat(fd).st_mode):
                continue
            content=f.read(limit+1)
        try:
            if len(content)>limit or not isinstance(json.loads(content),kind):
                continue
        except ValueError:
            continue
        path=USB/name
        if not path.exists() or content!=path.read_bytes():
            atomic(path,content)

def run():
    os.umask(0o022)
    user=pwd.getpwnam(USER)
    DATA.mkdir(parents=True,exist_ok=True)
    if os.getuid()==0:
        os.chown(DATA,user.pw_uid,user.pw_gid)
    for name in SAVED:
        if (USB/name).is_file() and not (DATA/name).exists():
            # DATA belongs to the app, never follow links there as root.
            try:
                with (DATA/name).open('xb') as f:
                    f.write((USB/name).read_bytes())
            except FileExistsError:
                pass
    (WORK/'failed').write_text('')
    current=USB/'current.zip'
    backup=USB/'previous.zip'
    proc=None
    rev=''
    next_check=0
    def finish(*_):
        raise SystemExit
    signal.signal(signal.SIGTERM,finish)
    try:
        while True:
            try:
                atomic(WORK/'docker.json',json.dumps(docker_names()).encode())
            except Exception as exc:
                print('Docker metadata unavailable',exc)
            if proc is None or proc.poll() is not None:
                for path in (current, backup):
                    if path.exists():
                        try:
                            proc,rev=launch(path.read_bytes(),user)
                            if path==backup:
                                atomic(current,backup.read_bytes())
                            break
                        except Exception as exc:
                            print('Cached release failed',exc)
            if time.monotonic()>=next_check and not (HERE/'paused').exists():
                next_check=time.monotonic()+POLL
                try:
                    blob=fetch(rev)
                    if blob:
                        old=current.read_bytes() if current.exists() else None
                        with zipfile.ZipFile(io.BytesIO(blob)) as z:
                            candidate=z.comment.decode()
                        stop(proc)
                        proc=None
                        rev=''
                        try:
                            proc,rev=launch(blob,user)
                            if old:
                                atomic(backup,old)
                            atomic(current,blob)
                            print('Saved on USB',rev)
                        except Exception as exc:
                            print('Rejecting release',candidate,exc)
                            (WORK/'failed').write_text(candidate)
                            stop(proc)
                            proc=None
                            rev=''
                            if old:
                                proc,rev=launch(old,user)
                except Exception as exc:
                    print('Update check failed',exc)
            try:
                save_cache()
            except Exception as exc:
                print('Cache write skipped',exc)
            time.sleep(10)
    finally:
        stop(proc)

if __name__=='__main__':
    run()
