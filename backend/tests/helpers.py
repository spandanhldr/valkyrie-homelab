import os
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
# Keep tests away from real host paths.
_TMP = tempfile.mkdtemp(prefix='valkyrie-api-test-')
os.environ.setdefault('VALKYRIE_API_STATE', _TMP)
os.environ.setdefault('VALKYRIE_LEGACY_CONFIG', str(Path(_TMP) / 'none.json'))
os.environ.setdefault('VALKYRIE_AGENT_SOCKET', str(Path(_TMP) / 'missing.sock'))
