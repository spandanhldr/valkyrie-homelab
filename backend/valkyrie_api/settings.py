"""Fixed locations. Everything the API writes lives in STATE (RAM, owned by valapi);
the system agent copies an allowlisted subset to the boot USB."""
import os
from pathlib import Path

AGENT_SOCKET = os.environ.get("VALKYRIE_AGENT_SOCKET", "/run/valkyrie-agent/agent.sock")
API_SOCKET = os.environ.get("VALKYRIE_API_SOCKET", "/run/valkyrie-api/api.sock")
STATE = Path(os.environ.get("VALKYRIE_API_STATE", "/var/lib/valkyrie-api"))
# Settings are changed on the dashboard (STATE/dashboard.json). A settings file from older
# versions is read once, to carry its values over, and ignored after that.
LEGACY_CONFIG = Path(os.environ.get("VALKYRIE_LEGACY_CONFIG", "/etc/valkyrie-api/local.json"))
