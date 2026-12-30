"""Startup budget: the Worker's startup time is paid by every WebSocket dial
(an HTTP/1.1 upgrade request waits for it; 2026-12-13, the MCP bundle's top
level cost a daemon about 70 ms per connect). Two checks, run in CI:

- the main module's gzip size, from `wrangler deploy --dry-run` (exact);
- startup CPU, the least of RUNS `wrangler check startup` profiles (local,
  noisy, so the least of several, against a budget with headroom).

Raise a budget only with a reason in the commit. Needs no credentials.

    python3 startup-budget.py
"""

import gzip
import json
import subprocess
import sys
import tempfile
from pathlib import Path

# Measured at #1325 (d1707381): 37.6 KiB gzip, least startup 9.1 ms locally
# (Cloudflare reported 4 ms at deploy). Headroom covers CI runners' noise; the
# old top-level MCP import (about 80 ms, 560 KiB raw) fails both.
GZIP_BUDGET_KIB = 45
STARTUP_BUDGET_MS = 30.0
RUNS = 5

HERE = Path(__file__).resolve().parent


def wrangler(*args: str) -> None:
    r = subprocess.run(["npx", "wrangler", *args], cwd=HERE, capture_output=True, text=True)
    if r.returncode != 0:
        sys.exit(f"wrangler {' '.join(args)} failed ({r.returncode}):\n{r.stdout[-2000:]}\n{r.stderr[-2000:]}")


def main() -> int:
    with tempfile.TemporaryDirectory() as tmp:
        wrangler("deploy", "--dry-run", "--outdir", tmp)
        size = len(gzip.compress((Path(tmp) / "index.js").read_bytes(), 9)) / 1024
        startups = []
        for i in range(RUNS):
            out = Path(tmp) / f"startup-{i}.cpuprofile"
            wrangler("check", "startup", "--outfile", str(out))
            startups.append(sum(json.loads(out.read_text())["timeDeltas"]) / 1000)
    least = min(startups)
    print(f"main module: {size:.1f} KiB gzip (budget {GZIP_BUDGET_KIB} KiB)")
    print(f"startup: least of {RUNS} runs {least:.1f} ms (budget {STARTUP_BUDGET_MS} ms; runs {', '.join(f'{s:.1f}' for s in startups)})")
    over = []
    if size > GZIP_BUDGET_KIB:
        over.append("main module size")
    if least > STARTUP_BUDGET_MS:
        over.append("startup")
    if over:
        print(f"OVER BUDGET: {', '.join(over)}. Keep heavy dependencies off the module's top level (lazy import), or raise the budget with a reason.")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
