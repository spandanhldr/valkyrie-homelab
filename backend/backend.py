"""Entry point: /usr/bin/python3 -E -s -B /etc/valkyrie-api/backend.py (runs as valapi)."""
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from valkyrie_api.main import app, main  # noqa: E402,F401

if __name__ == "__main__":
    main()
