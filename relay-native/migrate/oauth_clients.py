"""Go relay OAuth client registrations to native's OAUTH_KV (stage-2 re-sign-in).

    uv run python relay-native/migrate/oauth_clients.py SNAPSHOT --out clients.json
    (migrate.py export writes the same file beside import.sql)
    npx wrangler kv bulk put clients.json --binding OAUTH_KV [--local --persist-to DIR | --remote]

Grants and tokens stay behind (decision 1: every client signs in once). Only
the registrations come over, so a client that kept its Go client_id but no
refresh token reaches native's consent page instead of "Client registration
expired or is unknown". Each record is the one workers-oauth-provider writes
for a dynamic registration (client:<id>), stamped with the Go expiry so the
library renews it as it renews its own; test/fixtures/oauth-client-import.golden.json
pins the format against the library (consent-flow.test.ts).

Only linked registrations (one that has issued a token) that have not expired
come over: an unlinked one expires after a day on Go anyway. The import
bypasses native's registration checks, so each is checked again here, as Go
and native register (relayserver oauthRegister, src/oauth/server.ts): 1 to 8
callbacks, each https or loopback http without credentials or a fragment, at
most 2048 bytes each and 4096 in all. One that fails is skipped and counted.
An unlinked one, or one expiring within a minute, is dropped and counted
too, so entries + skipped + dropped is the snapshot's client rows.
The output holds no secrets (public clients have none) but is written private
all the same.
"""

import argparse
import ipaddress
import json
import os
import sqlite3
import sys
import time
import urllib.parse

# KV refuses an expiration under 60 seconds away.
KV_MIN_SECONDS = 60


def loopback(host: str) -> bool:
    if host == "localhost":
        return True
    try:
        return ipaddress.ip_address(host).is_loopback
    except ValueError:
        return False


def valid_redirect(raw: str) -> bool:
    """Go's validHTTPSOrLoopback, and its 2048-byte bound."""
    try:
        u = urllib.parse.urlsplit(raw)
        host = u.hostname or ""
    except ValueError:
        return False
    if not host or u.username is not None or u.password is not None or u.fragment or len(raw) > 2048:
        return False
    return u.scheme == "https" or (u.scheme == "http" and loopback(host))


def valid_redirects(uris) -> bool:
    return isinstance(uris, list) and 1 <= len(uris) <= 8 and all(isinstance(r, str) and valid_redirect(r) for r in uris) and sum(len(r) for r in uris) <= 4096


def kv_entries(snapshot: str, now: float) -> tuple[list[dict], int, int]:
    """The KV entries for the snapshot's linked, live clients; how many of
    those were skipped for a callback native would not register; and how many
    client rows were dropped as unlinked or expiring within KV_MIN_SECONDS."""
    db = sqlite3.connect(f"file:{snapshot}?mode=ro&immutable=1", uri=True)
    rows = db.execute("SELECT data, expires FROM oauth_records WHERE kind = 'client' ORDER BY key").fetchall()
    entries, skipped, dropped = [], 0, 0
    for data, expires_ns in rows:
        c = json.loads(data)
        expires = expires_ns // 1_000_000_000
        if not c.get("Linked") or expires < now + KV_MIN_SECONDS:
            dropped += 1
            continue
        if not valid_redirects(c.get("redirect_uris")):
            skipped += 1
            continue
        record = {
            "clientId": c["client_id"],
            "redirectUris": c["redirect_uris"],
            "clientName": c.get("client_name") or "MCP client",
            "grantTypes": ["authorization_code", "refresh_token"],
            "responseTypes": ["code"],
            "registrationDate": int(now),
            "tokenEndpointAuthMethod": "none",
            "registrationExpiresAt": expires,
        }
        entries.append({"key": f"client:{record['clientId']}", "value": json.dumps(record, separators=(",", ":")), "expiration": expires})
    return entries, skipped, dropped


def summary(entries: int, skipped: int, dropped: int) -> str:
    return f"oauth clients: {entries} linked registrations to OAUTH_KV, {skipped} skipped (a callback native would not register), {dropped} dropped (unlinked, or expiring within a minute)"


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("snapshot")
    p.add_argument("--out", required=True)
    a = p.parse_args()
    if os.path.exists(a.out):
        sys.exit(f"{a.out} exists")
    entries, skipped, dropped = kv_entries(a.snapshot, time.time())
    os.umask(0o077)
    with open(a.out, "x") as f:
        json.dump(entries, f)
    print(summary(len(entries), skipped, dropped))


if __name__ == "__main__":
    main()
