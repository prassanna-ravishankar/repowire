#!/usr/bin/env python3
"""Measurement only, never merged: one line of the runner's memory every 30 s."""
import collections
import datetime
import os
import re
import subprocess
import time

PAGE = os.sysconf("SC_PAGE_SIZE")


def vm():
    out = subprocess.run(["vm_stat"], capture_output=True, text=True).stdout
    return {k.strip(): int(v.strip(" .")) for k, v in re.findall(r"^([^:]+):\s+(\d+)\.?$", out, re.M)}


def mb(pages):
    return pages * PAGE // 2**20


prev = vm()
while True:
    now = vm()
    d = lambda k: now.get(k, 0) - prev.get(k, 0)
    swap = subprocess.run(["sysctl", "-n", "vm.swapusage"], capture_output=True, text=True).stdout.split()
    used = swap[5] if len(swap) > 5 else "?"
    pressure = subprocess.run(["memory_pressure", "-Q"], capture_output=True, text=True).stdout
    free_pct = (re.search(r"free percentage: (\d+)%", pressure) or [None, "?"])[1]
    rss = collections.Counter()
    sim = 0
    for line in subprocess.run(["ps", "-axo", "rss=,comm="], capture_output=True, text=True).stdout.splitlines():
        parts = line.strip().split(None, 1)
        if len(parts) != 2:
            continue
        kb, path = int(parts[0]), parts[1]
        if "CoreSimulator" in path or "RuntimeRoot" in path:
            sim += kb
        rss[os.path.basename(path)] += kb
    top = " ".join(f"{name}={kb // 1024}" for name, kb in rss.most_common(6))
    print(
        f"MEM {datetime.datetime.now(datetime.timezone.utc):%H:%M:%S}Z free={mb(now.get('Pages free', 0))}"
        f" compressed={mb(now.get('Pages occupied by compressor', 0))} swap_used={used}"
        f" swapins={d('Swapins')} swapouts={d('Swapouts')} pageouts={d('Pageouts')}"
        f" free%={free_pct} sim_rss={sim // 1024} top: {top}",
        flush=True,
    )
    prev = now
    time.sleep(30)
