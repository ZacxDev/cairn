"""Make the test helpers importable without installing anything.

`tests/` goes on the path, and it is not a package: modules import each other by bare
name (`from testlib import …`, `import reader_fixtures`). (Until the Python client and pod
were retired, `lib/` and `server/` went on the path too, for the modules those shipped.)
"""
from __future__ import annotations

import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent
for p in (ROOT / "tests",):
    s = str(p)
    if s not in sys.path:
        sys.path.insert(0, s)
