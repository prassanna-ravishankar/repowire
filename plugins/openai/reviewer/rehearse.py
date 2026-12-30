"""Loopback-only OAuth rehearsal. Real Worker and Go daemon, synthetic reviewer."""

import asyncio
import base64
import hashlib
import html
import json
import os
from pathlib import Path
import re
import secrets
import signal
import socket
import subprocess
import tempfile
import sys
from contextlib import ExitStack
from urllib.parse import parse_qs, urlsplit

import httpx
import websockets

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
WORKER = ROOT / "relay-native"
SAMPLE = json.loads((HERE / "sample-report.json").read_text())
(ANSWER,) = [r["name"] for r in SAMPLE["tests"] if r["status"] == "failed"]


async def show(step, heading, *lines):
    """Only show the selected demo fields. No auth material goes into the cast."""
    if "--walkthrough" not in sys.argv:
        return
    print(
        "\033[2J\033[H\n  \033[1;36mREPOWIRE\033[0m    /    Local MCP rehearsal    /    Synthetic data"
    )
    print("\n  \033[1;34m" + step + "    \033[1;37m" + heading + "\033[0m\n")
    for line in lines:
        print("  " + line, flush=True)
        await asyncio.sleep(0.35)
    await asyncio.sleep(3)


def report(message):
    if "--walkthrough" not in sys.argv:
        print("PASS  " + message, flush=True)


def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def stop(process):
    if process.poll() is None:
        os.killpg(process.pid, signal.SIGTERM)
        try:
            process.wait(8)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGKILL)
            process.wait()


async def ready(client, process):
    for _ in range(300):
        if process.poll() is not None:
            raise RuntimeError("local service exited during startup")
        try:
            if (await client.get("/health")).status_code == 200:
                return
        except httpx.TransportError:
            pass
        await asyncio.sleep(0.1)
    raise RuntimeError("local service did not start")


async def grant(client, base, key, scope):
    callback = "http://127.0.0.1:9/callback"
    registered = await client.post(
        "/oauth/register",
        json={
            "redirect_uris": [callback],
            "client_name": "Repowire rehearsal",
            "token_endpoint_auth_method": "none",
        },
    )
    cid = registered.raise_for_status().json()["client_id"]
    verifier = secrets.token_urlsafe(48)
    challenge = (
        base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest())
        .decode()
        .rstrip("=")
    )
    state = secrets.token_urlsafe(18)
    fields = dict(client_id=cid, redirect_uri=callback, resource=base + "/mcp")
    async with httpx.AsyncClient(base_url=base, trust_env=False) as browser:
        page = await browser.get(
            "/oauth/authorize",
            params=dict(
                **fields,
                response_type="code",
                scope=scope,
                state=state,
                code_challenge_method="S256",
                code_challenge=challenge,
            ),
        )
        match = re.search(r'name="request" value="([^"]+)"', page.text)
        assert page.status_code == 200 and match, "Consent screen unavailable"
        assert ("send messages and work requests" in page.text) == (
            "agents:write" in scope
        )
        consent = await browser.post(
            "/oauth/authorize",
            headers={"Origin": base},
            data={
                "request": html.unescape(match[1]),
                "decision": "allow",
                "relay_secret": key,
            },
        )
        assert consent.status_code == 303, f"Consent HTTP {consent.status_code}"
    location = consent.headers["location"]
    assert location.split("?")[0] == callback
    params = parse_qs(urlsplit(location).query)
    assert params["state"] == [state]
    response = await client.post(
        "/oauth/token",
        data=dict(
            **fields,
            grant_type="authorization_code",
            code=params["code"][0],
            code_verifier=verifier,
        ),
    )
    assert response.status_code == 200
    return cid, response.json()["access_token"]


async def journey(client, local, base, key, peer):
    cid, token = await grant(client, base, key, "agents:read agents:write")
    report("OAuth registration, consent and PKCE on the local Worker")
    await show(
        "01",
        "Connect a test app",
        "Local Cloudflare Worker + isolated Repowire daemon",
        "Dynamic registration and OAuth consent completed.",
        "PKCE exchange succeeded with read and write access.",
    )

    async def rpc(method, params, access=token):
        return await client.post(
            "/mcp",
            headers={
                "Authorization": "Bearer " + access,
                "Accept": "application/json, text/event-stream",
            },
            json={"jsonrpc": "2.0", "id": 1, "method": method, "params": params},
        )

    async def call(name, **args):
        r = await rpc("tools/call", {"name": name, "arguments": args})
        assert r.status_code == 200, (name, r.status_code)
        result = r.json()["result"]
        assert not result.get("isError"), (
            name,
            result.get("content", [{}])[0].get("text", "")[:120],
        )
        return result["structuredContent"]

    tools = (await rpc("tools/list", {})).json()["result"]["tools"]
    assert {t["name"] for t in tools} == {
        "machines",
        "peers",
        "send",
        "wait",
        "inbox",
        "reply",
    }
    for t in tools:
        assert t["annotations"]["openWorldHint"] == (t["name"] in ("send", "reply"))
    machines = await call("machines")
    assert [m["id"] for m in machines["machines"]] == ["review-desk"]
    peers = [p for p in (await call("peers"))["peers"] if p["display_name"] != "human"]
    assert len(peers) == 1 and peers[0]["display_name"].startswith("demo-reviewer"), [
        p.get("display_name") for p in peers
    ]
    target = peers[0]["peer_id"]
    report("One isolated machine, one demo-reviewer and six annotated tools")
    await show(
        "02",
        "Find the sample project",
        "machines    " + machines["machines"][0]["id"],
        "peers       " + peers[0]["display_name"],
        "tools       " + ", ".join(sorted(t["name"] for t in tools)),
    )
    for follow in (False, True):
        prompt = (
            "Review the sample report"
            if follow
            else "Which test failed in the sample report?"
        )
        sent = await call("send", to=target, message=prompt, expect_reply=True)
        mid = sent["message_id"]
        assert sent["status"] == "pending"
        frame = await receive(peer, prompt)
        assert mid in json.dumps(frame)
        await show(
            "05" if follow else "03",
            "Send a tracked request",
            "send    " + prompt,
            "to      " + peers[0]["display_name"],
            "status  " + sent["status"],
        )
        if follow:
            extra = "Only the failing test name"
            result = await call("reply", message_id=mid, message=extra)
            assert (
                result["outcome"] == "added" and result["delivery_state"] == "delivered"
            )
            await receive(peer, extra)
            await show(
                "06",
                "Follow up while the request is open",
                "reply    " + extra,
                "outcome  " + result["outcome"],
                "delivery " + result["delivery_state"],
            )
        assert (await call("wait", message_id=mid, timeout_seconds=0))[
            "status"
        ] == "pending"
        ack = await local.post(
            "/ack", json={"from_peer": target, "correlation_id": mid, "message": ANSWER}
        )
        assert ack.status_code == 200, ack.status_code
        resolved = await call("wait", message_id=mid)
        assert resolved["reply"] == ANSWER
        await show(
            "07" if follow else "04",
            "Read the sample result",
            "wait    " + resolved["status"],
            "reply   " + resolved["reply"],
            "Source  sample-report.json, synthetic test suite",
        )
        report(
            ("Follow-up on an open request" if follow else "Tracked request")
            + " returned "
            + ANSWER
        )
    rows = (await call("inbox"))["threads"]
    assert len(rows) == 2 and all(r["status"] == "answered" for r in rows)
    assert (await call("wait", message_id=rows[0]["message_id"]))["reply"] == ANSWER
    report("Inbox recovery without another send")
    await show(
        "08",
        "Recover an answer without resending",
        f"inbox   {len(rows)} answered requests",
        "wait    " + rows[0]["reply_preview"],
        "The same app connection can retrieve its previous result.",
    )
    _, reader = await grant(client, base, key, "agents:read")
    other = await rpc("tools/call", {"name": "inbox", "arguments": {}}, reader)
    assert other.json()["result"]["structuredContent"]["threads"] == []
    denied = await rpc(
        "tools/call",
        {"name": "send", "arguments": {"to": target, "message": "blocked"}},
        reader,
    )
    assert denied.status_code == 403 or denied.json().get("result", {}).get("isError")
    revoke = await client.post("/oauth/revoke", data={"client_id": cid, "token": token})
    assert (
        revoke.status_code == 200 and (await rpc("tools/list", {})).status_code == 401
    )
    report("Grant isolation, read-only write refusal and token revocation")
    await show(
        "09",
        "Check the access boundaries",
        "Separate connection    Empty inbox",
        "Read-only connection   Send refused",
        "Revoked access token   HTTP 401",
        "",
        "This test used a local client and a scripted peer.",
    )


async def receive(peer, text):
    async with asyncio.timeout(6):
        while True:
            frame = json.loads(await peer.recv())
            if text in json.dumps(frame):
                return frame
            if frame["type"] == "ping":
                await peer.send(json.dumps({"type": "pong"}))


async def main():
    if not __debug__:
        raise RuntimeError("Run with assertions enabled")
    with tempfile.TemporaryDirectory() as tmp, ExitStack() as stack:
        home = Path(tmp)
        base = f"http://127.0.0.1:{port()}"
        auth = secrets.token_urlsafe(32)
        env = dict(
            HOME=tmp,
            PATH=os.environ["PATH"],
            WRANGLER_SEND_METRICS="false",
            CI="1",
            TMPDIR=tmp,
            TMUX_TMPDIR=tmp,
        )
        wrangler = str(WORKER / "node_modules/.bin/wrangler")
        assert not any(WORKER.glob(".dev.vars*")) and not any(WORKER.glob(".env*"))
        opts = dict(
            cwd=WORKER, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL
        )
        subprocess.run(
            [
                wrangler,
                "d1",
                "migrations",
                "apply",
                "RELAY_DB",
                "--local",
                "--persist-to",
                tmp,
            ],
            **opts,
            check=True,
            timeout=60,
        )
        relay = subprocess.Popen(
            [
                wrangler,
                "dev",
                "--local",
                "--persist-to",
                tmp,
                "--ip",
                "127.0.0.1",
                "--port",
                base.split(":")[-1],
                "--inspector-port",
                str(port()),
                "--var",
                "OAUTH_ISSUER:" + base,
                "--var",
                "OAUTH_KEY:" + secrets.token_hex(32),
            ],
            start_new_session=True,
            **opts,
        )
        stack.callback(stop, relay)
        async with httpx.AsyncClient(
            base_url=base, trust_env=False, timeout=10
        ) as client:
            await ready(client, relay)
            key = (
                await client.post("/api/v1/register", json={"user_id": "demo"})
            ).json()["api_key"]
            addr = f"127.0.0.1:{port()}"
            cfg = home / "config.json"
            cfg.write_text(
                json.dumps(
                    {
                        "daemon": {"machine_name": "review-desk", "auth_token": auth},
                        "relay": {
                            "enabled": True,
                            "url": base.replace("http:", "ws:"),
                            "api_key": key,
                        },
                    }
                )
            )
            isolated = dict(
                HOME=tmp,
                PATH="/usr/bin:/bin",
                TMPDIR=tmp,
                TMUX_TMPDIR=tmp,
                REPOWIRE_CONFIG=str(cfg),
                REPOWIRE_STATE_DB=str(home / "demo.db"),
            )
            daemon = subprocess.Popen(
                [
                    HERE.parent / "dist/rehearsal-daemon",
                    "-addr",
                    addr,
                    "-spawn-allowed-paths=",
                    "-spawn-commands=",
                ],
                cwd=home,
                env=isolated,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                start_new_session=True,
            )
            stack.callback(stop, daemon)
            async with httpx.AsyncClient(
                base_url="http://" + addr,
                trust_env=False,
                headers={"Authorization": "Bearer " + auth},
            ) as local:
                await ready(local, daemon)
                reg = await local.post(
                    "/peers",
                    json={
                        "name": "demo-reviewer",
                        "native_name": "demo-reviewer",
                        "backend": "codex",
                        "circle": "review",
                    },
                )
                peer_id = reg.raise_for_status().json()["peer_id"]
                async with websockets.connect(
                    "ws://" + addr + "/ws", proxy=None
                ) as peer:
                    await peer.send(
                        json.dumps(
                            dict(
                                type="connect",
                                display_name=reg.json()["display_name"],
                                circle="review",
                                peer_id=peer_id,
                                role="agent",
                                backend="codex",
                                auth_token=auth,
                            )
                        )
                    )
                    msg = json.loads(await asyncio.wait_for(peer.recv(), 5))
                    assert msg["type"] == "connected", msg.get("error", msg["type"])
                    for _ in range(80):
                        info = await client.get(
                            "/api/v1/machines", headers={"X-API-Key": key}
                        )
                        if info.json().get("home_id") == "review-desk":
                            break
                        await asyncio.sleep(0.1)
                    else:
                        raise RuntimeError("The isolated daemon did not become home")
                    await journey(client, local, base, key, peer)


if __name__ == "__main__":
    asyncio.run(main())
