"""Public, anonymous readiness checks. Never send a credential, post or follow redirects."""

from concurrent.futures import ThreadPoolExecutor
from http.client import HTTPSConnection
import json
from pathlib import Path
import sys

ROOT = Path(__file__).parent
RELAY = "relay.repowire.io"
BASE = "https://" + RELAY
SITE = "repowire.io"


def get(host, path):
    conn = HTTPSConnection(host, timeout=12)
    try:
        conn.request(
            "GET", path, headers={"User-Agent": "Repowire-Directory-Preflight"}
        )
        r = conn.getresponse()
        return r.status, r.headers, r.read(1_000_000)
    finally:
        conn.close()


def check(item):
    host, path = item
    try:
        status, headers, body = get(host, path)
        ok = status == 200
        if path == "/mcp":
            ok = (
                status == 401
                and BASE + "/.well-known/oauth-protected-resource/mcp"
                in headers.get("WWW-Authenticate", "")
            )
        elif path == "/.well-known/oauth-authorization-server":
            obj = json.loads(body)
            ok = ok and all(
                obj.get(k + "_endpoint") == BASE + "/oauth/" + v
                for k, v in [
                    ("authorization", "authorize"),
                    ("token", "token"),
                    ("registration", "register"),
                ]
            )
            ok = ok and "S256" in obj.get("code_challenge_methods_supported", [])
        elif path == "/.well-known/oauth-protected-resource/mcp":
            obj = json.loads(body)
            ok = (
                ok
                and obj.get("resource") == BASE + "/mcp"
                and BASE in obj["authorization_servers"]
            )
            ok = ok and {"agents:read", "agents:write"} <= set(obj["scopes_supported"])
        elif path == "/.well-known/openai-apps-challenge":
            ok = (
                ok
                and headers.get_content_type() == "text/plain"
                and bool(body)
                and not any(chr(c).isspace() for c in body)
            )
        elif host == SITE:
            ok = (
                ok
                and headers.get_content_type() == "text/html"
                and path[1:].encode() in body.lower()
            )
            ok = ok and b"Draft for review only" not in body
        elif path == "/health":
            ok = ok and json.loads(body).get("status") == "ok"
        return ok, f"{host}{path} HTTP {status}"
    except Exception as exc:
        return False, f"{host}{path} {type(exc).__name__}"


def main():
    checks = [
        (RELAY, p)
        for p in (
            "/health",
            "/mcp",
            "/.well-known/oauth-authorization-server",
            "/.well-known/oauth-protected-resource/mcp",
            "/.well-known/openai-apps-challenge",
        )
    ]
    checks.extend((SITE, "/" + p) for p in ("privacy", "terms", "support"))
    with ThreadPoolExecutor(max_workers=4) as pool:
        results = list(pool.map(check, checks))
    meta = json.loads((ROOT / "plugin.json").read_text())["extensions"]["com.openai"]
    results.append(
        (
            meta["review"].get("demo_recording_url", "").startswith("https://"),
            "Walkthrough URL configured",
        )
    )
    for ok, label in results:
        print("PASS" if ok else "OPEN", label)
    print(
        "Verify the exact domain token, policy content, recording access and reviewer login separately."
    )
    return int(not all(ok for ok, _ in results))


if __name__ == "__main__":
    sys.exit(main())
