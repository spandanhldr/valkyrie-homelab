"""One isolated PAM transaction for the account named in argv[1] (the administrator,
passed by the system agent). misc_conv reads the password from a pipe."""
import ctypes as c
import re
import sys
from pathlib import Path

if not Path("/etc/pam.d/valkyrie-install").is_file():
    sys.exit(1)
if len(sys.argv) != 2 or not re.fullmatch(r"[a-z_][a-z0-9_-]{0,31}", sys.argv[1]) or sys.argv[1] == "root":
    sys.exit(2)
account = sys.argv[1].encode()

pam = c.CDLL('libpam.so.0')
misc = c.CDLL('libpam_misc.so.0')
ptr = c.c_void_p
class Conversation(c.Structure):
    _fields_ = [('conv',ptr),('data',ptr)]

pam.pam_start.argtypes = [c.c_char_p,c.c_char_p,c.POINTER(Conversation),c.POINTER(ptr)]
for func in (pam.pam_authenticate,pam.pam_acct_mgmt,pam.pam_end):
    func.argtypes = [ptr,c.c_int]
conv = Conversation(c.cast(misc.misc_conv, ptr),None)
handle = ptr()
rc = pam.pam_start(b'valkyrie-install',account,c.byref(conv),c.byref(handle))
if rc == 0:
    rc = pam.pam_authenticate(handle,0)
    if rc == 0:
        rc = pam.pam_acct_mgmt(handle,0)
    pam.pam_end(handle,rc)
sys.exit(0 if rc == 0 else 1)
