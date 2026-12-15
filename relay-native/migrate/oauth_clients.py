"""Go relay OAuth client registrations to native's OAUTH_KV (stage-2 re-sign-in).

    uv run python relay-native/migrate/oauth_clients.py SNAPSHOT --out clients.json
    npx wrangler kv bulk put clients.json --binding OAUTH_KV [--local --persist-to DIR | --remote]

Grants and tokens stay behind (decision 1: every client signs in once). Only
the registrations come over, so a client that kept its Go client_id but no
refresh token reaches native's consent page instead of "Client registration
expired or is unknown". Each record is the one workers-oauth-provider writes
for a dynamic registration (client:<id>), stamped with the Go expiry so the
library renews it as it renews its own; oauth-clients.json in test/ pins the
format against the library.

Only linked registrations (one that has issued a token) that have not expired
come over: an unlinked one expires after a day on Go anyway. The output holds
no secrets (public clients have none) but is written private all the same.
"""

import argparse
import json
import os
import sqlite3
import sys
import time

# KV refuses an expiration under 60 seconds away.
KV_MIN_SECONDS = 60


def kv_entries(snapshot: str, now: float) -> list[dict]:
    db = sqlite3.connect(f"file:{snapshot}?mode=ro&immutable=1", uri=True)
    rows = db.execute("SELECT data, expires FROM oauth_records WHERE kind = 'client' ORDER BY key").fetchall()
    entries = []
    for data, expires_ns in rows:
        c = json.loads(data)
        expires = expires_ns // 1_000_000_000
        if not c.get("Linked") or expires < now + KV_MIN_SECONDS:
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
    return entries


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("snapshot")
    p.add_argument("--out", required=True)
    a = p.parse_args()
    if os.path.exists(a.out):
        sys.exit(f"{a.out} exists")
    entries = kv_entries(a.snapshot, time.time())
    os.umask(0o077)
    with open(a.out, "x") as f:
        json.dump(entries, f)
    print(f"oauth clients: {len(entries)} linked registrations to OAUTH_KV")


if __name__ == "__main__":
    main()
