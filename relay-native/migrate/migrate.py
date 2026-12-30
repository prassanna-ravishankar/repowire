"""Go relay SQLite to relay-native D1, and back (relay-native plan, lane E).

    uv run python relay-native/migrate/migrate.py export SNAPSHOT [--bindings DB] --out import.sql
        (also writes import.sql.manifest.json, and import.sql.oauth-clients.json for OAUTH_KV)
    uv run python relay-native/migrate/migrate.py import import.sql [--persist-to DIR | --remote]
    uv run python relay-native/migrate/migrate.py verify import.sql.manifest.json [--persist-to DIR | --remote]
    uv run python relay-native/migrate/migrate.py reverse SNAPSHOT --out rollback.db [--bindings-out DB] [--leave-native-records] [--persist-to DIR | --remote]
    uv run python relay-native/migrate/migrate.py clear --confirm DATABASE_NAME [--persist-to DIR | --remote]

--remote takes --config, the wrangler config whose RELAY_DB names the deployed
D1 by id, and --env for one of its environments (production: `--config
wrangler.jsonc --env production`). The repo's top-level RELAY_DB is a
placeholder: the target is printed before anything is read or written, and
the placeholder refused.
clear empties every migrated table (and nothing else) in one file, for an
import that failed partway or a rehearsal on a used D1; remote, it first
records a Time Travel bookmark, the undo, and refuses without one.

SNAPSHOT is the Go relay's state DB as frozen at the freeze: a `litestream
restore` or a backup-API copy, never a raw copy of the live file. It is
opened immutable, which reads a 0444 WAL-mode file but ignores any -wal
beside it, so rows still in a live DB's WAL would be missed. BINDINGS is
its APNs bindings DB, when push was on. Every value is carried as SQLite's own quote() literal,
read from SQLite on one side and from D1 on the other, so nothing passes
through a JSON number: the Go relay's nanosecond times exceed 2^53.

OAuth grants and tokens stay behind (decision 1: every MCP client signs in
once). The linked client registrations go to OAUTH_KV, not D1: export writes
them as a `wrangler kv bulk put` file (oauth_clients.py), so a client keeps
its client_id and only signs in again.

Fails loud: a Go table or column this file does not know, a required column
missing, a snapshot with no relay keys, a D1 table a rollback could not hold,
a non-empty target, or an output file that already exists. Every file it
writes is private (umask 077): they hold key and pairing hashes, APNs
tokens, IP addresses and, in a rollback DB, the OAuth consent key.
Local (`wrangler d1 execute --local`) is the default; --remote is for the
cutover runbook only.
"""

import argparse
import hashlib
import importlib.util
import json
import os
import re
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import time
from dataclasses import dataclass, field
from pathlib import Path

RELAY_NATIVE = Path(__file__).resolve().parent.parent
# Loaded by path, as the tests load this file: run from relay-native/, "migrate"
# is a namespace package, so a plain import resolves only when run as a script.
_spec = importlib.util.spec_from_file_location("oauth_clients", Path(__file__).resolve().parent / "oauth_clients.py")
oauth_clients = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(oauth_clients)


@dataclass
class Table:
    source: str  # the Go relay's table
    target: str  # the D1 table
    key: str  # primary key: the order rows are compared in
    columns: list[str]  # every column, in D1's order
    # Literal for a column an older Go relay lacked (its ALTER TABLE default).
    defaults: dict[str, str] = field(default_factory=dict)
    db: str = "state"  # or "bindings": push_bindings is its own file in Go


TABLES = [
    Table("relay_keys", "relay_keys", "key_hash", ["key_hash", "tenant_id", "key_id", "origin", "created_at", "expires_at", "revoked_at", "label"], {"label": "''"}),
    Table("relay_pairings", "relay_pairings", "pair_id",
          ["pair_id", "tenant_id", "code_hash", "state", "created_at", "expires_at", "device_name", "claim_ip", "claim_hash", "key_id", "owner_ip"]),
    Table("relay_shares", "relay_shares", "share_id", ["share_id", "user_id", "peer_name", "peer_id", "permissions", "created_at", "expires_at", "machine"], {"machine": "''"}),
    # Seeds the Tenant objects; each reads its row on first wake and drops it.
    Table("relay_homes", "relay_homes_seed", "user_id", ["user_id", "machine", "install", "seen_at"]),
    Table("push_bindings", "push_bindings", "token", ["token", "user_id", "bound_at", "key_hash"], {"key_hash": "''"}, db="bindings"),
]

# Go tables that are not carried, and why. A Go table in neither list stops the migration.
NOT_MIGRATED = {
    "oauth_records": "decision 1: clients re-sign-in (native's OAuth library keeps its own grants; linked client registrations go to OAUTH_KV, below)",
    "oauth_settings": "decision 1: clients re-sign-in (native signs consent with a Worker secret)",
    "_litestream_seq": "Litestream's bookkeeping",
    "_litestream_lock": "Litestream's bookkeeping",
    "sqlite_sequence": "SQLite's own",
}
# Of NOT_MIGRATED, the tables a rollback leaves empty, and why; the rest come
# back from the snapshot. Go's grants: native revokes grants (a key rotated, a
# device revoked) in its library's storage, never here, so the snapshot's
# would bring back grants revoked since the freeze.
ROLLBACK_EMPTY = {
    "oauth_records": "decision 1: clients re-sign-in after a rollback too (the snapshot's grants may since have been revoked)",
}
# D1 tables a rollback to Go does not carry, and why. Any other D1 table stops a reverse export.
NATIVE_ONLY = {
    "push_challenges": "open for minutes; Go keeps them in memory, and the app re-registers",
    "push_provider_tokens": "a 1-hour APNs token; Go mints its own",
    "oauth_refresh_used": "decision 1: refresh-token tombstones; Go's grants are not carried either way",
    "oauth_grant_revoked": "decision 1: revoked native grants; a rollback drops every grant",
    "oauth_tenant_revoked": "decision 1: per-account grant revocation watermark",
    "oauth_consent_used": "decision 1: approved consent requests, kept for 10 minutes; a rollback drops every grant",
    "managed_signins": "GitHub sign-in state, open for minutes; Go has no Managed",
    "managed_sessions": "Managed dashboard sessions; Go has no Managed, and members sign in again on return",
    "d1_migrations": "D1's migration ledger",
    "sqlite_sequence": "SQLite's own",
}
# D1 tables that are native's own durable records, which Go cannot serve. A
# reverse leaves them in D1 (it only reads D1), so a return to native finds
# them, but while they hold rows it refuses without --leave-native-records:
# under Go those decisions are not enforced and the audit trail stops.
NATIVE_RECORDS = {
    "managed_accounts": "Managed access decisions (role, approval, monthly limit); Managed is off under Go",
    "managed_access_events": "the Managed access audit trail; nothing is appended under Go",
}
# push_bindings as Go creates it (relayserver/apns_bindings.go), for a
# rollback when the snapshot had no bindings DB (push was off in Go).
GO_BINDINGS_DDL = "CREATE TABLE push_bindings (token TEXT PRIMARY KEY, user_id TEXT NOT NULL, bound_at INTEGER NOT NULL, key_hash TEXT NOT NULL DEFAULT '')"


def fail(why: str) -> None:
    sys.exit(f"migrate: {why}")


def checksum(rows: list[list[str]]) -> str:
    h = hashlib.sha256()
    for row in rows:
        h.update(("\x1f".join(row) + "\n").encode())
    return h.hexdigest()


def quoted(columns: list[str]) -> str:
    return ", ".join(f"quote({c})" for c in columns)


# --- the Go side ---------------------------------------------------------------


def open_ro(path: str) -> sqlite3.Connection:
    if not Path(path).is_file():
        fail(f"{path}: no such file")
    return sqlite3.connect(f"file:{path}?immutable=1", uri=True)


def tables_of(db: sqlite3.Connection) -> list[str]:
    return [r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")]


def columns_of(db: sqlite3.Connection, table: str) -> list[str]:
    return [r[1] for r in db.execute(f"PRAGMA table_info({table})")]


def source_rows(db: sqlite3.Connection, t: Table) -> list[list[str]]:
    """t's rows as D1 literals, in D1's column order; a column the Go table
    lacks takes its default, and one it has that D1 does not stops us."""
    have = columns_of(db, t.source)
    extra = sorted(set(have) - set(t.columns))
    if extra:
        fail(f"{t.source} has columns D1 would lose: {extra}")
    missing = [c for c in t.columns if c not in have and c not in t.defaults]
    if missing:
        fail(f"{t.source} lacks required columns {missing}")
    select = ", ".join(f"quote({c})" if c in have else repr(t.defaults[c]) for c in t.columns)
    return [list(r) for r in db.execute(f"SELECT {select} FROM {t.source} ORDER BY {t.key}")]


# Native's live-share cap (src/api/shares.ts MAX_LIVE_SHARES; a test keeps the two equal).
MAX_LIVE_SHARES = 100


def share_caps(db: sqlite3.Connection) -> dict[str, int]:
    """What native's share cap will meet, as counts (runbook step 4b): shares
    with no expiry, and accounts already at or over the cap in live shares
    (no expiry, or one still ahead): native inserts a share only while the
    live count is below the cap (shares.ts), so their next share is refused.
    Go has no cap. Reported, never a failure: what to do is Prass's decision."""
    if "relay_shares" not in tables_of(db):
        return {"no_expiry": 0, "accounts_at_cap": 0}
    now = time.time_ns()
    no_expiry = db.execute("SELECT COUNT(*) FROM relay_shares WHERE expires_at IS NULL").fetchone()[0]
    over = db.execute(
        "SELECT COUNT(*) FROM (SELECT user_id FROM relay_shares WHERE expires_at IS NULL OR expires_at > ? GROUP BY user_id HAVING COUNT(*) >= ?)",
        (now, MAX_LIVE_SHARES),
    ).fetchone()[0]
    return {"no_expiry": no_expiry, "accounts_at_cap": over}


def read_go(snapshot: str, bindings: str | None) -> tuple[dict[str, list[list[str]]], dict[str, int], dict[str, int]]:
    """Every migrated table's rows, the row counts of those left behind, and the share-cap counts."""
    dbs = {"state": open_ro(snapshot), "bindings": open_ro(bindings) if bindings else None}
    rows: dict[str, list[list[str]]] = {}
    for role, db in dbs.items():
        if db is None:
            continue
        mine = {t.source for t in TABLES if t.db == role}
        unknown = sorted(set(tables_of(db)) - mine - set(NOT_MIGRATED))
        if unknown:
            fail(f"{role} DB has tables this migration does not know: {unknown}; add each to TABLES or NOT_MIGRATED")
    if "relay_keys" not in tables_of(dbs["state"]):
        fail(f"{snapshot} has no relay_keys table: not a Go relay state DB (a wrong path, or an empty file)")
    left = {}
    for t in TABLES:
        db = dbs[t.db]
        rows[t.target] = source_rows(db, t) if db is not None and t.source in tables_of(db) else []
    for name in NOT_MIGRATED:
        if name in tables_of(dbs["state"]):
            left[name] = dbs["state"].execute(f"SELECT COUNT(*) FROM {name}").fetchone()[0]
    return rows, left, share_caps(dbs["state"])


# --- the D1 side ---------------------------------------------------------------


def redacted(output: str, limit: int = 1500) -> str:
    """wrangler's output on a failure, with what could be row values hidden:
    a failing statement echoes its SQL, whose literals are key hashes,
    tokens and addresses. Capped, from the end, where the error is."""
    hidden = re.sub(r"'(?:[^']|'')*'", "'…'", output)
    hidden = re.sub(r"\b[0-9a-fA-F]{16,}\b", "…", hidden)
    return hidden[-limit:]



PLACEHOLDER_ID = "00000000-0000-0000-0000-000000000000"


def jsonc(text: str):
    """A wrangler.jsonc as data: comments and trailing commas dropped, strings kept."""
    keep = lambda m: m.group(0) if m.group(0).startswith('"') else ""
    text = re.sub(r'"(?:\\.|[^"\\])*"|//[^\n]*|/\*.*?\*/', keep, text, flags=re.DOTALL)
    return json.loads(re.sub(r'"(?:\\.|[^"\\])*"|,(?=\s*[}\]])', keep, text))


def remote_target(config: str, env: str | None = None) -> tuple[str, str]:
    """The RELAY_DB database a wrangler config names, at its top level or in
    env.<env> as wrangler reads it (d1_databases is not inherited): (database_name, database_id)."""
    try:
        section = jsonc(Path(config).read_text())
    except (OSError, ValueError) as e:
        fail(f"{config}: not a readable wrangler config: {e}")
    where = f"{config} env {env!r}" if env else config
    if env:
        section = (section.get("env") or {}).get(env)
        if not isinstance(section, dict):
            fail(f"{config} has no env {env!r}")
    block = next((d for d in section.get("d1_databases") or [] if d.get("binding") == "RELAY_DB"), None)
    if not block:
        fail(f"{where} names no RELAY_DB D1 database")
    name, ident = str(block.get("database_name") or ""), str(block.get("database_id") or "")
    if not name or not re.fullmatch(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", ident) or ident == PLACEHOLDER_ID:
        fail(f"{where}: RELAY_DB needs a database_name and a real database_id (got {name!r}, {ident!r}); the repo's top-level RELAY_DB is only a placeholder")
    return name, ident


class D1:
    def __init__(self, persist_to: str | None, remote: bool, config: str | None = None, env: str | None = None):
        if remote != bool(config):
            fail("--remote and --config go together: --config names the deployed D1 that --remote writes")
        if env and not remote:
            fail("--env goes with --remote and --config: it picks the config's environment")
        if remote and persist_to:
            fail("--persist-to is local only")
        # wrangler runs from relay-native/, so a relative path is resolved here, where the operator gave it.
        if remote:
            self.name, ident = remote_target(config, env)
            self.config = str(Path(config).resolve())
            self.env = ["-e", env] if env else []
            self.where = ["--remote", "-c", self.config, *self.env]
            print(f"D1: remote {self.name} ({ident}) from {config}{f' env {env}' if env else ''}", flush=True)
        else:
            self.name, self.config, self.env = "local", None, []
            self.where = ["--local"] + (["--persist-to", str(Path(persist_to).resolve())] if persist_to else [])

    def _run(self, *args: str) -> str:
        cmd = ["npx", "wrangler", "d1", "execute", "RELAY_DB", *self.where, *args]
        done = subprocess.run(cmd, check=False, cwd=RELAY_NATIVE, capture_output=True, text=True)
        if done.returncode:
            fail(f"wrangler d1 execute failed:\n{redacted(done.stdout + done.stderr)}")
        return done.stdout

    def query(self, sql: str) -> list[dict]:
        out = self._run("--json", "--command", sql)
        return json.loads(out[out.index("[") :])[-1]["results"]

    def execute_file(self, path: str) -> None:
        self._run("--yes", "--file", str(Path(path).resolve()))

    def tables(self) -> list[str]:
        return [r["name"] for r in self.query("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE '\\_cf\\_%' ESCAPE '\\' ORDER BY name")]

    def rows(self, t: Table, columns: list[str] | None = None, page: int = 1000) -> list[list[str]]:
        cols = columns or t.columns
        out: list[list[str]] = []
        while True:
            got = self.query(f"SELECT {quoted(cols)} FROM {t.target} ORDER BY {t.key} LIMIT {page} OFFSET {len(out)}")
            out += [[r[f"quote({c})"] for c in cols] for r in got]
            if len(got) < page:
                return out

    def count(self, table: str) -> int:
        return self.query(f"SELECT COUNT(*) AS n FROM {table}")[0]["n"]

    def bookmark(self) -> str:
        """The remote database's current Time Travel bookmark: a restore point."""
        cmd = ["npx", "wrangler", "d1", "time-travel", "info", self.name, "--json", "-c", self.config, *self.env]
        done = subprocess.run(cmd, check=False, cwd=RELAY_NATIVE, capture_output=True, text=True)
        try:
            mark = json.loads(done.stdout[done.stdout.index("{") :])["bookmark"]
        except (ValueError, KeyError, TypeError):
            mark = ""
        if done.returncode or not re.fullmatch(r"[0-9a-f-]{16,}", str(mark)):
            fail(f"no Time Travel bookmark for {self.name}, so nothing is cleared:\n{redacted(done.stdout + done.stderr)}")
        return mark


# --- commands --------------------------------------------------------------------


def fresh(*paths: Path) -> None:
    """Refuse to write over a file: each run's outputs are its own."""
    there = [str(p) for p in paths if p.exists()]
    if there:
        fail(f"refusing to overwrite {', '.join(there)}; write to a new path")


def export(a) -> None:
    out, manifest_path, clients_path = Path(a.out), Path(f"{a.out}.manifest.json"), Path(f"{a.out}.oauth-clients.json")
    fresh(out, manifest_path, clients_path)
    rows, left, caps = read_go(a.snapshot, a.bindings)
    clients, skipped, dropped = oauth_clients.kv_entries(a.snapshot, time.time()) if "oauth_records" in left else ([], 0, 0)
    if not rows["relay_keys"] and not a.allow_no_keys:
        fail(f"{a.snapshot} has no relay keys; a production relay has some. Pass --allow-no-keys if this one really has none")
    with out.open("x") as f:
        f.write("-- Generated by relay-native/migrate/migrate.py export. One INSERT per Go row.\n")
        for t in TABLES:
            for row in rows[t.target]:
                f.write(f"INSERT INTO {t.target} ({', '.join(t.columns)}) VALUES ({', '.join(row)});\n")
    manifest = {t.target: {"rows": len(rows[t.target]), "sha256": checksum(rows[t.target])} for t in TABLES}
    with manifest_path.open("x") as f:
        f.write(json.dumps({"tables": manifest, "not_migrated": left, "share_caps": caps, "oauth_clients": {"entries": len(clients), "skipped": skipped, "dropped": dropped}}, indent=2) + "\n")
    with clients_path.open("x") as f:
        json.dump(clients, f)
    for t in TABLES:
        print(f"{t.target:22} {len(rows[t.target]):>7} rows")
    for name, n in left.items():
        print(f"{name:22} {n:>7} rows NOT migrated: {NOT_MIGRATED[name]}")
    print(f"relay_shares with no expiry (expires_at IS NULL): {caps['no_expiry']}")
    print(f"accounts at or over {MAX_LIVE_SHARES} live shares (their next share is refused): {caps['accounts_at_cap']}")
    print(oauth_clients.summary(len(clients), skipped, dropped))
    print(f"wrote {out}, {manifest_path.name} and {clients_path.name} (wrangler kv bulk put, OAUTH_KV)")


def import_(a) -> None:
    d1 = D1(a.persist_to, a.remote, a.config, a.env)
    full = {t.target: n for t in TABLES if (n := d1.count(t.target))}
    if full:
        fail(f"D1 targets are not empty, refusing to import over them: {full}")
    d1.execute_file(a.sql)
    print(f"imported {a.sql}")


def verify(a) -> None:
    d1 = D1(a.persist_to, a.remote, a.config, a.env)
    want = json.loads(Path(a.manifest).read_text())["tables"]
    bad = 0
    for t in TABLES:
        rows = d1.rows(t)
        got = {"rows": len(rows), "sha256": checksum(rows)}
        ok = got == want[t.target]
        bad += not ok
        print(f"{'OK  ' if ok else 'DIFF'} {t.target:22} {got['rows']:>7} rows" + ("" if ok else f" (Go: {want[t.target]['rows']} rows, checksums {'differ' if got['rows'] == want[t.target]['rows'] else '-'})"))
    if bad:
        fail(f"{bad} table(s) differ from the Go snapshot")
    print("D1 holds every migrated row exactly")


def reverse(a) -> None:
    """D1 back into the Go relay's own schema (taken from the snapshot), so a
    rollback to the Go relay loses nothing native wrote. The tables never
    migrated come from the snapshot, but for ROLLBACK_EMPTY's: Go's OAuth
    grants and clients are left empty, so MCP clients sign in again.

    relay_homes is left empty, so every tenant's first machine with an inbox
    is elected home again. Native keeps homes in its Tenant objects, not D1,
    and Go keeps a stored home for good (relayserver settleHome): the
    snapshot's rows would put back a home its owner moved under native, and
    it would stay there.

    Written to a temporary file and renamed into place, so a failed run
    leaves nothing a rerun would refuse."""
    out = Path(a.out)
    bindings_out = Path(a.bindings_out) if a.bindings_out else None
    fresh(out, *([bindings_out] if bindings_out else []))
    d1 = D1(a.persist_to, a.remote, a.config, a.env)
    present = set(d1.tables())
    known = {t.target for t in TABLES} | set(NATIVE_ONLY) | set(NATIVE_RECORDS)
    unknown = sorted(present - known)
    if unknown:
        fail(f"D1 has tables a rollback would lose: {unknown}; add each to TABLES, NATIVE_ONLY or NATIVE_RECORDS")
    held = {name: n for name in sorted(present & set(NATIVE_RECORDS)) if (n := d1.count(name))}
    if held and not a.leave_native_records:
        listed = "; ".join(f"{name}: {n} rows, {NATIVE_RECORDS[name]}" for name, n in held.items())
        fail(f"D1 holds native-only records Go cannot serve ({listed}); they stay in D1. Give --leave-native-records to roll back without them")
    bindings = next(t for t in TABLES if t.db == "bindings")
    binding_rows = d1.rows(bindings)
    if binding_rows and not bindings_out:
        fail(f"D1 holds {len(binding_rows)} push bindings; give --bindings-out so the rollback keeps them")
    snap = open_ro(a.snapshot)
    tmp = out.with_name(f".{out.name}.partial")
    btmp = bindings_out.with_name(f".{bindings_out.name}.partial") if bindings_out else None
    partials = [p for p in (tmp, btmp) if p]
    for p in partials:
        p.unlink(missing_ok=True)
    try:
        _reverse_into(tmp, a.snapshot, snap, d1)
        if bindings_out:
            b = sqlite3.connect(btmp)
            try:
                b.execute(GO_BINDINGS_DDL)
                b.executemany(f"INSERT INTO push_bindings ({', '.join(bindings.columns)}) VALUES (?, ?, ?, ?)", [[_value(v) for v in r] for r in binding_rows])
                b.commit()
            finally:
                b.close()
            btmp.rename(bindings_out)
            print(f"OK   push_bindings          {len(binding_rows):>7} rows from D1 into {bindings_out}")
        tmp.rename(out)
    finally:
        for p in partials:
            p.unlink(missing_ok=True)
            p.with_name(p.name + "-journal").unlink(missing_ok=True)
    print("--   relay_homes                  0 rows: every tenant re-elects its home on connect")
    for name, n in held.items():
        print(f"--   {name:22} {n:>7} rows left in D1: {NATIVE_RECORDS[name]}")
    for name, why in ROLLBACK_EMPTY.items():
        print(f"--   {name:22}       0 rows: {why}")
    print(f"wrote {out}")


def _reverse_into(path: Path, snapshot: str, snap: sqlite3.Connection, d1: "D1") -> None:
    db = sqlite3.connect(f"file:{path}", uri=True)  # URI mode, so the snapshot attaches read-only
    try:
        _fill(db, snapshot, snap, d1)
    finally:
        db.close()  # on a failure too, so SQLite removes its journal


def _fill(db: sqlite3.Connection, snapshot: str, snap: sqlite3.Connection, d1: "D1") -> None:
    for name, ddl in snap.execute("SELECT name, sql FROM sqlite_master WHERE type='table' AND sql IS NOT NULL AND name NOT LIKE '\\_litestream%' ESCAPE '\\' AND name <> 'sqlite_sequence'"):
        db.execute(ddl)
    for (ddl,) in snap.execute("SELECT sql FROM sqlite_master WHERE type='index' AND sql IS NOT NULL"):
        db.execute(ddl)
    carried = {}
    for t in TABLES:
        if t.db != "state":
            continue
        if t.source == "relay_homes":
            continue  # left empty: see reverse
        cols = [c for c in columns_of(db, t.source)]
        lost = sorted(set(t.columns) - set(cols))
        if lost:
            fail(f"Go's {t.source} lacks D1 columns {lost}; a rollback would drop them")
        rows = d1.rows(t)
        db.executemany(f"INSERT INTO {t.source} ({', '.join(t.columns)}) VALUES ({', '.join('?' * len(t.columns))})", [[_value(v) for v in r] for r in rows])
        carried[t.source] = rows
    db.commit()
    db.execute("ATTACH DATABASE ? AS snap", (f"file:{snapshot}?immutable=1",))
    for name in NOT_MIGRATED:
        if name in tables_of(snap) and not name.startswith("_litestream") and name != "sqlite_sequence" and name not in ROLLBACK_EMPTY:
            db.execute(f"INSERT INTO main.{name} SELECT * FROM snap.{name}")
    db.commit()
    db.execute("DETACH DATABASE snap")
    # The rollback must read back exactly what D1 holds.
    for t in TABLES:
        if t.source in carried:
            back = [list(r) for r in db.execute(f"SELECT {quoted(t.columns)} FROM {t.source} ORDER BY {t.key}")]
            if checksum(back) != checksum(carried[t.source]):
                fail(f"rollback {t.source} does not read back as D1 holds it")
            print(f"OK   {t.source:22} {len(back):>7} rows from D1")


def _value(literal: str):
    """A quote() literal back to the value it spells (the types these tables use)."""
    if literal == "NULL":
        return None
    if literal.startswith("'"):
        return literal[1:-1].replace("''", "'")
    if literal.startswith(("X'", "x'")):
        return bytes.fromhex(literal[2:-1])
    return int(literal) if literal.lstrip("-").isdigit() else float(literal)


def clear(a) -> None:
    """Empty every migrated table, in one file (atomic remotely), and nothing
    else: the D1 import can then run again. --confirm must name the database
    (\"local\" for a local one)."""
    d1 = D1(a.persist_to, a.remote, a.config, a.env)
    if a.confirm != d1.name:
        fail(f"--confirm must name the database being cleared ({d1.name!r}), not {a.confirm!r}")
    before = {t.target: d1.count(t.target) for t in TABLES}
    for name, n in before.items():
        print(f"{name:22} {n:>7} rows before")
    if a.remote:
        print(f"bookmark before clear: {d1.bookmark()} (restore: wrangler d1 time-travel restore {d1.name} --bookmark=<it> -c <config>{" -e <env>" if d1.env else ""})", flush=True)
    if any(before.values()):
        sql = Path(tempfile.mkdtemp()) / "clear.sql"
        sql.write_text("".join(f"DELETE FROM {t.target};\n" for t in TABLES))
        try:
            d1.execute_file(str(sql))
        finally:
            shutil.rmtree(sql.parent, ignore_errors=True)
    left = {t.target: n for t in TABLES if (n := d1.count(t.target))}
    if left:
        fail(f"tables not empty after clear: {left}")
    print(f"cleared {d1.name}: every migrated table is empty")


def main() -> None:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)

    def d1_args(s):
        s.add_argument("--persist-to", help="local D1 state directory (wrangler's --persist-to)")
        s.add_argument("--remote", action="store_true", help="the deployed D1: the cutover runbook only")
        s.add_argument("--config", help="with --remote: the wrangler config whose RELAY_DB has the deployed database's id")
        s.add_argument("--env", help="with --config: the config's environment whose RELAY_DB is the target (production)")

    s = sub.add_parser("export")
    s.add_argument("snapshot")
    s.add_argument("--bindings")
    s.add_argument("--out", required=True)
    s.add_argument("--allow-no-keys", action="store_true", help="export a snapshot whose relay_keys is empty (never production)")
    s.set_defaults(run=export)
    s = sub.add_parser("import")
    s.add_argument("sql")
    d1_args(s)
    s.set_defaults(run=import_)
    s = sub.add_parser("verify")
    s.add_argument("manifest")
    d1_args(s)
    s.set_defaults(run=verify)
    s = sub.add_parser("reverse")
    s.add_argument("snapshot")
    s.add_argument("--out", required=True)
    s.add_argument("--bindings-out")
    s.add_argument("--leave-native-records", action="store_true", help="roll back while D1 holds NATIVE_RECORDS rows (they stay in D1)")
    d1_args(s)
    s.set_defaults(run=reverse)
    s = sub.add_parser("clear")
    s.add_argument("--confirm", required=True, help="the database's name (from --config), or \"local\"")
    d1_args(s)
    s.set_defaults(run=clear)
    a = p.parse_args()
    os.umask(0o077)  # every file written here is private: see the module docstring
    a.run(a)


if __name__ == "__main__":
    main()
