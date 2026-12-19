import socket
import ipaddress
from pathlib import Path
import psutil

def local_ipv4s():
    try:
        return {a.address for entries in psutil.net_if_addrs().values() for a in entries
                if a.family == socket.AF_INET and not ipaddress.ip_address(a.address).is_loopback}
    except OSError:
        local = set()
        try:
            lines = Path('/proc/net/fib_trie').read_text().splitlines()
            for i,line in enumerate(lines):
                if i and '/32 host LOCAL' in line:
                    ip = ipaddress.ip_address(lines[i-1].split()[-1])
                    if not ip.is_loopback:
                        local.add(str(ip))
        except (OSError, ValueError, IndexError):
            pass
        return local
