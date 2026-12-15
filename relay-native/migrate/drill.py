"""Migration drill, local and throwaway (relay-native plan, lane E).

    uv run --with httpx --with websockets python relay-native/migrate/drill.py [--keep]
    ... drill.py --snapshot COPY.db [--bindings DB] [--issuer URL]   # on a given throwaway snapshot

1. Runs a Go relay (built from this tree) on a fresh state DB and makes
   canaries through its API: a rotated key (K0 -> K1), a home, a share, a
   paired device, a revoked device and a pending pairing. Push is off in Go,
   so push bindings come from a synthetic bindings DB in Go's shape.
2. Freezes it (stops the relay) and snapshots the DB.
3. export, import into a fresh local D1, verify (counts and checksums).
4. Runs the canaries against native (`wrangler dev` on that D1).
5. reverse into a new SQLite DB, runs the Go relay on it and the canaries
   again, and checks the round trip Go -> D1 -> Go is lossless.

Native canaries fail for surfaces whose lane has not landed; the report says
which. Never touches a real relay, key or Cloudflare account: wrangler runs
--local with its own --persist-to, and the keys are rw_drill-* throwaways.
"""

import argparse
import asyncio
import json
import secrets
import shutil
import socket
import sqlite3
import subprocess
import sys
import time
from datetime import UTC, datetime
from pathlib import Path

import httpx
import websockets
from migrate import GO_BINDINGS_DDL, ROLLBACK_EMPTY  # migrate.py beside this script

HERE = Path(__file__).resolve().parent
RELAY_NATIVE = HERE.parent
REPO = RELAY_NATIVE.parent
MIGRATE = [sys.executable, str(HERE / "migrate.py")]
NATIVE_PORT, INSPECTOR = 8795, 9295  # lane E's; the Go relays take free ports
RESULTS: list[tuple[str, str, bool, str]] = []


def step(text: str) -> None:
    print(f"\n== {text}", flush=True)


def run(cmd: list[str], **kw) -> str:
    done = subprocess.run(cmd, check=False, capture_output=True, text=True, **kw)
    if done.returncode:
        sys.exit(f"drill: {' '.join(cmd[:4])} failed:\n{done.stdout[-3000:]}{done.stderr[-3000:]}")
    print(done.stdout.rstrip(), flush=True)
    return done.stdout


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def ensure_free(port: int) -> int:
    """port, or exit: a health check must never be answered by someone else's server."""
    with socket.socket() as s:
        if s.connect_ex(("127.0.0.1", port)) == 0:
            sys.exit(f"drill: port {port} is in use by another process")
    return port


def wait_health(base: str, proc: subprocess.Popen, log: Path) -> None:
    for _ in range(120):
        if proc.poll() is not None:
            sys.exit(f"drill: server at {base} exited:\n{log.read_text()[-3000:]}")
        try:
            if httpx.get(f"{base}/health", timeout=1).status_code == 200:
                time.sleep(0.5)
                if proc.poll() is not None:
                    sys.exit(f"drill: {base} is answered by another process; ours exited:\n{log.read_text()[-2000:]}")
                return
        except httpx.HTTPError:
            pass
        time.sleep(0.5)
    sys.exit(f"drill: {base} never became healthy:\n{log.read_text()[-3000:]}")


def go_relay(binary: Path, db: Path, home: Path, log: Path, issuer: str) -> tuple[subprocess.Popen, str]:
    port = ensure_free(free_port())
    # As the stage-1 image runs it (deploy/cloudflare/Dockerfile): state and
    # OAuth share one file, so the snapshot holds OAuth's tables too.
    env = {"PATH": "/usr/bin:/bin", "HOME": str(home), "REPOWIRE_RELAY_STATE_DB": str(db), "REPOWIRE_RELAY_OAUTH_DB": str(db),
           # One issuer for both relays: Go refuses an OAuth DB minted under
           # another issuer, so a rollback relay must keep the original's.
           "REPOWIRE_RELAY_OAUTH_ISSUER": issuer}
    proc = subprocess.Popen([str(binary), "advanced", "relay", "start", "--host", "127.0.0.1", "--port", str(port)], env=env, stdout=log.open("w"), stderr=subprocess.STDOUT)
    wait_health(f"http://127.0.0.1:{port}", proc, log)
    return proc, f"http://127.0.0.1:{port}"


def stop(proc: subprocess.Popen) -> None:
    proc.terminate()
    try:
        proc.wait(15)
    except subprocess.TimeoutExpired:
        proc.kill()


async def dial(base: str, key: str, daemon: str, hello: bool = False) -> int:
    url = f"{base.replace('http', 'ws', 1)}/ws/relay?daemon_id={daemon}&install=drill-{daemon}"
    try:
        async with websockets.connect(url, additional_headers={"Authorization": f"Bearer {key}"}) as ws:
            if hello:
                await ws.send(json.dumps({"type": "machine_hello", "kind": "daemon", "version": "drill", "schema": 1, "capabilities": {"inbox": True}}))
                async for raw in ws:
                    if json.loads(raw).get("type") == "machine_hello_ack":
                        break
        return 101
    except websockets.InvalidStatus as e:
        return e.response.status_code


async def make_canaries(base: str) -> dict:
    """Canaries made through the Go relay's API, as users made the real rows."""
    c: dict = {"k0": "rw_drill-" + secrets.token_hex(12)}
    async with httpx.AsyncClient(base_url=base, timeout=30) as http:
        assert await dial(base, c["k0"], "drill-home", hello=True) == 101, "K0 dial"
        r = await http.post("/api/v1/keys/rotate", headers={"Authorization": f"Bearer {c['k0']}"}, json={"overlap_seconds": 1})
        r.raise_for_status()
        c["k1"] = r.json()["api_key"]
        owner = {"Authorization": f"Bearer {c['k1']}"}
        # Go makes a share only while one of the owner's daemons is connected.
        held = f"{base.replace('http', 'ws', 1)}/ws/relay?daemon_id=drill-desk&install=drill-drill-desk"
        async with websockets.connect(held, additional_headers=owner):
            r = await http.post("/api/v1/share", headers=owner, json={"peer_name": "drill-peer", "permissions": "ro"})
            r.raise_for_status()
            c["share_id"] = r.json()["share_id"]
        # The owner moves home off the first machine to elect itself (Go's PUT):
        # the choice a cutover must not lose to whichever machine says hello first.
        moved = f"{base.replace('http', 'ws', 1)}/ws/relay?daemon_id=drill-moved&install=drill-drill-moved"
        async with websockets.connect(moved, additional_headers=owner) as ws:
            await ws.send(json.dumps({"type": "machine_hello", "kind": "daemon", "version": "drill", "schema": 1, "capabilities": {"inbox": True}}))
            async for raw in ws:
                if json.loads(raw).get("type") == "machine_hello_ack":
                    break
            r = await http.put("/api/v1/machines/home", headers=owner, json={"id": "drill-moved"})
            assert r.status_code == 200, f"move home: {r.status_code} {r.text}"
        c["home"] = "drill-moved"

        async def pair() -> dict:
            p = (await http.post("/api/v1/pair", headers=owner)).json()
            claim = (await http.post("/api/v1/pair/claim", json={"code": p["code"], "device_name": "drill phone"})).json()
            (await http.post(f"/api/v1/pair/{p['pair_id']}/approve", headers=owner, json={"approve": True})).raise_for_status()
            return (await http.post("/api/v1/pair/collect", json={"claim_secret": claim["claim_secret"]})).json()

        device, gone = await pair(), await pair()
        c["device_key"], c["device_id"] = device["api_key"], device["key_id"]
        c["revoked_key"], c["revoked_id"] = gone["api_key"], gone["key_id"]
        (await http.delete(f"/api/v1/devices/{gone['key_id']}", headers=owner)).raise_for_status()
        c["pending_pair"] = (await http.post("/api/v1/pair", headers=owner)).json()["pair_id"]
        r = await http.post("/oauth/register", json={"redirect_uris": ["https://client.example/callback"], "client_name": "drill"})
        assert r.status_code == 201, f"OAuth DCR {r.status_code}"
    await asyncio.sleep(1.5)  # K0's overlap ends
    return c


def synthetic_bindings(path: Path, c: dict) -> None:
    """Go's push_bindings DB, as a relay with push on writes it; push is off in
    Go, so the drill writes rows in that shape (seconds, sha256 key hashes)."""
    import hashlib

    db = sqlite3.connect(path)
    db.execute(GO_BINDINGS_DDL)
    tenant = "token-" + hashlib.sha256(c["k0"].encode()).hexdigest()
    now = int(time.time())
    rows = [(secrets.token_hex(32), tenant, now - i, hashlib.sha256(c["device_key"].encode()).hexdigest() if i else "") for i in range(3)]
    rows.append(("ab" * 32, tenant, now, "it's a quote"))  # a literal that needs escaping
    db.executemany("INSERT INTO push_bindings VALUES (?, ?, ?, ?)", rows)
    db.commit()
    db.close()


async def canaries(relay: str, base: str, c: dict, homes_carried: bool = True) -> None:
    async with httpx.AsyncClient(base_url=base, timeout=30) as http:
        owner = {"Authorization": f"Bearer {c['k1']}"}

        def check(name: str, ok: bool, detail: str) -> None:
            RESULTS.append((relay, name, ok, detail))
            print(f"{'PASS' if ok else 'FAIL'}  [{relay}] {name}  ({detail})", flush=True)

        check("successor key dials", (s := await dial(base, c["k1"], "drill-desk")) == 101, str(s))
        check("rotated-away key refused", (s := await dial(base, c["k0"], "drill-desk")) == 401, str(s))
        r = await http.get("/api/v1/devices", headers=owner)
        ids = [d.get("key_id") for d in (r.json().get("devices", []) if r.status_code == 200 else [])]
        check("paired device listed, revoked one not", c["device_id"] in ids and c["revoked_id"] not in ids, f"{r.status_code} {ids}")
        r = await http.get("/api/v1/devices", headers={"Authorization": f"Bearer {c['revoked_key']}"})
        check("revoked device key refused", r.status_code == 401, str(r.status_code))
        r = await http.get("/api/v1/share", headers=owner)
        shares = r.json() if r.status_code == 200 and isinstance(r.json(), list) else []
        check("share kept", any(s.get("share_id") == c["share_id"] for s in shares), f"{r.status_code} {len(shares)} shares")
        # A pairing lives 5 minutes, so whether it is still open depends on
        # when this runs. Both relays read it as of now (Go's live()): open
        # before its expires_at, expired after. Check that state, either way.
        r = await http.get(f"/api/v1/pair/{c['pending_pair']}", headers=owner)
        p = r.json() if r.status_code == 200 else {}
        left = (datetime.fromisoformat(p["expires_at"]) - datetime.now(UTC)).total_seconds() if p.get("expires_at") else None
        want = {"open"} if left is not None and left > 2 else {"expired"} if left is not None and left < -2 else {"open", "expired"}
        check(
            "pending pairing reads as of now (open, or expired past its expires_at)",
            p.get("pair_id") == c["pending_pair"] and p.get("state") in want,
            f"{r.status_code} state={p.get('state')} expires_at={p.get('expires_at')}",
        )
        r = await http.get("/api/v1/machines", headers=owner)
        home = r.json().get("home_id") if r.status_code == 200 else None
        if homes_carried:
            check("moved home survives", home == c["home"], f"{r.status_code} home_id={home}")
        else:
            # reverse leaves relay_homes empty: the tenant re-elects on its next hello.
            check("home left to re-elect", r.status_code == 200 and not home, f"{r.status_code} home_id={home!r}")


def rows_of(path: Path, table: str) -> list[tuple]:
    db = sqlite3.connect(f"file:{path}?immutable=1", uri=True)
    cols = [r[1] for r in db.execute(f"PRAGMA table_info({table})")]
    out = list(db.execute(f"SELECT {', '.join(f'quote({c})' for c in cols)} FROM {table} ORDER BY 1"))
    db.close()
    return out


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("--keep", action="store_true", help="keep the drill's directory")
    p.add_argument("--dir", help="work here (default: a new directory under relay-native/.wrangler)")
    p.add_argument("--snapshot", help="drill on a copy of this Go relay DB (a throwaway, such as a restored shadow replica) instead of making one; no canaries, since its keys are unknown")
    p.add_argument("--bindings", help="with --snapshot: its APNs bindings DB, if push was on")
    p.add_argument("--issuer", default="http://127.0.0.1", help="the OAuth issuer the snapshot was made under (Go refuses an OAuth DB from another)")
    a = p.parse_args()
    work = Path(a.dir) if a.dir else RELAY_NATIVE / ".wrangler" / f"drill-{time.strftime('%Y%m%d-%H%M%S')}"
    work.mkdir(parents=True)
    (work / "home").mkdir()
    procs: list[subprocess.Popen] = []
    try:
        step("build the Go relay from this tree")
        binary = work / "repowire"
        run(["go", "build", "-o", str(binary), "."], cwd=REPO / "daemon-go")

        c = None
        if a.snapshot:
            step("1-2. a copy of the given snapshot (the original is only read)")
            for given, name in [(a.snapshot, "relay.db"), (a.bindings, "bindings.db")]:
                if given:
                    src, dst = sqlite3.connect(f"file:{given}?immutable=1", uri=True), sqlite3.connect(work / f"snapshot-{name}")
                    src.backup(dst)
                    src.close(), dst.close()
        else:
            step("1. a throwaway Go relay, and canaries through its API")
            go, go_url = go_relay(binary, work / "relay.db", work / "home", work / "go.log", a.issuer)
            procs.append(go)
            c = asyncio.run(make_canaries(go_url))
            (work / "canaries.json").write_text(json.dumps(c, indent=2))
            synthetic_bindings(work / "bindings.db", c)
            asyncio.run(canaries("go", go_url, c))

            step("2. freeze (stop the relay) and snapshot")
            stop(go)
            for name in ["relay.db", "bindings.db"]:
                src, dst = sqlite3.connect(work / name), sqlite3.connect(work / f"snapshot-{name}")
                src.backup(dst)
                src.close(), dst.close()
            # A litestream restore carries Litestream's own tables; so does this snapshot.
            snap = sqlite3.connect(work / "snapshot-relay.db")
            snap.execute("CREATE TABLE _litestream_seq (id INTEGER PRIMARY KEY, seq INTEGER)")
            snap.execute("INSERT INTO _litestream_seq VALUES (1, 42)")
            snap.execute("CREATE TABLE _litestream_lock (id INTEGER)")
            snap.commit()
            snap.close()

        step("3. export, import into a fresh local D1, verify")
        d1 = ["--persist-to", str(work / "d1")]
        has_bindings = (work / "snapshot-bindings.db").exists()
        bindings = ["--bindings", str(work / "snapshot-bindings.db")] if has_bindings else []
        run(MIGRATE + ["export", str(work / "snapshot-relay.db"), *bindings, "--out", str(work / "import.sql")])
        run(["npx", "wrangler", "d1", "migrations", "apply", "RELAY_DB", "--local", *d1], cwd=RELAY_NATIVE)
        run(MIGRATE + ["import", str(work / "import.sql"), *d1])
        run(MIGRATE + ["verify", str(work / "import.sql.manifest.json"), *d1])

        step("4. canaries against native (wrangler dev on that D1)")
        log = work / "native.log"
        ensure_free(NATIVE_PORT), ensure_free(INSPECTOR)
        # wrangler dev refuses to start without the dashboard's assets directory
        # (lane F's binding, ../web/out, a build output). The drill never asks
        # for the dashboard, so an empty one stands in when it is not built.
        (RELAY_NATIVE.parent / "web" / "out").mkdir(parents=True, exist_ok=True)
        native = subprocess.Popen(["npx", "wrangler", "dev", "--ip", "127.0.0.1", "--port", str(NATIVE_PORT), "--inspector-port", str(INSPECTOR), *d1], cwd=RELAY_NATIVE, stdout=log.open("w"), stderr=subprocess.STDOUT)
        procs.append(native)
        wait_health(f"http://127.0.0.1:{NATIVE_PORT}", native, log)
        if c:
            asyncio.run(canaries("native", f"http://127.0.0.1:{NATIVE_PORT}", c))
        else:
            RESULTS.append(("native", "serves on the imported D1", True, ""))
            print("PASS  [native] serves on the imported D1 (health)", flush=True)
        stop(native)

        step("5. reverse into a new Go DB, the Go relay on it, canaries again")
        run(MIGRATE + ["reverse", str(work / "snapshot-relay.db"), "--out", str(work / "rollback.db"), "--bindings-out", str(work / "rollback-bindings.db"), *d1])
        # Left empty on purpose: homes re-elect (reverse), and Go's OAuth
        # grants may have been revoked under native since the freeze.
        emptied = {"relay_homes", *ROLLBACK_EMPTY}
        lossless = []
        for db, back in [("relay.db", "rollback.db")] + ([("bindings.db", "rollback-bindings.db")] if has_bindings else []):
            snap = sqlite3.connect(work / f"snapshot-{db}")
            for (table,) in snap.execute("SELECT name FROM sqlite_master WHERE type='table' AND name <> 'sqlite_sequence' AND name NOT LIKE '\\_litestream%' ESCAPE '\\'"):
                if table in emptied:
                    lossless.append((f"{table} (left empty)", rows_of(work / back, table) == []))
                    continue
                lossless.append((table, rows_of(work / f"snapshot-{db}", table) == rows_of(work / back, table)))
            snap.close()
        for table, same in lossless:
            what = table if table.endswith("(left empty)") else f"{table} Go -> D1 -> Go unchanged"
            RESULTS.append(("round trip", what, same, ""))
            print(f"{'PASS' if same else 'FAIL'}  [round trip] {what}", flush=True)
        back, back_url = go_relay(binary, work / "rollback.db", work / "home", work / "go-back.log", a.issuer)
        procs.append(back)
        if c:
            asyncio.run(canaries("go after rollback", back_url, c, homes_carried=False))
        else:
            RESULTS.append(("go after rollback", "serves on the rollback DB", True, back_url))
            print("PASS  [go after rollback] serves on the rollback DB (health, same issuer)", flush=True)
    finally:
        for proc in procs:
            if proc.poll() is None:
                stop(proc)
        if not a.keep:
            shutil.rmtree(work, ignore_errors=True)

    step("report")
    for relay in dict.fromkeys(r for r, *_ in RESULTS):
        mine = [r for r in RESULTS if r[0] == relay]
        print(f"{relay:20} {sum(ok for *_, ok, _ in mine)}/{len(mine)}")
    # Go before and after the rollback, and the round trip, must all pass;
    # native fails only for surfaces whose lane has not landed yet.
    must = [r for r in RESULTS if r[0] != "native" and not r[2]]
    for relay, name, _, detail in must:
        print(f"MUST  [{relay}] {name}  {detail}")
    sys.exit(1 if must else 0)


if __name__ == "__main__":
    main()
