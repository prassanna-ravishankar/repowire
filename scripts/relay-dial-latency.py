"""Daemon dial latency against a relay URL: N sequential dials (WebSocket
handshake to 101), after 20 warm-up dials, as p50/p95/p99 in ms.

    uv run --with websockets python scripts/relay-dial-latency.py URL [N] [KEY]

Without KEY it dials with a fresh throwaway rw_bench-* key (no relay_keys
row); pass a rotated successor to time a recorded key. Compare a build's
numbers with its baseline's from the same place: the difference is what the
build adds per dial. Never point it at relay.repowire.io.
"""

import asyncio
import secrets
import statistics
import sys
import time

import websockets


async def main(base: str, n: int, key: str) -> None:
    url = f"{base.replace('http', 'ws', 1)}/ws/relay?daemon_id=bench&install=bench"
    times = []
    for i in range(n + 20):
        t0 = time.perf_counter()
        ws = await websockets.connect(url, additional_headers={"Authorization": f"Bearer {key}"})
        dt = (time.perf_counter() - t0) * 1000
        await ws.close()
        if i >= 20:
            times.append(dt)
    times.sort()

    def q(p: float) -> float:
        return times[min(len(times) - 1, int(p * len(times)))]

    print(f"n={n} p50={q(.5):.2f} p95={q(.95):.2f} p99={q(.99):.2f} mean={statistics.mean(times):.2f} ms")


if __name__ == "__main__":
    if "relay.repowire.io" in sys.argv[1]:
        sys.exit("refusing: never run against the production relay")
    asyncio.run(main(sys.argv[1].rstrip("/"), int(sys.argv[2]) if len(sys.argv) > 2 else 500, sys.argv[3] if len(sys.argv) > 3 else "rw_bench-" + secrets.token_hex(12)))
