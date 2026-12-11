"""Go relay SQLite to relay-native D1, and back (relay-native plan, lane E).

    uv run python relay-native/migrate/migrate.py export SNAPSHOT [--bindings DB] --out import.sql
    uv run python relay-native/migrate/migrate.py import import.sql [--persist-to DIR | --remote]
    uv run python relay-native/migrate/migrate.py verify import.sql.manifest.json [--persist-to DIR | --remote]
    uv run python relay-native/migrate/migrate.py reverse SNAPSHOT --out rollback.db [--bindings-out DB] [--persist-to DIR | --remote]

SNAPSHOT is the Go relay's state DB as frozen at the freeze (a
`litestream restore`), never the live file: it is opened immutable, which
also reads a 0444 WAL-mode file; BINDINGS is its APNs bindings DB,
when push was on. Every value is carried as SQLite's own quote() literal,
read from SQLite on one side and from D1 on the other, so nothing passes
through a JSON number: the Go relay's nanosecond times exceed 2^53.

Fails loud: a Go table or column this file does not know, a required column
missing, a D1 table a rollback could not hold, or a non-empty target.
Local (`wrangler d1 execute --local`) is the default; --remote is for the
cutover runbook only.
"""

import argparse
import hashlib
import json
import sqlite3
import subprocess
import sys
from dataclasses import dataclass, field
from pathlib import Path

RELAY_NATIVE = Path(__file__).resolve().parent.parent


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
    "oauth_records": "OAuth waits on decision 1 (library: clients re-authorize once; port: lane C adds it here)",
    "oauth_settings": "OAuth waits on decision 1 (the consent key becomes a Worker secret either way)",
    "_litestream_seq": "Litestream's bookkeeping",
    "_litestream_lock": "Litestream's bookkeeping",
    "sqlite_sequence": "SQLite's own",
}
# D1 tables a rollback to Go does not carry, and why. Any other D1 table stops a reverse export.
NATIVE_ONLY = {
    "push_challenges": "open for minutes; Go keeps them in memory, and the app re-registers",
    "push_provider_tokens": "a 1-hour APNs token; Go mints its own",
    "d1_migrations": "D1's migration ledger",
    "sqlite_sequence": "SQLite's own",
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


def read_go(snapshot: str, bindings: str | None) -> tuple[dict[str, list[list[str]]], dict[str, int]]:
    """Every migrated table's rows, and the row counts of those left behind."""
    dbs = {"state": open_ro(snapshot), "bindings": open_ro(bindings) if bindings else None}
    rows: dict[str, list[list[str]]] = {}
    for role, db in dbs.items():
        if db is None:
            continue
        mine = {t.source for t in TABLES if t.db == role}
        unknown = sorted(set(tables_of(db)) - mine - set(NOT_MIGRATED))
        if unknown:
            fail(f"{role} DB has tables this migration does not know: {unknown}; add each to TABLES or NOT_MIGRATED")
    left = {}
    for t in TABLES:
        db = dbs[t.db]
        rows[t.target] = source_rows(db, t) if db is not None and t.source in tables_of(db) else []
    for name in NOT_MIGRATED:
        if name in tables_of(dbs["state"]):
            left[name] = dbs["state"].execute(f"SELECT COUNT(*) FROM {name}").fetchone()[0]
    return rows, left


# --- the D1 side ---------------------------------------------------------------


class D1:
    def __init__(self, persist_to: str | None, remote: bool):
        # wrangler runs from relay-native/, so a relative directory is resolved here, where the operator gave it.
        self.where = ["--remote"] if remote else ["--local"] + (["--persist-to", str(Path(persist_to).resolve())] if persist_to else [])

    def _run(self, *args: str) -> str:
        cmd = ["npx", "wrangler", "d1", "execute", "RELAY_DB", *self.where, *args]
        done = subprocess.run(cmd, check=False, cwd=RELAY_NATIVE, capture_output=True, text=True)
        if done.returncode:
            fail(f"wrangler d1 execute failed:\n{done.stdout[-2000:]}{done.stderr[-2000:]}")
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


# --- commands --------------------------------------------------------------------


def export(a) -> None:
    rows, left = read_go(a.snapshot, a.bindings)
    out = Path(a.out)
    with out.open("w") as f:
        f.write("-- Generated by relay-native/migrate/migrate.py export. One INSERT per Go row.\n")
        for t in TABLES:
            for row in rows[t.target]:
                f.write(f"INSERT INTO {t.target} ({', '.join(t.columns)}) VALUES ({', '.join(row)});\n")
    manifest = {t.target: {"rows": len(rows[t.target]), "sha256": checksum(rows[t.target])} for t in TABLES}
    Path(f"{a.out}.manifest.json").write_text(json.dumps({"tables": manifest, "not_migrated": left}, indent=2) + "\n")
    for t in TABLES:
        print(f"{t.target:22} {len(rows[t.target]):>7} rows")
    for name, n in left.items():
        print(f"{name:22} {n:>7} rows NOT migrated: {NOT_MIGRATED[name]}")
    print(f"wrote {out} and {out}.manifest.json")


def import_(a) -> None:
    d1 = D1(a.persist_to, a.remote)
    full = {t.target: n for t in TABLES if (n := d1.count(t.target))}
    if full:
        fail(f"D1 targets are not empty, refusing to import over them: {full}")
    d1.execute_file(a.sql)
    print(f"imported {a.sql}")


def verify(a) -> None:
    d1 = D1(a.persist_to, a.remote)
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
    rollback to the Go relay loses nothing native wrote. relay_homes and the
    tables never migrated come from the snapshot: homes re-elect on connect."""
    d1 = D1(a.persist_to, a.remote)
    known = {t.target for t in TABLES} | set(NATIVE_ONLY)
    unknown = sorted(set(d1.tables()) - known)
    if unknown:
        fail(f"D1 has tables a rollback would lose: {unknown}; add each to TABLES or NATIVE_ONLY")
    snap = open_ro(a.snapshot)
    out = Path(a.out)
    if out.exists():
        fail(f"{out} exists; write the rollback to a new file")
    db = sqlite3.connect(f"file:{out}", uri=True)  # URI mode, so the snapshot attaches read-only
    for name, ddl in snap.execute("SELECT name, sql FROM sqlite_master WHERE type='table' AND sql IS NOT NULL AND name NOT LIKE '\\_litestream%' ESCAPE '\\' AND name <> 'sqlite_sequence'"):
        db.execute(ddl)
    for (ddl,) in snap.execute("SELECT sql FROM sqlite_master WHERE type='index' AND sql IS NOT NULL"):
        db.execute(ddl)
    carried = {}
    for t in TABLES:
        if t.db != "state":
            continue
        if t.source == "relay_homes":
            continue  # copied from the snapshot below
        cols = [c for c in columns_of(db, t.source)]
        lost = sorted(set(t.columns) - set(cols))
        if lost:
            fail(f"Go's {t.source} lacks D1 columns {lost}; a rollback would drop them")
        rows = d1.rows(t)
        db.executemany(f"INSERT INTO {t.source} ({', '.join(t.columns)}) VALUES ({', '.join('?' * len(t.columns))})", [[_value(v) for v in r] for r in rows])
        carried[t.source] = rows
    db.commit()
    db.execute("ATTACH DATABASE ? AS snap", (f"file:{a.snapshot}?immutable=1",))
    for name in ["relay_homes", *NOT_MIGRATED]:
        if name in tables_of(snap) and not name.startswith("_litestream") and name != "sqlite_sequence":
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
    db.close()
    bindings = next(t for t in TABLES if t.db == "bindings")
    rows = d1.rows(bindings)
    if a.bindings_out:
        b = sqlite3.connect(a.bindings_out)
        b.execute(GO_BINDINGS_DDL)
        b.executemany(f"INSERT INTO push_bindings ({', '.join(bindings.columns)}) VALUES (?, ?, ?, ?)", [[_value(v) for v in r] for r in rows])
        b.commit()
        print(f"OK   push_bindings          {len(rows):>7} rows from D1 into {a.bindings_out}")
    elif rows:
        fail(f"D1 holds {len(rows)} push bindings; give --bindings-out so the rollback keeps them")
    print(f"wrote {out}")


def _value(literal: str):
    """A quote() literal back to the value it spells (the types these tables use)."""
    if literal == "NULL":
        return None
    if literal.startswith("'"):
        return literal[1:-1].replace("''", "'")
    if literal.startswith(("X'", "x'")):
        return bytes.fromhex(literal[2:-1])
    return int(literal) if literal.lstrip("-").isdigit() else float(literal)


def main() -> None:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)

    def d1_args(s):
        s.add_argument("--persist-to", help="local D1 state directory (wrangler's --persist-to)")
        s.add_argument("--remote", action="store_true", help="the deployed D1: the cutover runbook only")

    s = sub.add_parser("export")
    s.add_argument("snapshot")
    s.add_argument("--bindings")
    s.add_argument("--out", required=True)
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
    d1_args(s)
    s.set_defaults(run=reverse)
    a = p.parse_args()
    a.run(a)


if __name__ == "__main__":
    main()
