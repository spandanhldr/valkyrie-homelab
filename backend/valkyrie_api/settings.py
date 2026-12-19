"""Fixed locations. Everything the API writes lives in STATE (RAM, owned by valapi);
the system agent copies an allowlisted subset to the boot USB."""
import os
from pathlib import Path

AGENT_SOCKET = os.environ.get("VALKYRIE_AGENT_SOCKET", "/run/valkyrie-agent/agent.sock")
API_SOCKET = os.environ.get("VALKYRIE_API_SOCKET", "/run/valkyrie-api/api.sock")
STATE = Path(os.environ.get("VALKYRIE_API_STATE", "/var/lib/valkyrie-api"))
# Dashboard settings travel with the homepage release (CI/CD); a server override wins.
CONFIG_FILES = [Path(p) for p in os.environ.get(
    "VALKYRIE_CONFIG", "/etc/valkyrie-host/local.json:/run/valkyrie-home/app/config.json").split(":") if p]
