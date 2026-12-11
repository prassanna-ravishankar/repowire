"""Platform conformance for a relay URL: the surfaces daemons, browsers and
apps depend on, checked from outside. Run the same checks against a local Go
relay, `wrangler dev` and the Cloudflare shadow; the results must match.

    uv run --with websockets --with httpx python scripts/relay-conformance.py URL [--idle SECONDS] [--expect FILE] [--held]

A section that cannot run (an endpoint missing, say) records one failure and
the next section still runs. With --expect, only the listed checks must pass:
the ratchet for relay-native while it is built (relay-native/conformance/, one
file per lane).

Expected differences: under `wrangler dev` there is no Cloudflare edge, so a
client's own CF-Connecting-IP reaches the Worker and "forged CF-Connecting-IP"
fails there. On Cloudflare the edge refuses such a request (403, error 1000).
A run mints 3 relay keys; the relay allows 3 new keys a minute per client, so
leave a few minutes between runs against one relay.

Uses throwaway rw_conformance-* keys only. Never point it at relay.repowire.io
or give it a real key: it rotates the keys it makes.
"""

import argparse
import asyncio
import base64
import json
import secrets
import sys
import time
from pathlib import Path

import httpx
import websockets

FRAME = 16 << 20  # daemonFrameLimit; the relay refuses larger frames
RESULTS: list[tuple[str, bool, str]] = []


def check(name: str, ok: bool, detail: str = "") -> None:
    RESULTS.append((name, ok, detail))
    print(f"{'PASS' if ok else 'FAIL'}  {name}{'  (' + detail + ')' if detail else ''}", flush=True)


def new_key() -> str:
    return "rw_conformance-" + secrets.token_hex(12)


class Daemon:
    """A fake daemon: answers tunnel requests with a handler, records frames."""

    def __init__(self, base: str, key: str, daemon_id: str, install: str = "conformance"):
        self.url = f"{base.replace('http', 'ws', 1)}/ws/relay?daemon_id={daemon_id}&install={install}"
        self.key, self.handler, self.seen = key, None, []
        self.ws = None
        self.task = None

    async def connect(self):
        self.ws = await websockets.connect(self.url, additional_headers={"Authorization": f"Bearer {self.key}"}, max_size=32 << 20)
        self.task = asyncio.create_task(self._serve())
        return self

    async def _serve(self):
        try:
            async for raw in self.ws:
                msg = json.loads(raw)
                self.seen.append(msg)
                if msg.get("type") == "ping":
                    await self.ws.send(json.dumps({"type": "pong"}))
                elif self.handler and msg.get("type") in ("http_request", "http_stream_request"):
                    asyncio.create_task(self.handler(self.ws, msg))
        except websockets.ConnectionClosed:
            pass

    async def closed(self, timeout: float):
        # The relay's close frame is its answer; the TCP teardown after it is
        # the runtime's (workerd's local one takes 10 s or more, Go's 0.05 s).
        deadline = asyncio.get_running_loop().time() + timeout
        while not self.task.done():
            rcvd = self.ws.protocol.close_rcvd
            if rcvd is not None:
                return rcvd.code, rcvd.reason
            if asyncio.get_running_loop().time() >= deadline:
                raise TimeoutError(f"no close within {timeout}s")
            await asyncio.sleep(0.05)
        return self.ws.close_code, self.ws.close_reason

    async def close(self):
        await self.ws.close()


async def reply(ws, msg, body: bytes, status=200):
    await ws.send(json.dumps({"type": "http_response", "request_id": msg["request_id"], "status": status,
                              "headers": {"Content-Type": "application/octet-stream"}, "body": base64.b64encode(body).decode()}))


async def wait_listed(http: httpx.AsyncClient, key: str, daemon_id: str):
    for _ in range(50):
        r = await http.get("/api/v1/daemons", headers={"X-API-Key": key})
        if r.status_code == 200 and any(d.get("daemon_id") == daemon_id for d in r.json()):
            return
        await asyncio.sleep(0.1)
    raise RuntimeError(f"{daemon_id} never listed")


async def dial_status(base: str, key: str | None, daemon_id: str, install: str = "other") -> int:
    headers = {"Authorization": f"Bearer {key}"} if key else {}
    try:
        ws = await websockets.connect(f"{base.replace('http', 'ws', 1)}/ws/relay?daemon_id={daemon_id}&install={install}", additional_headers=headers)
        await ws.close()
        return 101
    except websockets.InvalidStatus as e:
        return e.response.status_code


async def run(base: str, idle: float) -> None:
    async with httpx.AsyncClient(base_url=base, timeout=60, follow_redirects=False) as http:
        key = desk = cookie = again = None

        async def health():
            nonlocal key, desk, cookie, again
            r = await http.get("/health")
            check("health", r.status_code == 200 and r.json().get("status") == "ok", f"{r.status_code} {r.text.strip()}")

        async def handshake():
            nonlocal key, desk, cookie, again
            # Handshake refusals the daemon reads by status.
            check("dial without key is 401", await dial_status(base, None, "nokey") == 401)
            key = new_key()
            desk = await Daemon(base, key, "desk").connect()
            await wait_listed(http, key, "desk")
            check("dial as a taken id from another install is 409", await dial_status(base, key, "desk", "other-install") == 409)

        async def tunnel():
            nonlocal key, desk, cookie, again
            # Tunnel: headers, big frames both ways.
            got: dict = {}

            async def echo(ws, msg):
                got["req"] = msg
                body = base64.b64decode(msg.get("body", "")) if msg.get("body") else b""
                await reply(ws, msg, b"x" * int(msg["headers"].get("X-Want-Bytes", "2")) if not body else str(len(body)).encode())

            desk.handler = echo
            cookie = {"rw_token": key}
            r = await http.get("/peers", cookies=cookie, headers={"X-Repowire-Edge-Secret": "forged-" + "x" * 40, "X-Want-Bytes": "2"})
            headers = {k.lower() for k in got.get("req", {}).get("headers", {})}
            check("tunnel round trip", r.status_code == 200 and r.content == b"xx", str(r.status_code))
            check("edge secret never reaches the daemon", "x-repowire-edge-secret" not in headers)
            check("key and cookie never reach the daemon", not ({"cookie", "authorization", "x-api-key"} & headers))
            big = 11 << 20  # 11 MiB, about 14.7 MiB once base64'd: near the 16 MiB frame limit
            r = await http.get("/peers", cookies=cookie, headers={"X-Want-Bytes": str(big)})
            check("daemon to caller 11 MiB body (14.7 MiB frame)", r.status_code == 200 and len(r.content) == big, f"{r.status_code} {len(r.content)}")
            r = await http.post("/messages", cookies=cookie, content=b"y" * big)
            check("caller to daemon 11 MiB body (14.7 MiB frame)", r.status_code == 200 and r.content == str(big).encode(), f"{r.status_code} {r.content[:40]!r}")
            r = await http.post("/messages", cookies=cookie, content=b"z" * (FRAME + 1))
            check("over-limit body refused with 413", r.status_code == 413, str(r.status_code))

        async def stream():
            nonlocal key, desk, cookie, again
            # A stream that sits idle, as an event stream does between events.
            async def stream(ws, msg):
                if msg.get("type") != "http_stream_request":
                    return await reply(ws, msg, b"not a stream", 400)
                rid = msg["request_id"]
                await ws.send(json.dumps({"type": "http_stream_start", "request_id": rid, "status": 200, "headers": {"Content-Type": "text/event-stream"}}))
                await ws.send(json.dumps({"type": "http_stream_chunk", "request_id": rid, "body": base64.b64encode(b"data: one\n\n").decode()}))
                await asyncio.sleep(idle)
                await ws.send(json.dumps({"type": "http_stream_chunk", "request_id": rid, "body": base64.b64encode(b"data: two\n\n").decode()}))
                await ws.send(json.dumps({"type": "http_stream_end", "request_id": rid}))

            desk.handler = stream
            t0 = time.monotonic()
            async with http.stream("GET", "/events/stream", cookies=cookie, timeout=idle + 60) as s:
                text = (await s.aread()).decode()
            check(f"event stream survives {idle:.0f}s idle", "data: one" in text and "data: two" in text, f"{time.monotonic() - t0:.0f}s")

        async def dashboard():
            nonlocal key, desk, cookie, again
            # Dashboard sign-in and static paths.
            r = await http.post("/auth", data={"token": key})
            check("sign-in sets the cookie", r.status_code == 303 and "rw_token=" in r.headers.get("set-cookie", ""), str(r.status_code))
            http.cookies.clear()  # over HTTPS the jar keeps the Secure cookie; the checks below set their own
            check("auth/check with cookie is 204", (await http.get("/auth/check", cookies=cookie)).status_code == 204)
            check("auth/check without cookie is 401", (await http.get("/auth/check")).status_code == 401)
            r = await http.get("/dashboard")
            check("dashboard without cookie redirects to /", r.status_code == 302 and r.headers.get("location") == "/", str(r.status_code))
            r = await http.get("/dashboard", cookies=cookie)
            check("dashboard with cookie serves the page", r.status_code == 200 and "<html" in r.text.lower(), str(r.status_code))
            r = await http.get("/favicon.ico")
            check("favicon served", r.status_code == 200, str(r.status_code))

        async def oauth():
            nonlocal key, desk, cookie, again
            # OAuth discovery and registration.
            r = await http.get("/.well-known/oauth-authorization-server")
            check("oauth metadata", r.status_code == 200 and "registration_endpoint" in r.json(), str(r.status_code))
            r = await http.post("/oauth/register", json={"redirect_uris": ["https://client.example/callback"]})
            check("oauth DCR is 201", r.status_code == 201, str(r.status_code))

        async def pairing():
            nonlocal key, desk, cookie, again
            # Pairing records the claimant's address (rate limits and the owner's
            # same-network hint read it). A caller must not choose it, neither
            # with its own edge secret nor its own CF-Connecting-IP.
            owner = key  # a new key here would spend the 3-a-minute new-key limit rotate needs

            async def claim(extra: dict) -> tuple[int, str]:
                p = (await http.post("/api/v1/pair", headers={"Authorization": f"Bearer {owner}"})).json()
                r = await http.post("/api/v1/pair/claim", json={"code": p["code"], "device_name": "conformance"}, headers=extra)
                v = (await http.get(f"/api/v1/pair/{p['pair_id']}", headers={"Authorization": f"Bearer {owner}"})).json()
                return r.status_code, v.get("claim_ip", "")

            status, real_ip = await claim({})
            check("pairing claim records an address", status == 200 and real_ip != "", f"{status}")
            status, ip = await claim({"X-Repowire-Edge-Secret": "forged-" + "x" * 40, "CF-Connecting-IP": "203.0.113.77"})
            # Cloudflare's edge refuses a client-supplied CF-Connecting-IP itself
            # (403, error code 1000); elsewhere the relay must ignore it.
            check("forged CF-Connecting-IP never chooses the address", status == 403 or ip == real_ip, f"{status} {'same' if ip == real_ip else 'differs'}")
            # A forged secret with the other address headers a proxy might set.
            status, ip = await claim({"X-Repowire-Edge-Secret": "forged-" + "x" * 40, "X-Forwarded-For": "203.0.113.78", "X-Real-IP": "203.0.113.79", "True-Client-IP": "203.0.113.80"})
            check("forged edge secret never chooses the address", status == 200 and ip == real_ip, f"{status} {'same' if ip == real_ip else 'differs'}")

        async def replace():
            nonlocal key, desk, cookie, again
            # Same install replaces itself: the old socket closes 4000.
            again = await Daemon(base, key, "desk").connect()
            code, reason = await desk.closed(10)
            check("same install reconnecting closes the old socket 4000", code == 4000, f"{code} {reason}")

        async def errors():
            nonlocal key, desk, cookie, again
            # Refusals clients read, in the Go relay's shapes: a browser with no
            # key goes to the landing page; errors are {"detail": ...}.
            r = await http.get("/peers")
            check("a request with no key redirects to /", r.status_code == 302 and r.headers.get("location") == "/", f"{r.status_code} {r.headers.get('location')}")
            r = await http.get("/peers", headers={"X-API-Key": new_key()})
            check("a request with no daemon connected is 502 with a detail", r.status_code == 502 and r.json().get("detail") == "No daemon connected", f"{r.status_code} {r.text[:60]}")

        async def rotate():
            nonlocal key, desk, cookie, again
            # Rotation with a 1 s overlap: the old key's socket closes 4001.
            r = await http.post("/api/v1/keys/rotate", headers={"Authorization": f"Bearer {key}"}, json={"overlap_seconds": 1})
            rotated = r.status_code == 200 and r.json().get("api_key", "").startswith("rw_")
            check("rotate", rotated, str(r.status_code) + (" (new-key limit: 3 a minute per client; rerun later)" if r.status_code == 429 else ""))
            if not rotated:
                return
            # The successor key belongs to its predecessor's tenant: it sees the daemon the old key dialed.
            r = await http.get("/api/v1/daemons", headers={"X-API-Key": r.json()["api_key"]})
            check("a rotated key's successor sees its predecessor's daemons", r.status_code == 200 and any(d.get("daemon_id") == "desk" for d in r.json()), f"{r.status_code} {r.text[:80]}")
            code, reason = await again.closed(15)
            check("rotated key's socket closes 4001 at overlap end", code == 4001, f"{code} {reason}")
            check("rotated-away key now refused 401", await dial_status(base, key, "desk2") == 401)
            # The same validate() decides a dashboard sign-in.
            r = await http.post("/auth", data={"token": key})
            check("sign-in refuses a rotated-away key", r.status_code == 303 and r.headers.get("location") == "/?error=invalid_key", f"{r.status_code} {r.headers.get('location')}")

        async def registry():
            # The dial refusal and the daemons list, byte for byte as Go writes
            # them: map keys sorted, HTML characters escaped, a trailing newline.
            owner = new_key()  # its own tenant: earlier sections may have rotated theirs away
            first = await Daemon(base, owner, "%3Cdesk%3E", "install-one").connect()  # the id is "<desk>"
            try:
                await websockets.connect(f"{base.replace('http', 'ws', 1)}/ws/relay?daemon_id=%3Cdesk%3E&install=install-two", additional_headers={"Authorization": f"Bearer {owner}"})
                status, ctype, body = 101, "", b""
            except websockets.InvalidStatus as e:
                status, ctype, body = e.response.status_code, e.response.headers.get("content-type", ""), e.response.body
            want = b'{"detail":"Another machine is connected as \\u003cdesk\\u003e; give this machine another name (its hostname)","error":"machine_id_taken","machine":"\\u003cdesk\\u003e"}\n'
            check("dial refusal 409 is Go's exact body", status == 409 and ctype == "application/json" and body == want, f"{status} {ctype} {body[:60]!r}")
            again = await Daemon(base, owner, "%3Cdesk%3E", "install-one").connect()
            await first.closed(15)
            r = await http.get("/api/v1/daemons", headers={"X-API-Key": owner})
            raw = r.content
            rows = r.json() if r.status_code == 200 else []
            check("daemons lists a replaced daemon once, Go's key order", r.status_code == 200 and [d.get("daemon_id") for d in rows] == ["<desk>"] and raw.startswith(b'[{"connected_at":"') and raw.endswith(b'","daemon_id":"\\u003cdesk\\u003e"}]\n'), f"{r.status_code} {raw[:80]!r}")
            await again.close()

        async def machines():
            # Home election and targeting (rfcs/machines.md): the first machine
            # with an inbox becomes home, requests naming no machine go there,
            # ?machine= names another, and an offline home is never replaced.
            owner = new_key()  # its own tenant: earlier sections may have rotated theirs away
            auth = {"Authorization": f"Bearer {owner}"}

            async def acked(d: Daemon, n: int) -> dict:
                for _ in range(50):
                    acks = [m for m in d.seen if m.get("type") == "machine_hello_ack"]
                    if len(acks) >= n:
                        return acks[n - 1]
                    await asyncio.sleep(0.1)
                raise RuntimeError(f"no machine_hello_ack #{n}")

            async def answer_as(name: str):
                async def handler(ws, msg):
                    await reply(ws, msg, json.dumps({"machine": name, "query": msg.get("query_string", "")}).encode())
                return handler

            hello = {"type": "machine_hello", "kind": "daemon", "backends": ["claude-code"], "capabilities": {"inbox": True}, "version": "conformance", "schema": 1}
            alpha = await Daemon(base, owner, "alpha", "install-alpha").connect()
            alpha.handler = await answer_as("alpha")
            await alpha.ws.send(json.dumps(hello))
            ack = await acked(alpha, 1)
            beta = await Daemon(base, owner, "beta", "install-beta").connect()
            beta.handler = await answer_as("beta")
            await beta.ws.send(json.dumps(hello))
            back = await acked(beta, 1)
            check("first machine with an inbox becomes home", ack.get("home") is True and back.get("home") is False and back.get("home_id") == "alpha", f"{ack} {back}")
            r = await http.get("/api/v1/machines", headers=auth)
            rows = {m["id"]: m for m in r.json().get("machines", [])} if r.status_code == 200 else {}
            check("machines lists each machine, home marked", r.json().get("home_id") == "alpha" and rows.get("alpha", {}).get("home") is True and rows.get("beta", {}).get("capabilities") == {"inbox": True}, f"{r.status_code} {sorted(rows)}")
            r = await http.get("/peers", headers=auth)
            check("a request naming no machine goes to home", r.status_code == 200 and r.json().get("machine") == "alpha", f"{r.status_code} {r.text[:80]}")
            r = await http.get("/peers?machine=beta&b=2&a=1", headers=auth)
            got = r.json() if r.status_code == 200 else {}
            check("?machine= names the machine and leaves the query", got.get("machine") == "beta" and got.get("query") == "a=1&b=2", f"{r.status_code} {got}")
            r = await http.put("/api/v1/machines/home", headers=auth, json={"id": "beta"})
            moved = r.status_code == 200 and (await acked(alpha, 2)).get("home_id") == "beta" and (await acked(beta, 2)).get("home") is True
            check("moving home tells every machine", moved, f"{r.status_code} {r.text.strip()}")
            await beta.close()
            await asyncio.sleep(0.5)
            r = await http.get("/peers", headers=auth)
            body = r.json() if r.headers.get("content-type", "").startswith("application/json") else {}
            check("home offline is 503 home_offline, never another machine", r.status_code == 503 and body.get("error") == "home_offline" and body.get("machines") == ["alpha"], f"{r.status_code} {r.text[:120]}")
            await alpha.close()

        # A section that cannot run (an endpoint missing, say) fails, and the next still runs.
        for name, section in [("health", health), ("handshake", handshake), ("tunnel", tunnel), ("stream", stream), ("dashboard", dashboard), ("oauth", oauth), ("pairing", pairing), ("replace", replace), ("errors", errors), ("rotate", rotate), ("registry", registry), ("machines", machines)]:
            try:
                await section()
            except Exception as e:  # noqa: BLE001
                check(f"{name} section ran", False, f"{type(e).__name__}: {e}"[:200])

async def run_held(base: str) -> None:
    # A relay held for a rollback (RELAY_HOLD=1, stage 1 and native alike)
    # answers everything 503 with Retry-After, so daemons back off and nothing
    # writes the state being copied back.
    async with httpx.AsyncClient(base_url=base, timeout=60, follow_redirects=False) as http:
        for name, req in [
            ("health", lambda: http.get("/health")),
            ("an API request", lambda: http.get("/api/v1/daemons", headers={"X-API-Key": new_key()})),
            ("a pairing claim", lambda: http.post("/api/v1/pair/claim", json={"code": "x", "device_name": "held"})),
        ]:
            r = await req()
            check(f"held: {name} is 503 with Retry-After", r.status_code == 503 and r.headers.get("retry-after") == "30", f"{r.status_code} {r.headers.get('retry-after')}")
        check("held: a daemon's dial is 503", await dial_status(base, new_key(), "desk") == 503)


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("url")
    p.add_argument("--idle", type=float, default=5, help="idle gap in the event stream; 110 proves the 100 s edge limit")
    p.add_argument("--held", action="store_true", help="the relay is held (RELAY_HOLD=1): run only the hold checks")
    p.add_argument("--expect", help="file, or directory of *.expected files, of check names that must pass (one per line, # comments); the rest are reported, not failed")
    a = p.parse_args()
    if "relay.repowire.io" in a.url:
        sys.exit("refusing: never run against the production relay")
    asyncio.run(run_held(a.url.rstrip("/")) if a.held else run(a.url.rstrip("/"), a.idle))
    failed = [n for n, ok, _ in RESULTS if not ok]
    print(f"\n{len(RESULTS) - len(failed)}/{len(RESULTS)} passed")
    if not a.expect:
        sys.exit(1 if failed else 0)
    # A ratchet for a relay still being built: the listed checks must pass, and
    # a check that newly passes is reported so it can be added to the list.
    files = sorted(Path(a.expect).glob("*.expected")) if Path(a.expect).is_dir() else [Path(a.expect)]
    expected = {ln.split("#")[0].strip() for f in files for ln in f.read_text().splitlines()} - {""}
    passed = {n for n, ok, _ in RESULTS if ok}
    for n in sorted(passed - expected):
        print(f"NEW   {n}  (passes now: add it to {a.expect})")
    missing = sorted(expected - passed)
    for n in missing:
        print(f"LOST  {n}")
    sys.exit(1 if missing else 0)


if __name__ == "__main__":
    main()
