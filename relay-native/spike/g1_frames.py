"""G1 large frames through one Tenant DO: fake daemons speaking the relay's frames.

uv run --with websockets --with httpx python g1_frames.py URL
"""
import asyncio
import base64
import json
import secrets
import sys
import time

import httpx
import websockets

MiB = 1 << 20


async def fake_daemon(base: str, key: str, daemon_id: str, ready: asyncio.Event):
    """Echo protocol: POST answers with its body length; GET /blob?n=X answers X bytes."""
    url = base.replace("https://", "wss://") + f"/ws/relay?daemon_id={daemon_id}"
    async with websockets.connect(url, additional_headers={"Authorization": f"Bearer {key}"}, max_size=32 * MiB) as ws:
        ready.set()
        try:
          async for raw in ws:
            msg = json.loads(raw)
            if msg.get("type") != "http_request":
                continue
            if msg["method"] == "POST":
                body = str(len(base64.b64decode(msg.get("body", "")))).encode()
            else:
                n = int(dict(p.split("=") for p in msg["query_string"].split("&") if p).get("n", "0"))
                body = secrets.token_bytes(n)
            await ws.send(json.dumps({"type": "http_response", "request_id": msg["request_id"], "status": 200,
                                      "headers": {"Content-Type": "application/octet-stream"}, "body": base64.b64encode(body).decode()}))
        except websockets.ConnectionClosed as e:
            print(f"  [{daemon_id}] closed at {time.strftime('%X')}: rcvd={e.rcvd} sent={e.sent}")
            return
        print(f"  [{daemon_id}] ended: code={ws.close_code} reason={ws.close_reason}")


async def main(base: str):
    key = "rw_spike-" + secrets.token_hex(16)
    daemons = ["big-1", "big-2", "small-1"]
    events = [asyncio.Event() for _ in daemons]
    tasks = [asyncio.create_task(fake_daemon(base, key, d, e)) for d, e in zip(daemons, events)]
    for e in events:
        await asyncio.wait_for(e.wait(), 30)
    h = {"X-API-Key": key}
    async with httpx.AsyncClient(base_url=base, timeout=120, http2=False) as http:

        async def down(d, n):
            t = time.monotonic()
            r = await http.get("/blob", params={"n": n, "_d": d}, headers=h)
            return r.status_code, len(r.content), time.monotonic() - t

        async def up(d, n):
            t = time.monotonic()
            r = await http.post("/blob", params={"_d": d}, content=secrets.token_bytes(n), headers=h)
            return r.status_code, r.text[:40], time.monotonic() - t

        print("10 MiB daemon->caller:", await down("big-1", 10 * MiB))
        print("10 MiB caller->daemon:", await up("big-1", 10 * MiB))
        print("11.9 MiB (≈16 MiB frame) daemon->caller:", await down("big-1", int(11.9 * MiB)))
        print("11.9 MiB (≈16 MiB frame) caller->daemon:", await up("big-1", int(11.9 * MiB)))
        print("12.5 MiB (over the frame limit) caller->daemon:", await up("big-1", int(12.5 * MiB)))
        # Two concurrent big transfers in one tenant, a small request alongside.
        t = time.monotonic()
        res = await asyncio.gather(down("big-1", 10 * MiB), up("big-2", 10 * MiB), down("small-1", 100))
        print("concurrent: big down", res[0], "big up", res[1], "small", res[2], f"wall {time.monotonic() - t:.1f}s")
        # Headroom: N concurrent 10 MiB downloads until something fails.
        for n in (12, 16, 24):
            res = await asyncio.gather(*[down(daemons[i % 2], 10 * MiB) for i in range(n)], return_exceptions=True)
            ok = sum(1 for r in res if not isinstance(r, Exception) and r[0] == 200 and r[1] == 10 * MiB)
            print(f"{n} x 10 MiB concurrent: {ok}/{n} ok", [r if isinstance(r, Exception) else r[0] for r in res])
            if ok < n:
                break
    for task in tasks:
        task.cancel()


asyncio.run(main(sys.argv[1].rstrip("/")))
