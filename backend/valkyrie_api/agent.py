"""Client for the privileged system agent. Only this module talks to its socket."""
import http.client
import json
import socket

from . import settings


class AgentError(Exception):
    def __init__(self, status, message):
        super().__init__(message)
        self.status = status
        self.message = message


class _Unix(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(settings.AGENT_SOCKET)


def call(method, path, body=None, *, raw=None, timeout=10, limit=8 << 20, headers=None):
    """Return (status, data). body is JSON-encoded; raw is sent as-is. Raises OSError when
    the agent is unreachable and ValueError for a malformed reply."""
    if not path.startswith(("/v1/", "/internal/")):
        raise ValueError("Invalid agent path")
    conn = _Unix("localhost", timeout=timeout)
    try:
        headers = dict(headers or {})
        payload = raw
        if body is not None:
            payload = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        conn.request(method, path, body=payload, headers=headers)
        response = conn.getresponse()
        data = response.read(limit + 1)
        if len(data) > limit:
            raise ValueError("Agent response too large")
        parsed = json.loads(data) if data else {}
        if not isinstance(parsed, dict):
            raise ValueError("Invalid agent response")
        return response.status, parsed
    finally:
        conn.close()


def require(method, path, body=None, **kw):
    """call() that raises AgentError with a readable message on any failure."""
    try:
        status, data = call(method, path, body, **kw)
    except (OSError, ValueError, http.client.HTTPException):
        raise AgentError(503, "The Valkyrie system agent is not running. Check `doas rc-service valkyrie-agent status`.")
    if status >= 400:
        raise AgentError(status, str(data.get("error") or "The system agent refused the request."))
    return data


# ------------------------------------------------------------- streaming ---
# Uploads and downloads stream through the API without buffering whole files.
_session = None


async def session():
    import aiohttp
    global _session
    if _session is None or _session.closed:
        _session = aiohttp.ClientSession(
            connector=aiohttp.UnixConnector(path=settings.AGENT_SOCKET),
            timeout=aiohttp.ClientTimeout(total=None, connect=3, sock_read=600),
            auto_decompress=False, trust_env=False)
    return _session


async def close():
    global _session
    if _session is not None:
        await _session.close()
        _session = None
