"""Platform conformance for a relay URL: the surfaces daemons, browsers and
apps depend on, checked from outside. Run the same checks against a local Go
relay, `wrangler dev` and the Cloudflare shadow; the results must match.

    uv run --with websockets --with httpx python scripts/relay-conformance.py URL [--idle SECONDS] [--expect FILE] [--held]
    uv run --with websockets --with httpx python scripts/relay-conformance.py URL --smoke [--issuer URL] [--relay cloudflare]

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
or give it a real key: it rotates the keys it makes. The one exception is
--smoke: read-only requests an anonymous client may send, for the cutover's
checks on production.
"""

import argparse
import asyncio
import base64
import hashlib
import html
import json
import re
import secrets
import sys
import time
import urllib.parse
from collections.abc import Awaitable, Callable
from pathlib import Path

import httpx
import websockets

FRAME = 16 << 20  # daemonFrameLimit; the relay refuses larger frames
RESULTS: list[tuple[str, bool, str]] = []
# The access matrix (lane B): with ACCESS_DUMP set, the section writes what it
# saw, so ACCESS_GO can be read from a Go relay rather than written by hand.
ACCESS_DUMP: str | None = None
# Each row: the status Go answers for none, owner, device, rotated, revoked,
# guest ("a|b" accepts either: a limit that runs before any credential is read
# answers 429 by this suite's order, not by access).
ACCESS_CREDS = ("none", "owner", "device", "rotated", "revoked", "guest")
ACCESS_GO: dict[str, str] = {
    "GET /health": "200 200 200 200 200 200",
    "POST /auth": "303 303 303 303 303 303",
    "GET /auth/check (cookie)": "401 204 204 401 401 401",
    "GET /dashboard (cookie)": "302 200 200 302 302 302",
    "GET /events/stream": "401 200 200 401 401 401",
    "GET /peers/alice/pane/stream (cookie)": "401 200 200 401 401 401",
    "GET /peers": "302 200 200 401 401 302",
    "GET /peers (cookie)": "302 200 200 302 302 302",
    "GET /ws/relay": "401 101 403 401 401 401",
    "GET /d/{key}/peers": "401 200 200 401 401 401",
    "POST /push/devices/verify": "401 403 403 401 401 401",
    "POST /api/v1/register": "200 200 200 200 200 200",
    "POST /api/v1/keys/rotate": "401 400 403 401 401 401",
    "POST /api/v1/keys/revoke-previous": "401 200 403 401 401 401",
    "GET /api/v1/devices": "401 200 403 401 401 401",
    "DELETE /api/v1/devices/key_none": "401 404 403 401 401 401",
    "POST /api/v1/pair": "401 200 403 401 401 401",
    # Go's claimPairing (and native's) spends the client's claim limit before
    # it reads anything: a 429 is "not reached", whatever earlier sections spent.
    "POST /api/v1/pair/claim": "404|429 404|429 404|429 404|429 404|429 404|429",
    "POST /api/v1/pair/collect": "404 404 404 404 404 404",
    "GET /api/v1/pair/{pair}": "401 200 403 401 401 401",
    "POST /api/v1/pair/{pair}/approve": "401 410 403 401 401 401",
    "GET /api/v1/daemons": "401 200 200 401 401 401",
    "GET /api/v1/machines": "401 200 200 401 401 401",
    "PUT /api/v1/machines/home": "401 404 404 401 401 401",
    "POST /api/v1/share": "401 200 200 401 401 401",
    "GET /api/v1/share": "401 200 200 401 401 401",
    "DELETE /api/v1/share/sh_none": "401 404 404 401 401 401",
    "GET /s/{sid}": "404 404 404 404 404 200",
    "GET /s/{sid}/stream": "404 404 404 404 404 200",
    "POST /s/{sid}/ask": "404 404 404 404 404 200",
    "GET /s/{expired}": "404 404 404 404 404 404",
    "GET /s/{expired}/stream": "404 404 404 404 404 404",
    "POST /s/{expired}/ask": "404 404 404 404 404 404",
    "GET /s/{revoked}": "404 404 404 404 404 404",
    "GET /s/{revoked}/stream": "404 404 404 404 404 404",
    "POST /s/{revoked}/ask": "404 404 404 404 404 404",
    "POST /mcp": "401 401 401 401 401 401",
    "GET /.well-known/oauth-protected-resource": "200 200 200 200 200 200",
    "GET /.well-known/oauth-protected-resource/mcp": "200 200 200 200 200 200",
    "GET /.well-known/oauth-authorization-server": "200 200 200 200 200 200",
    "POST /oauth/register": "201|429 201|429 201|429 201|429 201|429 201|429",
    "GET /oauth/authorize (cookie)": "400 400 400 400 400 400",
    "POST /oauth/authorize (cookie)": "400 400 400 400 400 400",
    "POST /oauth/token": "400 400 400 400 400 400",
    "POST /oauth/revoke": "200 200 200 200 200 200",
    "GET /oauth/connections (cookie)": "200 200 200 200 200 200",
    "POST /oauth/connections (cookie)": "403 403 403 403 403 403",
}
# Where native answers differently on purpose. Every entry says why.
ACCESS_NATIVE: dict[str, str] = {
    # Retired on native (decision, 2026-12-15): the relay Worker does not serve
    # /d/; production routes it to a 410 stub that logs nothing.
    "GET /d/{key}/peers": "404 404 404 404 404 404",
    # Retired on native (#665): the daemon's pane view is gone, but daemons
    # from before still serve it, so native refuses the path itself, before
    # any key lookup, rather than let the plain tunnel open it to every key.
    "GET /peers/alice/pane/stream (cookie)": "404 404 404 404 404 404",
}


def access_want(row: dict[str, str], name: str) -> dict[str, set[int]] | None:
    cells = row.get(name)
    return None if cells is None else {c: {int(x) for x in cell.split("|")} for c, cell in zip(ACCESS_CREDS, cells.split())}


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


class StubAPNs:
    """A stand-in for Apple's push service, for a relay whose APNS_ENDPOINT
    points here: records every push, and refuses a token with the (status,
    reason) set for it in refuse."""

    def __init__(self, port: int):
        import http.server
        import threading

        self.requests: list[dict] = []
        self.refuse: dict[str, tuple[int, str]] = {}
        stub = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                token = self.path.rsplit("/", 1)[-1]
                stub.requests.append({"path": self.path, "token": token, "headers": {k.lower(): v for k, v in self.headers.items()}, "body": json.loads(body or b"{}")})
                status, reason = stub.refuse.get(token, (200, ""))
                reply = {"reason": reason} if reason else None
                self.send_response(status)
                data = json.dumps(reply).encode() if reply else b""
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, *args):
                pass

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", port), Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def to(self, token: str, push_type: str) -> list[dict]:
        return [r for r in self.requests if r["token"] == token and r["headers"].get("apns-push-type") == push_type]

    async def wait_for(self, token: str, push_type: str, timeout: float = 10) -> dict | None:
        for _ in range(int(timeout * 20)):
            if found := self.to(token, push_type):
                return found[-1]
            await asyncio.sleep(0.05)
        return None


def es256_token_ok(bearer: str, key_pem: str | None) -> tuple[bool, str]:
    """An APNs provider token: an ES256 JWT with kid and iss/iat, its
    signature checked when the relay's throwaway key is given."""
    def part(seg: str) -> bytes:
        return base64.urlsafe_b64decode(seg + "=" * (-len(seg) % 4))

    try:
        h, c, sig = bearer.removeprefix("bearer ").split(".")
        header, claims = json.loads(part(h)), json.loads(part(c))
    except Exception as e:  # noqa: BLE001
        return False, f"not a JWT: {e}"
    if header.get("alg") != "ES256" or not header.get("kid") or not claims.get("iss") or not isinstance(claims.get("iat"), int):
        return False, f"{header} {claims}"
    if not key_pem:
        return True, "shape only"
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import ec, utils

    raw = part(sig)
    if len(raw) != 64:
        return False, f"signature is {len(raw)} bytes, not r||s"
    der = utils.encode_dss_signature(int.from_bytes(raw[:32], "big"), int.from_bytes(raw[32:], "big"))
    try:
        serialization.load_pem_private_key(key_pem.encode(), None).public_key().verify(der, f"{h}.{c}".encode(), ec.ECDSA(hashes.SHA256()))
    except Exception as e:  # noqa: BLE001
        return False, f"bad signature: {type(e).__name__}"
    return True, "signature verified"


async def next_frame(daemon: "Daemon", match, timeout: float = 10) -> dict | None:
    for _ in range(int(timeout * 20)):
        if found := [m for m in daemon.seen if match(m)]:
            return found[-1]
        await asyncio.sleep(0.05)
    return None


async def mcp_rpc(http: httpx.AsyncClient, bearer: str, method: str, params: dict) -> tuple[int, dict]:
    r = await http.post("/mcp", json={"jsonrpc": "2.0", "id": 1, "method": method, "params": params}, headers={"Authorization": f"Bearer {bearer}", "Accept": "application/json, text/event-stream"})
    try:
        return r.status_code, r.json()
    except ValueError:
        return r.status_code, {}


# One registered client per relay, reused by every grant: registration is
# limited (Go: 5 at once per client network, then one a minute), and the
# access matrix spends most of that allowance.
OAUTH_CLIENTS: dict[str, dict] = {}


async def oauth_grant(http: httpx.AsyncClient, base: str, key: str) -> dict:
    """The connector journey a client such as claude.ai takes, for key's
    tenant (its daemon online): DCR, consent with the relay secret in its own
    browser (cookie jar), PKCE code exchange. Returns the token answer with
    the client id and the exchange's status."""
    redirect = "https://client.example/callback"
    resource = base + "/mcp"
    if base not in OAUTH_CLIENTS:
        r = await http.post("/oauth/register", json={"redirect_uris": [redirect], "client_name": "conformance", "token_endpoint_auth_method": "none"})
        if r.status_code != 201:
            raise RuntimeError(f"client registration {r.status_code}")
        OAUTH_CLIENTS[base] = r.json()
    c = OAUTH_CLIENTS[base]
    verifier = secrets.token_urlsafe(48)
    challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
    state = secrets.token_urlsafe(12)
    async with httpx.AsyncClient(base_url=base, timeout=60, follow_redirects=False) as browser:
        q = {"response_type": "code", "client_id": c["client_id"], "redirect_uri": redirect, "code_challenge": challenge, "code_challenge_method": "S256", "scope": "agents:read agents:write", "state": state, "resource": resource}
        page = await browser.get("/oauth/authorize", params=q)
        request_id = re.search(r'name="request" value="([^"]+)"', page.text)
        if page.status_code != 200 or not request_id:
            raise RuntimeError(f"consent page {page.status_code}")
        r = await browser.post("/oauth/authorize", data={"request": html.unescape(request_id.group(1)), "decision": "allow", "relay_secret": key})
    back = urllib.parse.urlparse(r.headers.get("location", ""))
    got = dict(urllib.parse.parse_qsl(back.query))
    if r.status_code != 303 or got.get("state") != state or "code" not in got:
        alert = re.search(r'<p role="alert">(.*?)</p>', r.text)  # the consent page's refusal
        raise RuntimeError(f"consent {r.status_code} {r.headers.get('location', '')[:80]}{html.unescape(alert.group(1)) if alert else r.text[:80]}")
    t = await http.post("/oauth/token", data={"grant_type": "authorization_code", "code": got["code"], "redirect_uri": redirect, "client_id": c["client_id"], "code_verifier": verifier, "resource": resource})
    return {"client": c["client_id"], "status": t.status_code, **(t.json() if t.status_code == 200 else {})}


async def pair_device(http: httpx.AsyncClient, owner_key: str, name: str) -> dict:
    """A device key for owner_key's tenant, paired end to end (open, claim,
    approve, collect). Returns the collect answer: api_key and key_id."""
    owner = {"Authorization": f"Bearer {owner_key}"}
    p = (await http.post("/api/v1/pair", headers=owner)).json()
    # Claims are limited per client (10, then one every 6 s, on both
    # relays); earlier sections spend the burst, so wait out a 429.
    for _ in range(4):
        r = await http.post("/api/v1/pair/claim", json={"code": p["code"], "device_name": name})
        if r.status_code != 429:
            break
        await asyncio.sleep(7)
    if r.status_code != 200:
        raise RuntimeError(f"pairing claim {r.status_code} {r.text[:80]}")
    c = r.json()
    await http.post(f"/api/v1/pair/{p['pair_id']}/approve", headers=owner, json={"approve": True})
    r = await http.post("/api/v1/pair/collect", json={"claim_secret": c["claim_secret"], "wait": 0})
    got = r.json() if r.status_code == 200 else {}
    if not got.get("api_key"):
        raise RuntimeError(f"pairing collect {r.status_code} {r.text[:80]}")
    return got


async def mcp_bearer(http: httpx.AsyncClient, base: str, key: str) -> str:
    """An MCP bearer for key's tenant. A relay in MCP test auth (native under
    wrangler dev or CI) takes the key itself; otherwise the OAuth flow."""
    status, _ = await mcp_rpc(http, key, "initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "conformance", "version": "1"}})
    if status == 200:
        return key
    g = await oauth_grant(http, base, key)
    if g["status"] != 200:
        raise RuntimeError(f"token exchange refused ({g['status']})")
    return g["access_token"]


async def run(base: str, idle: float, apns_stub: int | None = None, apns_key: str | None = None, mcp_test_auth: bool = False, only: set[str] | None = None, crossing_runs: int = 1) -> None:
    async with httpx.AsyncClient(base_url=base, timeout=60, follow_redirects=False) as http:
        key = desk = cookie = again = None

        # Sections register themselves and run in the order they are defined;
        # one that raises fails alone and the next still runs. A lane adds its
        # sections under its own marker at the end, never in the middle, so
        # two lanes' PRs never touch the same lines. A section there must not
        # depend on state left by another lane's (take a new_key()).
        sections: list[tuple[str, Callable[[], Awaitable[None]]]] = []

        def section(name: str) -> Callable[[Callable[[], Awaitable[None]]], Callable[[], Awaitable[None]]]:
            def register(fn: Callable[[], Awaitable[None]]) -> Callable[[], Awaitable[None]]:
                sections.append((name, fn))
                return fn

            return register

        @section("health")
        async def health():
            nonlocal key, desk, cookie, again
            r = await http.get("/health")
            check("health", r.status_code == 200 and r.json().get("status") == "ok", f"{r.status_code} {r.text.strip()}")

        @section("handshake")
        async def handshake():
            nonlocal key, desk, cookie, again
            # Handshake refusals the daemon reads by status.
            check("dial without key is 401", await dial_status(base, None, "nokey") == 401)
            key = new_key()
            desk = await Daemon(base, key, "desk").connect()
            await wait_listed(http, key, "desk")
            check("dial as a taken id from another install is 409", await dial_status(base, key, "desk", "other-install") == 409)

        @section("tunnel")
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

        @section("stream")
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

        @section("dashboard")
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

        @section("oauth")
        async def oauth():
            nonlocal key, desk, cookie, again
            # OAuth discovery and registration.
            r = await http.get("/.well-known/oauth-authorization-server")
            check("oauth metadata", r.status_code == 200 and "registration_endpoint" in r.json(), str(r.status_code))
            r = await http.post("/oauth/register", json={"redirect_uris": ["https://client.example/callback"]})
            check("oauth DCR is 201", r.status_code == 201, str(r.status_code))

        @section("oauth flow")
        async def oauth_flow():
            # The whole connector journey a client such as claude.ai takes: DCR,
            # consent with the relay secret (its daemon online), PKCE code
            # exchange, MCP tools/list, refresh, refresh-reuse revoking the
            # family, and revoke. Each browser is its own cookie jar.
            owner = new_key()
            daemon = await Daemon(base, owner, "oauth-desk").connect()
            await wait_listed(http, owner, "oauth-desk")
            resource = base + "/mcp"

            def grant() -> Awaitable[dict]:
                return oauth_grant(http, base, owner)

            async def tools(access: str) -> tuple[int, list[str]]:
                h = {"Authorization": f"Bearer {access}", "Accept": "application/json, text/event-stream", "Content-Type": "application/json"}
                r = await http.post("/mcp", headers=h, json={"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {}})
                names = [t["name"] for t in r.json().get("result", {}).get("tools", [])] if r.status_code == 200 else []
                return r.status_code, names

            def refresh(g: dict, token: str):
                return http.post("/oauth/token", data={"grant_type": "refresh_token", "refresh_token": token, "client_id": g["client"], "resource": resource})

            try:
                g = await grant()
                check("oauth flow: consent and PKCE exchange issue tokens", g["status"] == 200 and bool(g.get("access_token")) and bool(g.get("refresh_token")), str(g["status"]))
                status, names = await tools(g["access_token"])
                check("oauth flow: MCP tools/list with the access token", status == 200 and len(names) > 0, f"{status} {len(names)} tools")
                r = await refresh(g, g["refresh_token"])
                fresh = r.json() if r.status_code == 200 else {}
                check("oauth flow: refresh issues new tokens", r.status_code == 200 and fresh.get("refresh_token") not in (None, g["refresh_token"]), str(r.status_code))
                r = await refresh(g, g["refresh_token"])
                check("oauth flow: a reused refresh token is refused", r.status_code == 400 and r.json().get("error") == "invalid_grant", f"{r.status_code} {r.text[:60]}")
                status, _ = await tools(fresh.get("access_token", ""))
                check("oauth flow: refresh reuse revokes the whole grant", status == 401, str(status))
                g = await grant()
                r = await http.post("/oauth/revoke", data={"token": g["refresh_token"], "client_id": g["client"]})
                status, _ = await tools(g["access_token"])
                check("oauth flow: revoke ends the grant", r.status_code == 200 and status == 401, f"revoke {r.status_code}, then MCP {status}")
                # Native only, on purpose (relay.md, intentional differences): a
                # key in its rotation overlap still connects daemons but no
                # longer approves apps, since a rotation often answers a leak.
                # Go approves with it until the overlap ends.
                if (await http.get("/health")).headers.get("x-repowire-relay") == "native":
                    r = await http.post("/api/v1/keys/rotate", headers={"Authorization": f"Bearer {owner}"}, json={"keep_shares": True})
                    try:
                        await grant()
                        refused = "approved"
                    except RuntimeError as e:
                        refused = str(e)
                    check("native: consent refuses a key in its rotation overlap", r.status_code == 200 and refused.startswith("consent 409"), f"rotate {r.status_code}, {refused}")
            finally:
                await daemon.close()

        @section("pairing")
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
            # On Cloudflare, the edge's own view of this client is the truth the
            # recorded address must match (the Worker vouches for it to the
            # relay). Off Cloudflare there is no trace, so the check is skipped.
            trace = await http.get("/cdn-cgi/trace")
            edge_ip = next((line[3:] for line in trace.text.splitlines() if line.startswith("ip=")), "") if trace.status_code == 200 else ""
            if edge_ip:
                check("pairing claim records the caller's address as Cloudflare's edge sees it", real_ip == edge_ip, "same" if real_ip == edge_ip else "differs")
            status, ip = await claim({"X-Repowire-Edge-Secret": "forged-" + "x" * 40, "CF-Connecting-IP": "203.0.113.77"})
            # Cloudflare's edge refuses a client-supplied CF-Connecting-IP itself
            # (403, error code 1000); elsewhere the relay must ignore it.
            check("forged CF-Connecting-IP never chooses the address", status == 403 or ip == real_ip, f"{status} {'same' if ip == real_ip else 'differs'}")
            # A forged secret with the other address headers a proxy might set.
            status, ip = await claim({"X-Repowire-Edge-Secret": "forged-" + "x" * 40, "X-Forwarded-For": "203.0.113.78", "X-Real-IP": "203.0.113.79", "True-Client-IP": "203.0.113.80"})
            check("forged edge secret never chooses the address", status == 200 and ip == real_ip, f"{status} {'same' if ip == real_ip else 'differs'}")

        @section("replace")
        async def replace():
            nonlocal key, desk, cookie, again
            # Same install replaces itself: the old socket closes 4000.
            again = await Daemon(base, key, "desk").connect()
            code, reason = await desk.closed(10)
            check("same install reconnecting closes the old socket 4000", code == 4000, f"{code} {reason}")

        @section("errors")
        async def errors():
            nonlocal key, desk, cookie, again
            # Refusals clients read, in the Go relay's shapes: a browser with no
            # key goes to the landing page; errors are {"detail": ...}.
            r = await http.get("/peers")
            check("a request with no key redirects to /", r.status_code == 302 and r.headers.get("location") == "/", f"{r.status_code} {r.headers.get('location')}")
            r = await http.get("/peers", headers={"X-API-Key": new_key()})
            check("a request with no daemon connected is 502 with a detail", r.status_code == 502 and r.json().get("detail") == "No daemon connected", f"{r.status_code} {r.text[:60]}")

        @section("rotate")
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

        @section("registry")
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

        @section("machines")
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

        @section("push")
        async def push():
            # Push (lane D). Any relay: the verify endpoint's refusals, and a
            # daemon's push frame answered under its id (with push off, the
            # answer is an error). With --apns-stub (the relay's APNS_ENDPOINT
            # pointing at it): the possession challenge, verify binding, delivery,
            # tenant isolation, dead tokens, delete, and the rate limit.
            pkey = new_key()
            auth = {"X-API-Key": pkey}
            r = await http.post("/push/devices/verify", json={"token": "ab" * 32, "nonce": "pv_x"})
            check("push verify without key is 401", r.status_code == 401, str(r.status_code))
            r = await http.post("/push/devices/verify", json={"token": "ab" * 32}, headers=auth)
            check("push verify without nonce is 400", r.status_code == 400 and "detail" in r.json(), f"{r.status_code} {r.text[:80]}")
            r = await http.post("/push/devices/verify", json={"token": "ab" * 32, "nonce": "pv_" + secrets.token_urlsafe(24)}, headers=auth)
            check("push verify with no open challenge is 403", r.status_code == 403 and "detail" in r.json(), f"{r.status_code} {r.text[:80]}")

            phone = await Daemon(base, pkey, "phone-host").connect()
            registry: dict[str, str] = {}

            async def devices(ws, msg):
                body = json.loads(base64.b64decode(msg.get("body") or "") or b"{}")
                if msg["method"] == "POST" and msg["path"] == "/push/devices":
                    registry[body["token"]] = body.get("environment", "")
                elif msg["method"] == "DELETE" and msg["path"].startswith("/push/devices/"):
                    registry.pop(msg["path"].rsplit("/", 1)[-1], None)
                await reply(ws, msg, b'{"ok":true}')

            phone.handler = devices
            pushes = iter(range(1, 1000))

            async def push_frame(daemon, tokens, **extra):
                pid = f"conformance-push-{next(pushes)}"
                await daemon.ws.send(json.dumps({"type": "push", "id": pid, "push_id": pid, "title": "t", "body": "b", "thread_id": "th", "category": "cat",
                                                 "data": {"k": "v"}, "devices": [{"token": t, "environment": "sandbox"} for t in tokens], **extra}))
                return await next_frame(daemon, lambda m: m.get("type") == "push_result" and m.get("id") == pid)

            token = secrets.token_hex(32)
            result = await push_frame(phone, [token])
            check("push frame from a daemon gets a push_result", result is not None, json.dumps(result)[:120] if result else "no answer in 10s")
            if apns_stub is None:
                print("SKIP  push via a stub APNs (no --apns-stub)", flush=True)
                return
            stub = StubAPNs(apns_stub)
            try:
                check("push to an unverified token comes back unbound", result is not None and result.get("unbound_tokens") == [token] and "invalid_tokens" not in result, json.dumps(result)[:160])

                r = await http.post("/push/devices", json={"token": token, "environment": "sandbox"}, headers=auth)
                challenge = await stub.wait_for(token, "background")
                nonce = ((challenge or {}).get("body", {}).get("repowire") or {}).get("verify", "")
                check("push device registration through the tunnel opens a possession challenge",
                      r.status_code == 200 and challenge is not None and nonce.startswith("pv_") and challenge["headers"].get("apns-priority") == "5"
                      and challenge["body"].get("aps") == {"content-available": 1} and challenge["path"] == f"/3/device/{token}",
                      f"{r.status_code} {json.dumps(challenge)[:160] if challenge else 'no challenge push'}")
                if challenge:
                    ok, why = es256_token_ok(challenge["headers"].get("authorization", ""), apns_key)
                    check("APNs requests carry an ES256 provider token", ok and challenge["headers"].get("authorization", "").startswith("bearer "), why)
                other = new_key()
                r = await http.post("/push/devices/verify", json={"token": token, "nonce": nonce}, headers={"X-API-Key": other})
                check("push verify under another tenant's key is 403", r.status_code == 403, str(r.status_code))
                r = await http.post("/push/devices/verify", json={"token": token.upper(), "nonce": "pv_wrong"}, headers=auth)
                wrong = r.status_code
                r = await http.post("/push/devices/verify", json={"token": token.upper(), "nonce": nonce}, headers=auth)
                check("push device verify binds the token", wrong == 403 and r.status_code == 200 and r.json() == {"ok": True, "bound": True}, f"{wrong} then {r.status_code} {r.text[:80]}")
                r = await http.post("/push/devices/verify", json={"token": token, "nonce": nonce}, headers=auth)
                check("push challenge is spent once verified", r.status_code == 403, str(r.status_code))

                result = await push_frame(phone, [token])
                alert = await stub.wait_for(token, "alert")
                want = {"aps": {"alert": {"title": "t", "body": "b"}, "sound": "default", "thread-id": "th", "category": "cat"}, "repowire": {"k": "v"}}
                check("push reaches APNs for a bound token",
                      result == {"type": "push_result", "id": result and result["id"]} and alert is not None and alert["body"] == want
                      and alert["headers"].get("apns-collapse-id", "").startswith("conformance-push-") and alert["headers"].get("apns-topic"),
                      f"{json.dumps(result)[:100]} {json.dumps(alert)[:160] if alert else 'no alert'}")

                thief = await Daemon(base, other, "thief").connect()
                before = len(stub.to(token, "alert"))
                result = await push_frame(thief, [token])
                await asyncio.sleep(0.5)
                check("another tenant's push to a bound token comes back unbound", result is not None and result.get("unbound_tokens") == [token] and len(stub.to(token, "alert")) == before, json.dumps(result)[:160])
                await thief.close()

                stub.refuse[token] = (410, "Unregistered")
                result = await push_frame(phone, [token])
                again_result = await push_frame(phone, [token])
                check("APNs-dead token comes back invalid and unbinds", result is not None and result.get("invalid_tokens") == [token] and "error" not in result
                      and again_result is not None and again_result.get("unbound_tokens") == [token], f"{json.dumps(result)[:100]} then {json.dumps(again_result)[:100]}")
                stub.refuse.pop(token)

                # Bind a second token, delete it through the tunnel, and push.
                gone = secrets.token_hex(32)
                await http.post("/push/devices", json={"token": gone, "environment": "sandbox"}, headers=auth)
                c = await stub.wait_for(gone, "background")
                r = await http.post("/push/devices/verify", json={"token": gone, "nonce": (c or {}).get("body", {}).get("repowire", {}).get("verify", "")}, headers=auth)
                bound = r.status_code
                r = await http.delete(f"/push/devices/{gone}", headers=auth)
                await asyncio.sleep(0.5)
                result = await push_frame(phone, [gone])
                check("push device delete through the tunnel unbinds the token", bound == 200 and r.status_code == 200 and result is not None and result.get("unbound_tokens") == [gone], f"{bound} {r.status_code} {json.dumps(result)[:100]}")

                # A paired device verifies a token under its own key; revoking
                # the device drops the token with it (push_bindings.key_hash).
                # Pairing is lane B's: until it answers, only this check fails.
                try:
                    p = (await http.post("/api/v1/pair", headers=auth)).json()
                    claim = (await http.post("/api/v1/pair/claim", json={"code": p["code"], "device_name": "conformance phone"})).json()
                    await http.post(f"/api/v1/pair/{p['pair_id']}/approve", headers=auth, json={"approve": True})
                    device = (await http.post("/api/v1/pair/collect", json={"claim_secret": claim["claim_secret"]})).json()
                    held = secrets.token_hex(32)
                    await http.post("/push/devices", json={"token": held, "environment": "sandbox"}, headers={"X-API-Key": device["api_key"]})
                    c = await stub.wait_for(held, "background")
                    r = await http.post("/push/devices/verify", json={"token": held, "nonce": (c or {}).get("body", {}).get("repowire", {}).get("verify", "")}, headers={"X-API-Key": device["api_key"]})
                    bound = r.status_code
                    r = await http.delete(f"/api/v1/devices/{device['key_id']}", headers=auth)
                    result = await push_frame(phone, [held])
                    check("device revoke drops the push tokens it verified", bound == 200 and r.status_code == 200 and r.json().get("push_tokens_dropped") == 1
                          and result is not None and result.get("unbound_tokens") == [held], f"{bound} {r.status_code} {r.text[:80]} {json.dumps(result)[:80]}")
                except Exception as e:  # noqa: BLE001
                    check("device revoke drops the push tokens it verified", False, f"{type(e).__name__}: {e}"[:200])

                # Every reason APNs gives for a dead token unbinds it; any other
                # refusal is an error and keeps the binding (a second tenant, so
                # the first's rate window has room).
                second = new_key()
                desk2 = await Daemon(base, second, "phone-host-2").connect()
                desk2.handler = devices

                async def bind(t: str) -> int:
                    await http.post("/push/devices", json={"token": t, "environment": "sandbox"}, headers={"X-API-Key": second})
                    c = await stub.wait_for(t, "background")
                    r = await http.post("/push/devices/verify", json={"token": t, "nonce": (c or {}).get("body", {}).get("repowire", {}).get("verify", "")}, headers={"X-API-Key": second})
                    return r.status_code

                reasons = [(400, "BadDeviceToken"), (410, "Unregistered"), (400, "DeviceTokenNotForTopic")]
                dead = [secrets.token_hex(32) for _ in reasons]
                binds = [await bind(t) for t in dead]
                stub.refuse.update(zip(dead, reasons))
                result = await push_frame(desk2, dead)
                after = await push_frame(desk2, dead)
                check("every dead-token reason comes back invalid and unbinds", binds == [200] * 3 and result is not None and sorted(result.get("invalid_tokens", [])) == sorted(dead)
                      and "error" not in result and after is not None and sorted(after.get("unbound_tokens", [])) == sorted(dead), f"{binds} {json.dumps(result)[:120]}")

                kept = secrets.token_hex(32)
                bound = await bind(kept)
                refusals = [(400, "BadTopic"), (403, "InvalidProviderToken"), (429, "TooManyRequests"), (500, "InternalServerError"), (503, "ServiceUnavailable")]
                errors = []
                for status, reason in refusals:
                    stub.refuse[kept] = (status, reason)
                    r = await push_frame(desk2, [kept])
                    errors.append((r or {}).get("error") if r and "invalid_tokens" not in r and "unbound_tokens" not in r else json.dumps(r))
                stub.refuse.pop(kept)
                r = await push_frame(desk2, [kept])
                check("APNs refusals other than a dead token keep the binding", bound == 200 and errors == [f"APNs {s} {why}" for s, why in refusals]
                      and r is not None and set(r) == {"type", "id"}, f"{errors} then {json.dumps(r)[:80]}")
                await desk2.close()

                bearers = {q["headers"].get("authorization") for q in stub.requests}
                check("APNs provider token is reused across pushes", len(bearers) == 1, f"{len(bearers)} distinct tokens over {len(stub.requests)} requests")

                flood = await Daemon(base, new_key(), "flood").connect()
                answers = [await push_frame(flood, [secrets.token_hex(32)]) for _ in range(31)]
                errors = [(a or {}).get("error", "") for a in answers]
                check("31st push in a minute is rate limited", errors[-1] == "push rate limit exceeded" and "push rate limit exceeded" not in errors[:30], errors[-1] or "no error")
                await flood.close()
            finally:
                stub.server.shutdown()
                await phone.close()

        @section("tunnel rules")
        async def tunnel_rules():
            # Who reaches the tunnel and how: paths outside the daemon's roots,
            # a browser without a key, an app with a bad one, the caller's
            # deadline, and the owner-only pane view (Go), which native
            # refuses outright (#665).
            owner = new_key()  # its own tenant: earlier sections may have rotated theirs away
            jar = {"rw_token": owner}
            seen: list = []

            async def handler(ws, msg):
                seen.append(msg)
                if msg["type"] == "http_stream_request":
                    rid = msg["request_id"]
                    await ws.send(json.dumps({"type": "http_stream_start", "request_id": rid, "status": 200, "headers": {}}))
                    await ws.send(json.dumps({"type": "http_stream_end", "request_id": rid}))
                    return
                await ws.send(json.dumps({"type": "http_response", "request_id": msg["request_id"], "status": 200,
                                          "headers": {"Content-Type": "text/plain", "Content-Length": "999"}, "body": base64.b64encode(b"ok").decode()}))

            d = await Daemon(base, owner, "rules").connect()
            d.handler = handler
            r = await http.get("/not-a-daemon-path", cookies=jar)
            check("a path outside the daemon's roots is 404", r.status_code == 404 and r.text == "404 page not found\n", f"{r.status_code} {r.text[:40]!r}")
            r = await http.get("/peers")
            check("a browser without a key is sent to sign in (302 /)", r.status_code == 302 and r.headers.get("location") == "/", f"{r.status_code} {r.headers.get('location')}")
            r = await http.get("/peers", headers={"Authorization": "Bearer not-a-key"})
            check("an app with a bad key is 401 Invalid API key", r.status_code == 401 and r.text == '{"detail":"Invalid API key"}\n', f"{r.status_code} {r.text[:60]!r}")
            r = await http.get("/events/stream")
            check("event stream without a key is 401", r.status_code == 401 and r.text == '{"detail":"Unauthorized"}\n', f"{r.status_code} {r.text[:60]!r}")
            r = await http.get("/peers", cookies=jar)
            check("the daemon's Content-Length never reaches the caller", r.status_code == 200 and r.content == b"ok", f"{r.status_code} {r.content[:20]!r}")
            deadlines = []
            for asked in ("45", "500", "soon"):
                seen.clear()
                await http.get("/peers", cookies=jar, headers={"X-Repowire-Timeout": asked})
                deadlines.append(seen[-1].get("timeout_ms") if seen else None)
            check("X-Repowire-Timeout sets the deadline, capped at 90s", deadlines == [45000, 90000, 30000], str(deadlines))
            if (await http.get("/health")).headers.get("x-repowire-relay") == "native":
                # Old daemons still serve the pane view: no credential, and no
                # spelling the daemon's mux would read as it, reaches one.
                seen.clear()
                got = []
                for path in ("/peers/a%20b/pane/stream?rows=5", "/peers/x/pane", "/peers/x/%70ane/stream"):
                    for how in ({"headers": {"Authorization": f"Bearer {owner}"}}, {"cookies": jar}, {"headers": {"X-API-Key": new_key()}}, {}):
                        got.append((await http.get(path, **how)).status_code)
                check("native: pane paths are refused at the relay (old daemons never see them)", set(got) == {404} and not seen, f"{sorted(set(got))} seen={[m.get('path') for m in seen]}")
            else:
                r = await http.get("/peers/a%20b/pane/stream", headers={"Authorization": f"Bearer {owner}"})
                check("pane stream takes the cookie only", r.status_code == 401, str(r.status_code))
                seen.clear()
                r = await http.get("/peers/a%20b/pane/stream?rows=5", cookies=jar)
                req = seen[-1] if seen else {}
                check("pane stream reaches the daemon as one escaped segment", r.status_code == 200 and req.get("type") == "http_stream_request" and req.get("path") == "/peers/a%20b/pane/stream" and req.get("query_string") == "rows=5", f"{r.status_code} {req.get('path')} {req.get('query_string')}")
            # A dial that is not a WebSocket handshake is refused before it
            # can replace the connected daemon.
            r = await http.get("/ws/relay?daemon_id=rules&install=conformance", headers={"Authorization": f"Bearer {owner}"})
            seen.clear()
            r2 = await http.get("/peers", cookies=jar)
            check("a dial without Upgrade is 426 and leaves the daemon connected", r.status_code == 426 and r2.status_code == 200 and any(m.get("path") == "/peers" for m in seen), f"{r.status_code} {r2.status_code}")
            await d.close()

        @section("signin_origin")
        async def signin_origin():
            # Login CSRF (#1261): another site's form must not sign a browser in
            # to the attacker's key, and the sign-in page must not be framed.
            r = await http.post("/auth", data={"token": new_key()}, headers={"Origin": "https://attacker.example"})
            check("sign-in from another origin is refused", r.status_code == 403 and "set-cookie" not in r.headers, str(r.status_code))
            # A key with no daemon: the relay's own origin gets past the origin check to no_daemon.
            r = await http.post("/auth", data={"token": new_key()}, headers={"Origin": base.rstrip("/")})
            check("sign-in from the relay's own origin is not refused", r.status_code == 303, f"{r.status_code} {r.headers.get('location')}")
            r = await http.get("/")
            check("sign-in page cannot be framed", r.headers.get("x-frame-options") == "DENY" and "frame-ancestors 'none'" in r.headers.get("content-security-policy", ""), f"{r.headers.get('x-frame-options')} {r.headers.get('content-security-policy')}")

        # ---- lane A (tunnel, machines): new sections below this line ----

        @section("cross-machine")
        async def crossmachine():
            # Cross-machine requests between two daemons of one owner: the relay
            # re-issues machine_request as remote_request under its own id, with
            # from_machine from the sending connection, and only /remote/ paths
            # cross (rfcs/cross-machine-circles.md).
            owner = new_key()  # its own tenant: earlier sections may have rotated theirs away
            alpha = await Daemon(base, owner, "alpha", "install-alpha").connect()
            beta = await Daemon(base, owner, "beta", "install-beta").connect()

            async def frame_of(d: Daemon, kind: str, **match) -> dict:
                for _ in range(100):
                    for m in d.seen:
                        if m.get("type") == kind and all(m.get(k) == v for k, v in match.items()):
                            return m
                    await asyncio.sleep(0.1)
                raise RuntimeError(f"no {kind} {match}")

            async def answer(mid: str) -> tuple[int, bytes]:
                m = await frame_of(alpha, "machine_response", id=mid)
                return m.get("status"), base64.b64decode(m.get("body", ""))

            await alpha.ws.send(json.dumps({"type": "machine_list", "id": "list-1"}))
            status, body = await answer("list-1")
            listed = json.loads(body) if status == 200 else {}
            check("machine_list names the other machines", listed.get("machines") == ["beta"] and [d.get("id") for d in listed.get("descriptors", [])] == ["alpha", "beta"], f"{status} {body[:80]!r}")
            await alpha.ws.send(json.dumps({"type": "machine_request", "id": "req-1", "machine": "beta", "method": "POST", "path": "/remote/ping", "body": base64.b64encode(b"hi").decode()}))
            remote = await frame_of(beta, "remote_request")
            await beta.ws.send(json.dumps({"type": "http_response", "request_id": remote["request_id"], "status": 201, "body": base64.b64encode(b"pong").decode()}))
            status, body = await answer("req-1")
            check("machine_request reaches the machine as remote_request and its answer comes back", remote.get("from_machine") == "alpha" and remote.get("path") == "/remote/ping" and base64.b64decode(remote.get("body", "")) == b"hi" and remote.get("request_id") != "req-1" and status == 201 and body == b"pong", f"{status} {body[:40]!r} {remote.get('from_machine')}")
            refusals = []
            for mid, machine, route in (("self", "alpha", "/remote/x"), ("path", "beta", "/peers"), ("gone", "zz", "/remote/x")):
                await alpha.ws.send(json.dumps({"type": "machine_request", "id": mid, "machine": machine, "method": "GET", "path": route}))
                refusals.append(await answer(mid))
            check("machine_request refuses itself, non-/remote/ paths and offline machines", refusals == [
                (400, b'{"detail":"machine must name another machine"}'),
                (403, b'{"detail":"only /remote/ paths cross machines"}'),
                (404, b'{"detail":"machine offline"}'),
            ], str(refusals))

            # Large bodies cross both ways at once (they share the tenant's
            # memory with everything else), and a small request is answered at
            # once while they wait on the machine.
            big = 10 << 20
            payload = base64.b64encode(b"m" * big).decode()
            for i in range(2):  # two fit the Tenant's 32 MiB body budget (tunnel/budget.ts)
                await alpha.ws.send(json.dumps({"type": "machine_request", "id": f"blob-{i}", "machine": "beta", "method": "POST", "path": "/remote/blob", "body": payload}))

            async def remotes(route: str, n: int) -> list:
                for _ in range(600):
                    found = [m for m in beta.seen if m.get("type") == "remote_request" and m.get("path") == route]
                    if len(found) >= n:
                        return found
                    await asyncio.sleep(0.1)
                raise RuntimeError(f"{len([m for m in beta.seen if m.get('path') == route])} of {n} {route} reached the machine")

            blobs = await remotes("/remote/blob", 2)
            t0 = time.monotonic()
            await alpha.ws.send(json.dumps({"type": "machine_request", "id": "small", "machine": "beta", "method": "GET", "path": "/remote/small"}))
            (small,) = await remotes("/remote/small", 1)
            await beta.ws.send(json.dumps({"type": "http_response", "request_id": small["request_id"], "status": 200, "body": base64.b64encode(b"s").decode()}))
            quick = await answer("small")
            took = time.monotonic() - t0
            for m in blobs:
                await beta.ws.send(json.dumps({"type": "http_response", "request_id": m["request_id"], "status": 200, "body": payload}))
            answers = [await answer(f"blob-{i}") for i in range(2)]
            check("2 concurrent 10 MiB cross-machine requests, both ways",
                  all(len(base64.b64decode(m.get("body", ""))) == big for m in blobs) and all(st == 200 and len(b) == big for st, b in answers),
                  str([(st, len(b)) for st, b in answers]))
            check("a small cross-machine request is answered at once while they wait", quick == (200, b"s") and took < 2.0, f"{quick[0]} in {took:.2f}s")
            await alpha.close()
            await beta.close()

        @section("concurrency")
        async def concurrency():
            # One tenant's daemon carries several big bodies at once, both ways,
            # and a small request alongside them is not held behind them (G1:
            # every daemon of a tenant shares one Durable Object).
            owner = new_key()  # its own tenant: earlier sections may have rotated theirs away
            jar = {"rw_token": owner}
            big = 10 << 20
            d = await Daemon(base, owner, "bulk").connect()

            held = asyncio.Event()  # the big ones wait at the daemon until the small one is answered

            async def handler(ws, msg):
                body = base64.b64decode(msg.get("body", "")) if msg.get("body") else b""
                if msg["path"].startswith("/attachments/"):
                    await held.wait()
                await reply(ws, msg, b"r" * big if msg["path"] == "/attachments/down" else str(len(body)).encode())

            d.handler = handler

            async def up():
                r = await http.post("/attachments/up", cookies=jar, content=b"u" * big, timeout=120)
                return r.status_code == 200 and r.content == str(big).encode()

            async def down():
                r = await http.get("/attachments/down", cookies=jar, timeout=120)
                return r.status_code == 200 and len(r.content) == big

            async def small():
                # Once all six are in flight, waiting on the daemon.
                for _ in range(600):
                    if sum(1 for m in d.seen if m.get("path", "").startswith("/attachments/")) == 6:
                        break
                    await asyncio.sleep(0.1)
                t0 = time.monotonic()
                r = await http.get("/peers", cookies=jar, timeout=60)
                took = time.monotonic() - t0
                held.set()
                return r.status_code == 200 and r.content == b"0", took

            async def downs_after_ups():
                # The daemon parks every transfer until all six are in, and
                # each waits at most the relay's 30 s for its answer. Over a
                # real uplink the uploads take longer than that, so the
                # downloads start only once the uploads have reached the daemon.
                for _ in range(1200):
                    if sum(1 for m in d.seen if m.get("path") == "/attachments/up") == 2:
                        break
                    await asyncio.sleep(0.1)
                return await asyncio.gather(*[down() for _ in range(4)])

            # Two uploads fill the 32 MiB body budget; downloads hold only
            # their small requests, so four run beside them.
            *ups, downs, (quick, took) = await asyncio.gather(*[up() for _ in range(2)], downs_after_ups(), small())
            ok = [*ups, *downs]
            check("2 uploads and 4 downloads of 10 MiB at once in one tenant", all(ok), f"{sum(ok)}/6")
            check("a small request is answered at once while they are in flight", quick and took < 2.0, f"{took:.2f}s")
            await d.close()

        @section("budget edge")
        async def budget_edge():
            # The Tenant's body budget (32 MiB in flight) filled to just
            # under its edge with tunnel and cross-machine traffic at once, all
            # held at the daemons: every request is answered and no daemon's
            # socket drops, so the object did not reset. Frames are base64:
            # 10 MiB of body is about 13.3 MiB waiting. The cross-machine
            # requests go only once the uploads are held, and beta answers with
            # a byte count, not an echo: their 30 s deadline then never spans
            # the client's uplink, only the held frames the budget counts.
            owner = new_key()  # its own tenant: earlier sections may have rotated theirs away
            jar = {"rw_token": owner}
            alpha = await Daemon(base, owner, "edge-alpha", "install-edge-alpha").connect()
            beta = await Daemon(base, owner, "edge-beta", "install-edge-beta").connect()
            held = asyncio.Event()

            async def hold(ws, msg):
                await held.wait()
                body = base64.b64decode(msg.get("body", "")) if msg.get("body") else b""
                await reply(ws, msg, str(len(body)).encode())

            alpha.handler = hold
            sizes = {"up-1": 10 << 20, "up-2": 3 << 20}  # 13.3 + 4 MiB of frames
            crossing = 10 << 20  # one cross-machine request: 13.3 MiB of body; 30.7 MiB in all

            async def upload(name: str):
                r = await http.post(f"/attachments/{name}?machine=edge-alpha", cookies=jar, content=b"u" * sizes[name], timeout=120)
                return r.status_code, r.content

            uploads = [asyncio.create_task(upload(n)) for n in sizes]
            for _ in range(1200):
                ups = sum(1 for m in alpha.seen if m.get("path", "").startswith("/attachments/up-"))
                if ups == 2:
                    break
                await asyncio.sleep(0.1)
            payload = base64.b64encode(b"m" * crossing).decode()
            for i in range(1):
                await alpha.ws.send(json.dumps({"type": "machine_request", "id": f"edge-{i}", "machine": "edge-beta", "method": "POST", "path": "/remote/blob", "body": payload}))
            for _ in range(600):
                blobs = [m for m in beta.seen if m.get("type") == "remote_request"]
                if len(blobs) == 1:
                    break
                await asyncio.sleep(0.1)
            in_flight = (ups, len(blobs))
            held.set()
            for m in blobs:
                got = len(base64.b64decode(m.get("body", "")))
                await beta.ws.send(json.dumps({"type": "http_response", "request_id": m["request_id"], "status": 200, "body": base64.b64encode(str(got).encode()).decode()}))
            done = await asyncio.gather(*uploads)
            answers = []
            for i in range(1):
                for _ in range(300):
                    got = [m for m in alpha.seen if m.get("type") == "machine_response" and m.get("id") == f"edge-{i}"]
                    if got:
                        answers.append((got[0].get("status"), base64.b64decode(got[0].get("body", ""))))
                        break
                    await asyncio.sleep(0.1)
            alive = not alpha.task.done() and not beta.task.done()
            check("the body budget's edge (30.7 MiB of tunnel and cross-machine bodies) never resets the Tenant",
                  in_flight == (2, 1) and alive and done == [(200, str(n).encode()) for n in sizes.values()] and answers == [(200, str(crossing).encode())],
                  f"in flight {in_flight}, sockets {'open' if alive else 'dropped'}, uploads {[c for c, _ in done]}, crossed {answers}")
            await alpha.close()
            await beta.close()

        @section("crossing memory")
        async def crossing_memory():
            # #1507: a Tenant's isolate (128 MB) was killed when 3 or more 10 MiB
            # crossings ran at once both ways, because every waiting crossing
            # kept copies of its body the budget never counted. N concurrent
            # 10 MiB machine_requests, each answered with 10 MiB, each round
            # in its own tenant: two fit the 32 MiB body budget and are
            # answered 200, a third is 429 at once, and neither daemon's
            # socket drops. A kill shows
            # as both sockets closing 1006 with crossings unanswered. Only a
            # deployed relay enforces the limit: run it there with
            # --crossing-runs 10 (wrangler dev proves the shape, not the edge).
            big = 10 << 20
            payload = base64.b64encode(b"m" * big).decode()

            async def crossing_round(n: int, i: int) -> tuple[list[int], bool]:
                owner = new_key()
                alpha = await Daemon(base, owner, f"mem-alpha-{n}-{i}", f"install-mem-alpha-{n}-{i}").connect()
                beta = await Daemon(base, owner, f"mem-beta-{n}-{i}", f"install-mem-beta-{n}-{i}").connect()
                try:
                    for b in range(n):
                        await alpha.ws.send(json.dumps({"type": "machine_request", "id": f"mem-{b}", "machine": f"mem-beta-{n}-{i}", "method": "POST", "path": "/remote/blob", "body": payload}))

                    def answers() -> dict:
                        return {m.get("id"): m for m in alpha.seen if m.get("type") == "machine_response"}

                    remotes: list = []
                    for _ in range(600):  # admitted ones reach beta; the rest are refused at once
                        remotes = [m for m in beta.seen if m.get("type") == "remote_request"]
                        if len(remotes) + len(answers()) >= n or alpha.task.done() or beta.task.done():
                            break
                        await asyncio.sleep(0.1)
                    try:
                        for m in remotes:
                            await beta.ws.send(json.dumps({"type": "http_response", "request_id": m["request_id"], "status": 200, "body": payload}))
                    except websockets.ConnectionClosed:
                        pass  # a reset mid-round: counted below, and the next round still runs
                    for _ in range(600):
                        if len(answers()) >= n or alpha.task.done() or beta.task.done():
                            break
                        await asyncio.sleep(0.1)
                    await asyncio.sleep(2)  # a reset as the last answer lands still shows
                    got = answers()
                    statuses = []
                    for b in range(n):
                        m = got.get(f"mem-{b}")
                        if m is None:
                            statuses.append(0)  # unanswered
                        elif m.get("status") == 200 and len(base64.b64decode(m.get("body", ""))) == big:
                            statuses.append(200)
                        else:
                            statuses.append(m.get("status") or -1)
                    alive = not alpha.task.done() and not beta.task.done()
                    return statuses, alive
                finally:
                    for d in (alpha, beta):
                        try:
                            await d.close()
                        except websockets.ConnectionClosed:
                            pass

            # Two never reset. Three: the third is 429, but its 10 MiB frame
            # still arrives and is parsed before the refusal, so a burst can
            # still reset the isolate now and then (about 1 round in 10 on
            # the shadow, a known residual: only the sender can bound what
            # arrives). A round that resets is retried once, as a caller
            # would; a second reset in a row fails.
            for n in (2, 3):
                rounds, kills = [], 0
                for i in range(crossing_runs):
                    st, alive = await crossing_round(n, i)
                    if n == 3 and (not alive or 0 in st):
                        kills += 1
                        st, alive = await crossing_round(n, crossing_runs + i)
                    kills += not alive or 0 in st
                    rounds.append((st, alive))
                if n == 2:
                    ok = all(alive and st == [200, 200] for st, alive in rounds)
                    check("2 concurrent 10 MiB crossings both ways never reset the Tenant", ok, f"{crossing_runs} runs, {kills} reset: {[st for st, _ in rounds]}")
                else:
                    ok = all(alive and st == [200, 200, 429] for st, alive in rounds)
                    check("3 concurrent 10 MiB crossings: the third is 429; a round that resets is retried once", ok, f"{crossing_runs} runs, {kills} reset: {[st for st, _ in rounds]}")

        # ---- lane B (keys, pairing, shares): new sections below this line ----
        @section("limits")
        async def limits():
            # New relay_keys rows are limited per client: 3, then one a minute.
            # Rotate a fresh chain until refused. Earlier sections may have
            # spent this client's allowance (the Go relay records every new key
            # a dial sends, native only rotated ones), so the section cannot
            # count on any being left: when the first rotation is refused it
            # waits for the one-a-minute refill, then rotates on. At least one
            # must succeed, or a limiter refusing everything passes; at most 3.
            first = chain = new_key()
            minted, status = 0, 0
            rotate = lambda: http.post("/api/v1/keys/rotate", headers={"Authorization": f"Bearer {chain}"}, json={"keep_shares": True})
            r = await rotate()
            deadline = time.monotonic() + 75
            while r.status_code == 429 and time.monotonic() < deadline:
                await asyncio.sleep(5)
                r = await rotate()
            for _ in range(4):
                status = r.status_code
                if status != 200:
                    break
                chain, minted = r.json()["api_key"], minted + 1
                r = await rotate()
            check("new-key limit: the 4th key in a minute is 429", status == 429 and 1 <= minted <= 3 and "too many new keys" in r.text, f"{minted} minted, then {status}")
            # The chain's rotated keys are in their 24h overlap; revoke-previous
            # from the newest ends them now. The dial must consult the registry:
            # the first key is refused, the newest dials into the same tenant.
            r = await http.post("/api/v1/keys/revoke-previous", headers={"Authorization": f"Bearer {chain}"})
            old, new = await dial_status(base, first, "revoked"), await dial_status(base, chain, "successor")
            check("revoke-previous: the old key's dial is 401, the successor's 101", minted and r.status_code == 200 and r.json().get("revoked") == minted and old == 401 and new == 101,
                  f"{r.status_code} {r.text.strip()[:40]}, dials {old} and {new}")

        @section("devices")
        async def devices():
            # A device pairs end to end: the owner opens a code, the device
            # claims it and long-polls collect, the owner's approval wakes it
            # with a device key. Device keys mint no new-key limit rows.
            owner = {"Authorization": f"Bearer {new_key()}"}
            p = (await http.post("/api/v1/pair", headers=owner)).json()
            c = (await http.post("/api/v1/pair/claim", json={"code": p["code"].lower(), "device_name": "conformance phone"})).json()
            collect = asyncio.create_task(http.post("/api/v1/pair/collect", json={"claim_secret": c["claim_secret"], "wait": 20}))
            await asyncio.sleep(1)
            t0 = time.monotonic()
            await http.post(f"/api/v1/pair/{p['pair_id']}/approve", headers=owner, json={"approve": True})
            r = await collect
            got = r.json() if r.status_code == 200 else {}
            check("pairing collect wakes on approval", got.get("state") == "collected" and got.get("api_key", "").startswith("rw_") and time.monotonic() - t0 < 5,
                  f"{r.status_code} {got.get('state')} {time.monotonic() - t0:.1f}s")
            device = {"Authorization": f"Bearer {got.get('api_key', '')}"}
            listed = (await http.get("/api/v1/devices", headers=owner)).json().get("devices", [])
            check("device list shows the paired device", [(d["key_id"], d["label"]) for d in listed] == [(got.get("key_id"), "conformance phone")], str(listed)[:120])
            r = await http.post("/api/v1/keys/rotate", headers=device)
            check("device key cannot rotate (403)", r.status_code == 403, str(r.status_code))
            status = await dial_status(base, got.get("api_key"), "phone")
            check("device key cannot dial (403)", status == 403, str(status))
            r = await http.delete(f"/api/v1/devices/{got.get('key_id')}", headers=device)
            gone = (await http.get("/api/v1/devices", headers=device)).status_code
            left = (await http.get("/api/v1/devices", headers=owner)).json().get("devices")
            check("device revoke ends its key", r.status_code == 200 and r.json().get("revoked") == 1 and gone == 401 and left == [], f"{r.status_code} then {gone}, {left}")

            # Refusals: a collected pairing is spent, another tenant's is
            # unknown, a used code is unknown, a denied claim ends, and a
            # device key may not pair. Statuses as Go's writePairError.
            second = (await http.post("/api/v1/pair/collect", json={"claim_secret": c["claim_secret"]})).status_code
            stranger = {"Authorization": f"Bearer {new_key()}"}
            foreign = [(await http.get(f"/api/v1/pair/{p['pair_id']}", headers=stranger)).status_code,
                       (await http.post(f"/api/v1/pair/{p['pair_id']}/approve", headers=stranger, json={"approve": True})).status_code]
            replay = (await http.post("/api/v1/pair/claim", json={"code": p["code"], "device_name": "again"})).status_code
            q = (await http.post("/api/v1/pair", headers=owner)).json()
            d = (await http.post("/api/v1/pair/claim", json={"code": q["code"]})).json()
            await http.post(f"/api/v1/pair/{q['pair_id']}/approve", headers=owner, json={"approve": False})
            denied = await http.post("/api/v1/pair/collect", json={"claim_secret": d["claim_secret"]})
            check("pairing refusals: spent 410, foreign 404, replay 404, denied 410",
                  second == 410 and foreign == [404, 404] and replay == 404 and denied.status_code == 410 and denied.json().get("state") == "denied",
                  f"{second} {foreign} {replay} {denied.status_code}")
            # A device key (a fresh pairing's) may neither open nor approve one.
            q = (await http.post("/api/v1/pair", headers=owner)).json()
            d = (await http.post("/api/v1/pair/claim", json={"code": q["code"]})).json()
            await http.post(f"/api/v1/pair/{q['pair_id']}/approve", headers=owner, json={"approve": True})
            collected = (await http.post("/api/v1/pair/collect", json={"claim_secret": d["claim_secret"]})).json()
            phone = {"Authorization": "Bearer " + collected.get("api_key", "")}
            q = (await http.post("/api/v1/pair", headers=owner)).json()
            refused = [(await http.post("/api/v1/pair", headers=phone)).status_code,
                       (await http.post(f"/api/v1/pair/{q['pair_id']}/approve", headers=phone, json={"approve": True})).status_code]
            check("device key cannot open or approve a pairing (403)", refused == [403, 403], str(refused))
            await http.delete(f"/api/v1/devices/{collected.get('key_id', 'x')}", headers=owner)
            # Claims are limited per client: 10, then one every 6 s.
            statuses = [(await http.post("/api/v1/pair/claim", json={"code": "00000-00000"})).status_code for _ in range(12)]
            check("pairing claims past the limit are 429", 429 in statuses and set(statuses) <= {404, 429}, str(statuses))

        @section("shares")
        async def shares():
            # A share link: created by the owner, viewed, streamed and asked
            # through without a key, then revoked. The stream shows only the
            # shared peer's events; an ask arrives at the daemon from "guest".
            owner = new_key()
            asked, heard = [], []

            async def serve(ws, msg):
                rid = msg["request_id"]
                if msg.get("type") == "http_stream_request":
                    await ws.send(json.dumps({"type": "http_stream_start", "request_id": rid, "status": 200, "headers": {"Content-Type": "text/event-stream"}}))
                    frames = b"".join(b"data: " + json.dumps(e).encode() + b"\n\n" for e in [{"type": "peer_online", "peer": "alice"}, {"type": "peer_online", "peer": "bob"}, {"type": "inbox_item", "peer": "alice"}])
                    await ws.send(json.dumps({"type": "http_stream_chunk", "request_id": rid, "body": base64.b64encode(frames).decode()}))
                    await ws.send(json.dumps({"type": "http_stream_end", "request_id": rid}))
                else:
                    heard.append({k.lower() for k in msg.get("headers") or {}})
                    if msg.get("path") != "/peers":
                        asked.append((msg.get("method"), msg.get("path"), json.loads(base64.b64decode(msg.get("body") or "") or b"{}")))
                    await reply(ws, msg, b'{"ok":true}')

            daemon = await Daemon(base, owner, "sharer").connect()
            daemon.handler = serve
            headers = {"X-API-Key": owner}
            for _ in range(50):
                r = await http.post("/api/v1/share", headers=headers, json={"peer_name": "alice", "permissions": "rw", "ttl_secs": 300})
                if r.status_code != 502:
                    break
                await asyncio.sleep(0.1)
            sid = r.json().get("share_id", "") if r.status_code == 200 else ""
            listed = [x.get("share_id") for x in (await http.get("/api/v1/share", headers=headers)).json()] if sid else []
            page = await http.get(f"/s/{sid}")
            check("share create, list and view", sid.startswith("sh_") and listed == [sid] and page.status_code == 200 and "@alice" in page.text, f"{r.status_code} {listed} {page.status_code}")
            async with http.stream("GET", f"/s/{sid}/stream", timeout=30) as st:
                text = (await st.aread()).decode()
            check("share stream shows only the shared peer", '"alice"' in text and '"bob"' not in text and "inbox_item" not in text, text[:120])
            r = await http.post(f"/s/{sid}/ask", json={"text": " hello "})
            check("share ask reaches the daemon as guest", r.status_code == 200 and asked == [("POST", "/ask", {"from_peer": "guest", "text": "hello", "to_peer": "alice"})], f"{r.status_code} {asked}")
            # A share header from a client is no credential: without a key the
            # request is refused and never reaches the owner's daemon.
            before = len(asked)
            forged = [(await http.request(m, "/peers", headers={"X-Relay-Share": sid})).status_code for m in ("GET", "POST")]
            keyed = await http.get("/peers", headers={**headers, "X-Relay-Share": sid})
            check("a client-sent X-Relay-Share without a key reaches no daemon", all(c in (302, 401) for c in forged) and len(asked) == before, f"{forged} {asked[before:]}")
            # With a key, Go forwards the header to the daemon as an inert
            # client header: nothing in the Go relay or the daemon reads it, so
            # it grants nothing there. On native it is the Worker's internal
            # marker for a share request (tunnel/ops.ts drops a client's copy),
            # so only native must keep it from the daemon.
            if (await http.get("/health")).headers.get("x-repowire-relay") == "native":
                check("native: a keyed client's X-Relay-Share never reaches the daemon", keyed.status_code == 200 and bool(heard) and "x-relay-share" not in heard[-1],
                      f"{keyed.status_code} {sorted(heard[-1]) if heard else None}")
            r = await http.delete(f"/api/v1/share/{sid}", headers=headers)
            gone = (await http.get(f"/s/{sid}")).status_code
            check("revoked share link is 404", r.status_code == 200 and gone == 404, f"{r.status_code} then {gone}")
            await daemon.close()

        @section("legacy")
        async def legacy():
            # Old clients carry the key in the path: /d/{key}/{path...} goes to
            # the key's daemon as /{path...}; a bad key is Go's 401. Native
            # retires it (decision, 2026-12-15): the relay Worker does not serve
            # /d/ at all, so a key in the path reaches nothing there. In
            # production a zone route sends /d/* to a stub Worker that answers
            # 410 and logs nothing; shadows have no such route, so the stub is
            # a T0 smoke check in the cutover runbook, not a row here.
            owner, seen = new_key(), []

            async def serve(ws, msg):
                seen.append((msg.get("method"), msg.get("path")))
                await reply(ws, msg, b'{"ok":true}')

            daemon = await Daemon(base, owner, "legacy").connect()
            daemon.handler = serve
            for _ in range(50):
                r = await http.get(f"/d/{owner}/peers")
                if r.status_code not in (502, 503):
                    break
                await asyncio.sleep(0.1)
            bad = await http.get("/d/rw_short/peers")
            if (await http.get("/health")).headers.get("x-repowire-relay") == "native":
                check("native: legacy /d/ is retired (never reaches the daemon)", r.status_code == 404 and bad.status_code == 404 and not seen,
                      f"{r.status_code} {bad.status_code} {seen[:1]}")
                await daemon.close()
                return  # nothing behind /d/ to attack
            check("legacy /d/{key}/ path tunnels to the daemon", r.status_code == 200 and seen[:1] == [("GET", "/peers")] and bad.status_code == 401 and bad.json() == {"detail": "Invalid API key"},
                  f"{r.status_code} {seen[:1]} {bad.status_code}")

            # Attack paths: /d/ reaches only the buffered tunnel. A paired
            # device's key asking for /ws/relay through it never connects as
            # a daemon, and the owner's daemon stays connected (no 4000).
            p = (await http.post("/api/v1/pair", headers={"X-API-Key": owner})).json()
            # The devices section spends this client's claims (10, then one
            # every 6 s): wait out the refill.
            for _ in range(30):
                c = await http.post("/api/v1/pair/claim", json={"code": p["code"], "device_name": "legacy"})
                if c.status_code != 429:
                    break
                await asyncio.sleep(1)
            c = c.json()
            await http.post(f"/api/v1/pair/{p['pair_id']}/approve", headers={"X-API-Key": owner}, json={"approve": True})
            device = (await http.post("/api/v1/pair/collect", json={"claim_secret": c["claim_secret"]})).json().get("api_key", "")
            try:
                ws = await websockets.connect(f"{base.replace('http', 'ws', 1)}/d/{device}/ws/relay?daemon_id=legacy&install=evil")
                status = 101
                await ws.close()
            except websockets.InvalidStatus as e:
                status = e.response.status_code
            await asyncio.sleep(0.5)
            listed = [d.get("daemon_id") for d in (await http.get("/api/v1/daemons", headers={"X-API-Key": owner})).json()]
            stays = not daemon.task.done() and daemon.ws.protocol.close_rcvd is None
            check("a device key's legacy /d/ dial never connects", bool(device) and status != 101 and stays and listed == ["legacy"], f"{status} stays={stays} {listed}")
            await daemon.close()

        @section("access")
        async def access():
            # The access matrix: every entry point, crossed with every kind of
            # credential, must answer as the Go relay does (ACCESS_GO below,
            # read from a Go relay with ACCESS_DUMP). What a device key, a dead
            # key or a share guest may reach is the point: one more 2xx than
            # Go gives is a hole, whatever else matches.
            native = (await http.get("/health")).headers.get("x-repowire-relay") == "native"
            owner = new_key()
            o = {"X-API-Key": owner}
            async def serve(ws, msg):
                if msg.get("type") == "http_stream_request":
                    rid = msg["request_id"]
                    await ws.send(json.dumps({"type": "http_stream_start", "request_id": rid, "status": 200, "headers": {"Content-Type": "text/event-stream"}}))
                    await ws.send(json.dumps({"type": "http_stream_end", "request_id": rid}))
                else:
                    await reply(ws, msg, b'{"ok":true}')

            daemon = await Daemon(base, owner, "access").connect()
            daemon.handler = serve
            await wait_listed(http, owner, "access")

            async def patient(call):
                # Limits this suite's earlier sections spend (claims, new keys)
                # refill within a minute; a 429 here is waited out.
                r = await call()
                for _ in range(80):
                    if r.status_code != 429:
                        break
                    await asyncio.sleep(1)
                    r = await call()
                return r

            async def paired() -> tuple[str, str]:
                p = (await http.post("/api/v1/pair", headers=o)).json()
                c = (await patient(lambda: http.post("/api/v1/pair/claim", json={"code": p["code"], "device_name": "access"}))).json()
                await http.post(f"/api/v1/pair/{p['pair_id']}/approve", headers=o, json={"approve": True})
                got = (await patient(lambda: http.post("/api/v1/pair/collect", json={"claim_secret": c["claim_secret"]}))).json()
                return got.get("api_key", ""), got.get("key_id", "")

            device, _ = await paired()
            revoked, revoked_id = await paired()
            await http.delete(f"/api/v1/devices/{revoked_id}", headers=o)
            old = new_key()
            succ = (await patient(lambda: http.post("/api/v1/keys/rotate", headers={"X-API-Key": old}, json={"keep_shares": True}))).json().get("api_key", "")
            await http.post("/api/v1/keys/revoke-previous", headers={"X-API-Key": succ})
            sid = (await http.post("/api/v1/share", headers=o, json={"peer_name": "alice", "permissions": "rw", "ttl_secs": 600})).json().get("share_id", "")
            pending = (await http.post("/api/v1/pair", headers=o)).json().get("pair_id", "")
            # A share is dead two ways: its owner revoked it, or its TTL ran out.
            expired = (await http.post("/api/v1/share", headers=o, json={"peer_name": "alice", "permissions": "rw", "ttl_secs": 1})).json().get("share_id", "")
            gone = (await http.post("/api/v1/share", headers=o, json={"peer_name": "alice", "permissions": "rw", "ttl_secs": 600})).json().get("share_id", "")
            await http.delete(f"/api/v1/share/{gone}", headers=o)
            await asyncio.sleep(1.5)
            creds = dict(zip(ACCESS_CREDS, (None, owner, device, old, revoked, None)))

            # A row: method, path ({sid}, {pair} filled in), how the credential
            # travels (header, cookie, form, path), and a body.
            rows = [
                ("GET", "/health", "header", None),
                ("POST", "/auth", "form", None),
                ("GET", "/auth/check", "cookie", None),
                ("GET", "/dashboard", "cookie", None),
                ("GET", "/events/stream", "header", None),
                ("GET", "/peers/alice/pane/stream", "cookie", None),
                ("GET", "/peers", "header", None),
                ("GET", "/peers", "cookie", None),
                ("GET", "/ws/relay", "dial", None),
                ("GET", "/d/{key}/peers", "path", None),
                ("POST", "/push/devices/verify", "header", {"token": "ab" * 32, "nonce": "pv_none"}),
                ("POST", "/api/v1/register", "header", {"user_id": "access"}),
                ("POST", "/api/v1/keys/rotate", "header", {"overlap_seconds": 0}),
                ("POST", "/api/v1/keys/revoke-previous", "header", None),
                ("GET", "/api/v1/devices", "header", None),
                ("DELETE", "/api/v1/devices/key_none", "header", None),
                ("POST", "/api/v1/pair", "header", None),
                ("POST", "/api/v1/pair/claim", "header", {"code": "00000-00000"}),
                ("POST", "/api/v1/pair/collect", "header", {"claim_secret": "none"}),
                ("GET", "/api/v1/pair/{pair}", "header", None),
                ("POST", "/api/v1/pair/{pair}/approve", "header", {"approve": True}),
                ("GET", "/api/v1/daemons", "header", None),
                ("GET", "/api/v1/machines", "header", None),
                ("PUT", "/api/v1/machines/home", "header", {"id": "nowhere"}),
                ("POST", "/api/v1/share", "header", {"peer_name": "alice"}),
                ("GET", "/api/v1/share", "header", None),
                ("DELETE", "/api/v1/share/sh_none", "header", None),
                ("GET", "/s/{sid}", "share", None),
                ("GET", "/s/{sid}/stream", "share", None),
                ("POST", "/s/{sid}/ask", "share", {"text": "hi"}),
                ("GET", "/s/{expired}", "share", None),
                ("GET", "/s/{expired}/stream", "share", None),
                ("POST", "/s/{expired}/ask", "share", {"text": "hi"}),
                ("GET", "/s/{revoked}", "share", None),
                ("GET", "/s/{revoked}/stream", "share", None),
                ("POST", "/s/{revoked}/ask", "share", {"text": "hi"}),
                ("POST", "/mcp", "header", {"jsonrpc": "2.0", "id": 1, "method": "tools/list"}),
                ("GET", "/.well-known/oauth-protected-resource", "header", None),
                ("GET", "/.well-known/oauth-protected-resource/mcp", "header", None),
                ("GET", "/.well-known/oauth-authorization-server", "header", None),
                ("POST", "/oauth/register", "header", {"redirect_uris": ["http://127.0.0.1:9/cb"], "client_name": "access"}),
                ("GET", "/oauth/authorize", "cookie", None),
                ("POST", "/oauth/authorize", "cookie", None),
                ("POST", "/oauth/token", "header", None),
                ("POST", "/oauth/revoke", "header", None),
                ("GET", "/oauth/connections", "cookie", None),
                ("POST", "/oauth/connections", "cookie", None),
            ]

            async def status(method, path, how, body, cred, key):
                path = path.replace("{pair}", pending).replace("{sid}", sid if cred == "guest" else "sh_none")
                path = path.replace("{expired}", expired).replace("{revoked}", gone)  # every credential, the guest's included
                # Each cell carries only its own credential. The owner's POST /auth
                # cell signs in, and over HTTPS the jar keeps that Secure cookie:
                # without this, every later cell would also send the owner's.
                http.cookies.clear()
                headers, cookies, data = {}, {}, None
                if path == "/mcp":
                    headers["Accept"] = "application/json, text/event-stream"  # streamable HTTP's, or 406 before access
                if how == "share" and key:
                    headers["X-API-Key"] = key
                elif how in ("header", "share") and cred == "guest":
                    headers["X-Relay-Share"] = sid
                elif how == "header" and key:
                    headers["Authorization"] = f"Bearer {key}"
                elif how == "cookie" and key:
                    cookies["rw_token"] = key
                elif how == "form":
                    data = {"token": key or ""}
                if how == "path":
                    path = path.replace("{key}", key or "rw_none")
                if how == "dial":
                    try:
                        ws = await websockets.connect(f"{base.replace('http', 'ws', 1)}/ws/relay?daemon_id=access-{cred}&install=matrix",
                                                      additional_headers={"Authorization": f"Bearer {key}"} if key else {})
                        await ws.close()
                        return 101
                    except websockets.InvalidStatus as e:
                        return e.response.status_code
                async with http.stream(method, path, headers=headers, cookies=cookies, data=data, json=body, timeout=15) as r:
                    return r.status_code

            seen: dict[str, dict[str, int]] = {}
            for method, path, how, body in rows:
                name = f"{method} {path}" + (" (cookie)" if how == "cookie" else "")
                seen[name] = {cred: await status(method, path, how, body, cred, key) for cred, key in creds.items()}
            await daemon.close()
            if ACCESS_DUMP:
                Path(ACCESS_DUMP).write_text(json.dumps(seen, indent=1) + "\n")
            for name, got in seen.items():
                go = access_want(ACCESS_GO, name)
                if go is None:
                    check(f"access: {name}", False, f"no Go row; saw {got}")
                    continue
                want = (access_want(ACCESS_NATIVE, name) or go) if native else go
                if mcp_test_auth and name == "POST /mcp":
                    want = {**want, "owner": {200}}  # dev-vars' test auth takes a relay key
                wrong = {c: f"{got[c]} (want {'|'.join(map(str, sorted(want[c])))})" for c in ACCESS_CREDS if got[c] not in want[c]}
                check(f"access: {name}", not wrong, str(wrong or "as Go"))
            # The rule the matrix exists for: nothing a device key, a dead key
            # or a guest reaches that Go refuses, whatever ACCESS_NATIVE says.
            holes = [f"{n} {c} {seen[n][c]}" for n in seen if (go := access_want(ACCESS_GO, n))
                     for c in ("none", "device", "rotated", "revoked", "guest") if seen[n][c] < 400 and min(go[c]) >= 400]
            check("access: nothing refused by Go is reachable with a device key, a dead key or as a guest", not holes, "; ".join(holes))

        # ---- lane C (OAuth): new sections below this line ----

        @section("consent")
        async def consent():
            # The consent POST's front, in relayserver oauthConsent's order:
            # the form, the origin, the decision. (What follows needs a
            # sealed request from the consent GET.)
            async with httpx.AsyncClient(base_url=base, timeout=30, follow_redirects=False) as browser:
                r = await browser.post("/oauth/authorize", data={"decision": "allow", "request": "x"}, headers={"Origin": "https://evil.example"})
                check("consent POST from another origin is refused", r.status_code == 403 and r.json().get("error") == "access_denied", f"{r.status_code} {r.text[:60]}")
                r = await browser.post("/oauth/authorize", data={"request": "x"})
                check("consent POST without a decision is 400", r.status_code == 400 and r.json().get("error_description") == "Choose allow or deny", f"{r.status_code} {r.text[:60]}")
                r = await browser.post("/oauth/authorize?decision=allow", data={"decision": "allow"})
                check("consent POST with a query string is an invalid form", r.status_code == 400 and r.json().get("error_description") == "Invalid form", f"{r.status_code} {r.text[:60]}")

        @section("mcp")
        async def mcp():
            # The relay's MCP surface (relayserver registerRelayMCP): the server
            # it announces, its six tools exactly as relay-native/src/mcp/
            # relay-tools.json pins them (relayserver's TestRelayMCPGolden keeps
            # that file equal to the Go relay's own answers), and a read tool.
            owner = new_key()  # its own tenant: earlier sections may have rotated theirs away
            desk = await Daemon(base, owner, "mcp-desk").connect()
            try:
                await wait_listed(http, owner, "mcp-desk")
                # A relay key is not an MCP credential. Under MCP test auth it
                # is, by design, so the runner that turned test auth on says
                # so with --mcp-test-auth and the check is skipped. Never
                # decided from the relay's answers: a shadow left in test mode
                # must fail here, not skip.
                if mcp_test_auth:
                    print("SKIP  mcp refuses a relay key as the bearer (--mcp-test-auth: this run turned test auth on)", flush=True)
                else:
                    status, _ = await mcp_rpc(http, owner, "initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "conformance", "version": "1"}})
                    check("mcp refuses a relay key as the bearer", status == 401, str(status))
                bearer = await mcp_bearer(http, base, owner)
                # What a guest (no key) and a retired key reach: nothing. The
                # rotate section leaves the shared key rotated away; reusing it
                # mints no key (new keys are 3 a minute per client).
                r = await http.post("/mcp", json={"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, headers={"Accept": "application/json, text/event-stream"})
                check("mcp with no bearer is 401 with Go's WWW-Authenticate", r.status_code == 401 and r.headers.get("www-authenticate", "").startswith('Bearer resource_metadata="') and 'scope="agents:read agents:write"' in r.headers.get("www-authenticate", ""), f"{r.status_code} {r.headers.get('www-authenticate', '')[:60]}")
                if await dial_status(base, key, "mcp-retired") == 401:
                    status, _ = await mcp_rpc(http, key, "initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "conformance", "version": "1"}})
                    check("mcp refuses a rotated-away key", status == 401, str(status))
                r = await http.post("/mcp", json={"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, headers={"Authorization": "Bearer bogus", "Accept": "application/json, text/event-stream"})
                check("mcp without a valid bearer is 401 naming its resource metadata", r.status_code == 401 and "oauth-protected-resource/mcp" in r.headers.get("www-authenticate", ""), str(r.status_code))
                status, init = await mcp_rpc(http, bearer, "initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "conformance", "version": "1"}})
                info = (init.get("result") or {}).get("serverInfo", {})
                check("mcp initialize announces the relay", status == 200 and info.get("name") == "repowire-relay", f"{status} {info}")
                status, listed = await mcp_rpc(http, bearer, "tools/list", {})
                tools = (listed.get("result") or {}).get("tools", [])
                check("mcp tools/list is the relay's six tools", sorted(t.get("name") for t in tools) == ["inbox", "machines", "peers", "reply", "send", "wait"], str(sorted(t.get("name") for t in tools)))
                pinned = json.loads((Path(__file__).parent.parent / "relay-native/src/mcp/relay-tools.json").read_text())["tools"]
                check("mcp tools/list matches the pinned schemas", tools == pinned, "equal" if tools == pinned else "differs from relay-tools.json")
                r = await http.get("/mcp", headers={"Authorization": f"Bearer {bearer}", "Accept": "application/json, text/event-stream"})
                check("mcp takes POST only (stateless: no stream to GET)", r.status_code == 405 and r.headers.get("allow") == "POST", f"{r.status_code} {r.headers.get('allow')}")
                batch = [{"jsonrpc": "2.0", "id": i, "method": "tools/call", "params": {"name": "machines", "arguments": {}}} for i in (1, 2)]
                r = await http.post("/mcp", json=batch, headers={"Authorization": f"Bearer {bearer}", "Accept": "application/json, text/event-stream", "MCP-Protocol-Version": "2025-06-18"})
                check("mcp refuses a JSON-RPC batch", r.status_code == 400 and "batching is not supported" in r.text, f"{r.status_code} {r.text[:60]!r}")
                # A read tool and a write tool, through a daemon that answers.
                got = []

                async def answer(ws, msg):
                    path, body = msg.get("path", ""), base64.b64decode(msg.get("body") or "")
                    got.append((msg.get("method"), path, body))
                    if path == "/peers":
                        out = {"peers": [{"peer_id": "repow-mcp-1", "display_name": "api", "status": "online"}]}
                    elif path.startswith("/peers/"):
                        out = {"peer_id": path.removeprefix("/peers/")}
                    elif path == "/notify":
                        out = {"delivery_id": "d-1", "delivery_state": "delivered", "delivered": True}
                    else:
                        out = {}
                    await reply(ws, msg, json.dumps(out).encode())

                desk.handler = answer
                status, listed_peers = await mcp_rpc(http, bearer, "tools/call", {"name": "peers", "arguments": {"machine": "mcp-desk"}})
                peers_out = (listed_peers.get("result") or {}).get("structuredContent") or {}
                check("mcp peers lists the daemon's agents", status == 200 and peers_out.get("machine") == "mcp-desk" and [p.get("peer_id") for p in peers_out.get("peers", [])] == ["repow-mcp-1"], f"{status} {peers_out}")
                status, sent = await mcp_rpc(http, bearer, "tools/call", {"name": "send", "arguments": {"machine": "mcp-desk", "to": "repow-mcp-1", "message": "conformance note"}})
                sent_out = (sent.get("result") or {}).get("structuredContent") or {}
                again, _ = await mcp_rpc(http, bearer, "tools/call", {"name": "send", "arguments": {"machine": "mcp-desk", "to": "repow-mcp-1", "message": "conformance note 2"}})
                notes = [json.loads(b) for m, p, b in got if m == "POST" and p == "/notify"]
                senders = {n.get("from_peer") for n in notes}
                # The sender is the connection's ("relay-mcp-" + grant id;
                # under test auth, "test-" + the key's hash prefix), the same
                # on every call, and never the key itself. The grant id's form
                # is the OAuth provider's own: Go mints "rwg_" ids, native's
                # library mints its own, and the daemon reads it as opaque.
                if bearer == owner:
                    want_sender = "test-" + hashlib.sha256(owner.encode()).hexdigest()[:16]
                    sender_ok = senders == {want_sender}
                else:
                    sender_ok = len(senders) == 1 and re.fullmatch(r"relay-mcp-[A-Za-z0-9_-]{8,}", next(iter(senders)) or "") is not None
                check("mcp send delivers a note through the daemon, from this connection", status == 200 and again == 200 and sent_out.get("delivery_state") == "delivered" and len(notes) == 2 and notes[0].get("to_peer") == "repow-mcp-1" and sender_ok and not any(owner in (x or "") for x in senders),
                      f"{status} {sent_out} notes={len(notes)} senders={sorted(x or '' for x in senders)}")
                desk.handler = None
                status, called = await mcp_rpc(http, bearer, "tools/call", {"name": "machines", "arguments": {}})
                result = called.get("result") or {}
                listed_ids = [m.get("id") for m in (result.get("structuredContent") or {}).get("machines", [])]
                text = (result.get("content") or [{}])[0].get("text", "")
                check("mcp machines lists the caller's daemon, as structured content and its JSON text", status == 200 and listed_ids == ["mcp-desk"] and json.loads(text or "null") == result.get("structuredContent"), f"{status} {listed_ids}")
                # Last, and guarded: pairing a device spends limited claims, and
                # a failure here must cost only these rows.
                try:
                    # A paired device's key is a client of its owner's machines:
                    # never an MCP bearer (Go takes no relay key there; native's
                    # test auth refuses a device's), live or revoked.
                    phone = await pair_device(http, owner, "mcp phone")
                    status, _ = await mcp_rpc(http, phone["api_key"], "initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "conformance", "version": "1"}})
                    check("mcp refuses a device key as the bearer", status == 401, str(status))
                    # Consent is the account's act: a device's key never grants
                    # (relayserver oauthConsent, errConsentDeviceKey), so no
                    # grant can outlive the device's revocation.
                    try:
                        g = await oauth_grant(http, base, phone["api_key"])
                        device_grant = f"granted {g['status']}"
                    except Exception as e:  # a relay without OAuth must not end the section
                        device_grant = str(e)
                    check("oauth consent refuses a device key's relay secret", device_grant.startswith("consent 403") and "paired device's key" in device_grant, device_grant[:120])
                    revoked = await http.delete(f"/api/v1/devices/{phone['key_id']}", headers={"Authorization": f"Bearer {owner}"})
                    status, _ = await mcp_rpc(http, phone["api_key"], "initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "conformance", "version": "1"}})
                    check("mcp refuses a revoked device key", revoked.status_code == 200 and status == 401, f"revoke {revoked.status_code}, then {status}")
                    try:
                        g = await oauth_grant(http, base, phone["api_key"])
                        revoked_grant = f"granted {g['status']}"
                    except Exception as e:
                        revoked_grant = str(e)
                    check("oauth consent refuses a revoked device key's relay secret", revoked_grant.startswith("consent 403") and "No connected daemon matches" in revoked_grant, revoked_grant[:120])
                except Exception as e:
                    check("mcp device-key checks ran", False, f"{type(e).__name__}: {e}"[:120])
            finally:
                await desk.close()

        # ---- lane D (push): new sections below this line ----

        # ---- lane E (migration): new sections below this line ----

        # ---- lane F (dashboard): new sections below this line ----

        # ---- end of sections ----
        if only and (unknown := only - {name for name, _ in sections}):
            raise SystemExit(f"--only names no such section: {', '.join(sorted(unknown))}")
        for name, run_section in sections:
            if only and name not in only:
                continue
            try:
                await run_section()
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


async def run_smoke(base: str, issuer: str, relay: str | None) -> None:
    # Read-only checks a production relay can take: no key is minted, nothing
    # is registered, and every request is one an anonymous client may send.
    # The cutover's before/after check (relay.repowire.io on GKE, then on
    # Cloudflare) and the production Worker's workers.dev URL before T0.
    async with httpx.AsyncClient(base_url=base, timeout=30, follow_redirects=False) as http:
        r = await http.get("/health")
        check("smoke: health is 200", r.status_code == 200, str(r.status_code))
        served = r.headers.get("x-repowire-relay", "")
        print(f"INFO  X-Repowire-Relay: {served or '(none)'}", flush=True)
        if relay is not None:
            check(f"smoke: X-Repowire-Relay is {relay}", served == relay, served or "(none)")
        check("smoke: a daemon's dial without a key is 401", await dial_status(base, None, "smoke") == 401)
        r = await http.get("/")
        check("smoke: / serves the page", r.status_code == 200 and "<html" in r.text.lower(), str(r.status_code))
        r = await http.get("/dashboard")
        check("smoke: dashboard without cookie redirects to /", r.status_code == 302 and r.headers.get("location") == "/", str(r.status_code))
        r = await http.get("/favicon.ico")
        check("smoke: favicon served", r.status_code == 200, str(r.status_code))
        r = await http.get("/.well-known/oauth-authorization-server")
        meta = r.json() if r.status_code == 200 else {}
        check(f"smoke: oauth metadata names issuer {issuer}", meta.get("issuer") == issuer and "registration_endpoint" in meta, f"{r.status_code} {meta.get('issuer')}")
        r = await http.get("/.well-known/oauth-protected-resource/mcp")
        check("smoke: mcp resource metadata is 200", r.status_code == 200, str(r.status_code))
        r = await http.post("/mcp", json={"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, headers={"Accept": "application/json, text/event-stream"})
        check("smoke: mcp with no bearer is 401 naming its resource metadata", r.status_code == 401 and "oauth-protected-resource/mcp" in r.headers.get("www-authenticate", ""), str(r.status_code))


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("url")
    p.add_argument("--idle", type=float, default=5, help="idle gap in the event stream; 110 proves the 100 s edge limit")
    p.add_argument("--held", action="store_true", help="the relay is held (RELAY_HOLD=1): run only the hold checks")
    p.add_argument("--smoke", action="store_true", help="read-only checks only (no key minted, nothing written): the one mode allowed against relay.repowire.io")
    p.add_argument("--issuer", help="with --smoke: the OAuth issuer to expect (default: the URL); the production Worker on workers.dev expects https://relay.repowire.io")
    p.add_argument("--relay", help="with --smoke: the X-Repowire-Relay value to expect (cloudflare after the cutover; GKE sends none)")
    p.add_argument("--expect", help="file, or directory of *.expected files, of check names that must pass (one per line, # comments); the rest are reported, not failed")
    p.add_argument("--apns-stub", type=int, metavar="PORT", help="run a stub APNs on this port (the relay's APNS_ENDPOINT must point at it) for the push checks")
    p.add_argument("--apns-key", metavar="PEM", help="the relay's throwaway APNs key, to verify its ES256 signature (needs --with cryptography)")
    p.add_argument("--mcp-test-auth", action="store_true", help="this run started the relay with MCP test auth (conformance/dev-vars.sh): skip the check that a relay key is refused as the MCP bearer")
    p.add_argument("--crossing-runs", type=int, default=1, metavar="N", help="rounds of the crossing memory section (#1507): 10 against the native shadow")
    p.add_argument("--only", help="comma-separated section names: run just those (a drill, never a parity run)")
    p.add_argument("--access-dump", metavar="JSON", help="write the access matrix this relay answered (to read ACCESS_GO from a Go relay)")
    a = p.parse_args()
    global ACCESS_DUMP
    ACCESS_DUMP = a.access_dump
    if "relay.repowire.io" in a.url and not a.smoke:
        sys.exit("refusing: only --smoke may run against the production relay")
    if (a.issuer or a.relay) and not a.smoke:
        sys.exit("--issuer and --relay go with --smoke")
    url = a.url.rstrip("/")
    asyncio.run(run_smoke(url, a.issuer or url, a.relay) if a.smoke else run_held(url) if a.held else run(url, a.idle, a.apns_stub, Path(a.apns_key).read_text() if a.apns_key else None, a.mcp_test_auth, set(a.only.split(",")) if a.only else None, a.crossing_runs))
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
