"""migrate.py without wrangler: export against small Go-shaped snapshots, and
reverse against a fake D1. Run: python3 -m unittest relay-native/migrate/test_migrate.py
"""

import importlib.util
import json
import os
import re
import sqlite3
import stat
import sys
import tempfile
import unittest
from pathlib import Path
from typing import ClassVar
from unittest import mock

# Loaded by path under its own name: run from relay-native/, "migrate" is this
# folder (a namespace package), not the script.
_spec = importlib.util.spec_from_file_location("migrate_tool", Path(__file__).resolve().parent / "migrate.py")
migrate = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(migrate)

KEY = ["'aa'", "'token-aa'", "'key_1'", "'minted'", "1765400000000000000", "NULL", "NULL", "''"]


def go_snapshot(path: Path, keys: bool = True, homes: bool = True) -> None:
    """A Go relay state DB, as small as the migration accepts."""
    db = sqlite3.connect(path)
    for t in migrate.TABLES:
        if t.db == "state":
            db.execute(f"CREATE TABLE {t.source} ({', '.join(t.columns)}, PRIMARY KEY ({t.key}))")
    db.execute("CREATE TABLE oauth_settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)")  # Go's (oauth_store.go)
    db.execute("INSERT INTO oauth_settings VALUES ('consent_key', 'secret')")
    # Go's own schema (relayserver/oauth_store.go), with one grant.
    db.execute("CREATE TABLE oauth_records (kind TEXT NOT NULL,key TEXT NOT NULL,data TEXT NOT NULL,expires INTEGER NOT NULL,owner TEXT NOT NULL,PRIMARY KEY(kind,key))")
    db.execute("INSERT INTO oauth_records VALUES ('grant', 'g1', '{}', 9999999999999999999 / 1000, 'token-aa')")
    if keys:
        db.execute(f"INSERT INTO relay_keys VALUES ({', '.join(KEY)})")
    if homes:
        db.execute("INSERT INTO relay_homes VALUES ('token-aa', 'desk', 'inst', 1765400000)")
    db.commit()
    db.close()


class FakeD1:
    """D1 as reverse reads it: rows per target table, as quote() literals."""

    rows_by_table: ClassVar[dict[str, list[list[str]]]] = {}
    fail_on: ClassVar[str | None] = None

    executed: ClassVar[list[str]] = []

    def __init__(self, persist_to, remote, config=None, env=None):
        if remote != bool(config):
            migrate.fail("--remote and --config go together")
        if env and not remote:
            migrate.fail("--env goes with --remote and --config")
        self.name = migrate.remote_target(config, env)[0] if remote else "local"
        self.env = ["-e", env] if env else []

    def count(self, table):
        return len(FakeD1.rows_by_table.get(table, []))

    def execute_file(self, path):
        sql = Path(path).read_text()
        FakeD1.executed.append(sql)
        for table in re.findall(r"^DELETE FROM (\w+);$", sql, re.MULTILINE):
            FakeD1.rows_by_table[table] = []

    def bookmark(self):
        return "00000085-0000024c-00004c6d-8e61117bf38d7adb71b934ebbf891683"

    def tables(self):
        return [t.target for t in migrate.TABLES] + ["d1_migrations"]

    def rows(self, t, columns=None, page=1000):
        if t.target == FakeD1.fail_on:
            raise RuntimeError("D1 went away mid-read")
        return FakeD1.rows_by_table.get(t.target, [])


class MigrateTest(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.umask = os.umask(0o022)  # an operator's usual umask; main() must tighten it
        FakeD1.rows_by_table = {"relay_keys": [KEY], "relay_homes_seed": [["'token-aa'", "'moved'", "''", "1"]]}
        FakeD1.fail_on = None
        FakeD1.executed = []

    def tearDown(self):
        os.umask(self.umask)

    def main(self, *argv: str) -> None:
        with mock.patch.object(sys, "argv", ["migrate.py", *argv]), mock.patch.object(migrate, "D1", FakeD1):
            migrate.main()

    def refuses(self, *argv: str) -> str:
        with self.assertRaises(SystemExit) as e:
            self.main(*argv)
        return str(e.exception.code)

    def mode(self, path: Path) -> int:
        return stat.S_IMODE(path.stat().st_mode)

    # --- export -------------------------------------------------------------

    def test_export_files_are_private(self):
        go_snapshot(self.dir / "snap.db")
        self.main("export", str(self.dir / "snap.db"), "--out", str(self.dir / "import.sql"))
        self.assertEqual(self.mode(self.dir / "import.sql"), 0o600)
        self.assertEqual(self.mode(self.dir / "import.sql.manifest.json"), 0o600)
        self.assertEqual(self.mode(self.dir / "import.sql.oauth-clients.json"), 0o600)
        manifest = json.loads((self.dir / "import.sql.manifest.json").read_text())
        self.assertEqual(manifest["tables"]["relay_keys"]["rows"], 1)
        self.assertEqual(manifest["not_migrated"], {"oauth_records": 1, "oauth_settings": 1})

    def test_export_reports_share_cap_counts(self):
        go_snapshot(self.dir / "snap.db")
        db = sqlite3.connect(self.dir / "snap.db")
        later, past = 4_000_000_000_000_000_000, 1_000_000_000_000_000_000
        share = "INSERT INTO relay_shares (share_id, user_id, peer_name, peer_id, permissions, created_at, expires_at, machine) VALUES (?, ?, 'p', '', 'ro', 1, ?, '')"
        db.execute(share, ("s-null", "token-aa", None))  # no expiry: counted, and live
        db.executemany(share, [(f"s-big-{i}", "token-big", later) for i in range(101)])  # 101 live: over the cap
        db.execute(share, ("s-big-old", "token-big", past))  # expired: not live
        db.executemany(share, [(f"s-at-{i}", "token-at", later) for i in range(100)])  # exactly the cap: its next is refused
        db.executemany(share, [(f"s-under-{i}", "token-under", later) for i in range(99)])  # one below: not counted
        db.commit()
        db.close()
        with mock.patch("builtins.print") as out:
            self.main("export", str(self.dir / "snap.db"), "--out", str(self.dir / "import.sql"))
        said = [str(c.args[0]) for c in out.call_args_list]
        self.assertIn("relay_shares with no expiry (expires_at IS NULL): 1", said)
        self.assertIn("accounts at or over 100 live shares (their next share is refused): 2", said)
        manifest = json.loads((self.dir / "import.sql.manifest.json").read_text())
        self.assertEqual(manifest["share_caps"], {"no_expiry": 1, "accounts_at_cap": 2})
        self.assertEqual(manifest["tables"]["relay_shares"]["rows"], 302)  # reported, never refused

    def test_share_cap_is_natives(self):
        ts = (Path(__file__).resolve().parent.parent / "src" / "api" / "shares.ts").read_text()
        self.assertEqual(int(re.search(r"const MAX_LIVE_SHARES = (\d+);", ts).group(1)), migrate.MAX_LIVE_SHARES)

    def test_export_says_why_oauth_is_not_carried(self):
        go_snapshot(self.dir / "snap.db")
        with mock.patch("builtins.print") as out:
            self.main("export", str(self.dir / "snap.db"), "--out", str(self.dir / "import.sql"))
        said = "\n".join(str(c.args[0]) for c in out.call_args_list)
        for table in ("oauth_records", "oauth_settings"):
            self.assertRegex(said, rf"{table} +1 rows NOT migrated: decision 1: clients re-sign-in")

    def test_export_writes_linked_clients_for_oauth_kv(self):
        go_snapshot(self.dir / "snap.db")
        db = sqlite3.connect(self.dir / "snap.db")
        later = 4_000_000_000 * 1_000_000_000

        def client(cid, linked, redirect):
            data = json.dumps({"client_id": cid, "client_name": cid, "redirect_uris": [redirect], "token_endpoint_auth_method": "none", "Linked": linked})
            db.execute("INSERT INTO oauth_records VALUES ('client', ?, ?, ?, '')", (cid, data, later))

        client("rwc_linked", True, "https://claude.ai/api/mcp/auth_callback")
        client("rwc_unlinked", False, "https://claude.ai/api/mcp/auth_callback")  # never issued a token: left behind
        client("rwc_badcallback", True, "http://example.com/cb")  # native would not register it: skipped, counted
        db.commit()
        db.close()
        with mock.patch("builtins.print") as out:
            self.main("export", str(self.dir / "snap.db"), "--out", str(self.dir / "import.sql"))
        said = [str(c.args[0]) for c in out.call_args_list]
        self.assertIn("oauth clients: 1 linked registrations to OAUTH_KV, 1 skipped (a callback native would not register), 1 dropped (unlinked, or expiring within a minute)", said)
        entries = json.loads((self.dir / "import.sql.oauth-clients.json").read_text())
        self.assertEqual([e["key"] for e in entries], ["client:rwc_linked"])
        self.assertEqual(entries[0]["expiration"], 4_000_000_000)
        manifest = json.loads((self.dir / "import.sql.manifest.json").read_text())
        self.assertEqual(manifest["oauth_clients"], {"entries": 1, "skipped": 1, "dropped": 1})  # adds up to the 3 client rows
        self.assertEqual(manifest["not_migrated"]["oauth_records"], 4)  # every row is still named; grants never go

    def test_export_refuses_a_file_that_is_not_a_go_relay_db(self):
        sqlite3.connect(self.dir / "empty.db").close()
        self.assertIn("no relay_keys table", self.refuses("export", str(self.dir / "empty.db"), "--out", str(self.dir / "x.sql")))
        self.assertIn("no such file", self.refuses("export", str(self.dir / "missing.db"), "--out", str(self.dir / "x.sql")))
        self.assertFalse((self.dir / "x.sql").exists())

    def test_export_refuses_no_keys_unless_told(self):
        go_snapshot(self.dir / "snap.db", keys=False)
        self.assertIn("no relay keys", self.refuses("export", str(self.dir / "snap.db"), "--out", str(self.dir / "a.sql")))
        self.main("export", str(self.dir / "snap.db"), "--out", str(self.dir / "b.sql"), "--allow-no-keys")
        self.assertTrue((self.dir / "b.sql").exists())

    def test_export_never_overwrites(self):
        go_snapshot(self.dir / "snap.db")
        (self.dir / "import.sql.manifest.json").write_text("{}")
        self.assertIn("refusing to overwrite", self.refuses("export", str(self.dir / "snap.db"), "--out", str(self.dir / "import.sql")))
        self.assertFalse((self.dir / "import.sql").exists())
        self.assertEqual((self.dir / "import.sql.manifest.json").read_text(), "{}")
        (self.dir / "b.sql.oauth-clients.json").write_text("[]")
        self.assertIn("refusing to overwrite", self.refuses("export", str(self.dir / "snap.db"), "--out", str(self.dir / "b.sql")))
        self.assertFalse((self.dir / "b.sql").exists())

    # --- the D1 schema ----------------------------------------------------------

    def test_every_d1_table_is_migrated_or_native_only(self):
        # A table a D1 migration adds that neither list names would stop a
        # rollback's reverse export (unknown D1 table): catch it here instead.
        sql = "".join(p.read_text() for p in sorted((Path(__file__).resolve().parent.parent / "migrations").glob("*.sql")))
        made = set(re.findall(r"CREATE TABLE (?:IF NOT EXISTS )?(\w+)", sql, re.IGNORECASE))
        self.assertTrue(made)
        self.assertEqual(sorted(made - {t.target for t in migrate.TABLES} - set(migrate.NATIVE_ONLY) - set(migrate.NATIVE_RECORDS)), [])
        self.assertEqual(set(migrate.NATIVE_ONLY) & set(migrate.NATIVE_RECORDS), set())

    # --- the remote target, and clear -------------------------------------------

    def config(self, ident: str) -> Path:
        path = self.dir / "wrangler.shadow.jsonc"
        path.write_text(f'''{{
  // a comment, as wrangler.jsonc has: https://example.invalid
  "name": "repowire-relay-shadow",
  "d1_databases": [{{ "binding": "RELAY_DB", "database_name": "repowire-relay-native-shadow", "database_id": "{ident}" }}],
}}''')
        return path

    def test_remote_target_is_the_configs_relay_db(self):
        cfg = self.config("6d78135c-f806-4ac6-b80d-dcaf6eb2c12b")
        self.assertEqual(migrate.remote_target(str(cfg)), ("repowire-relay-native-shadow", "6d78135c-f806-4ac6-b80d-dcaf6eb2c12b"))

    def test_remote_target_reads_the_repos_config_by_env(self):
        # The T0 target is the repo's own wrangler.jsonc: env.production names
        # production's D1, and its top level is the placeholder, refused.
        repo = str(Path(__file__).resolve().parent.parent / "wrangler.jsonc")
        name, ident = migrate.remote_target(repo, "production")
        self.assertEqual(name, "repowire-relay-native")
        self.assertNotEqual(ident, migrate.PLACEHOLDER_ID)
        for env, why in ((None, "placeholder"), ("staging", "no env 'staging'")):
            with self.assertRaises(SystemExit) as e:
                migrate.remote_target(repo, env)
            self.assertIn(why, str(e.exception.code))

    def test_env_goes_to_wrangler_and_only_with_remote(self):
        repo = str(Path(__file__).resolve().parent.parent / "wrangler.jsonc")
        with mock.patch("builtins.print"):
            d1 = migrate.D1(None, True, repo, "production")
        self.assertEqual(d1.name, "repowire-relay-native")
        self.assertEqual(d1.where[-2:], ["-e", "production"])
        with mock.patch.object(migrate.subprocess, "run", return_value=mock.Mock(returncode=0, stdout='{"bookmark": "00000085-0000024c-00004c6d-8e61117bf38d7adb"}', stderr="")) as run:
            d1.bookmark()
        self.assertEqual(run.call_args.args[0][-2:], ["-e", "production"])
        self.assertIn("--env", self.refuses("verify", "m.json", "--env", "production"))

    def test_remote_target_ignores_comments_and_strings_that_look_like_them(self):
        path = self.dir / "w.jsonc"
        path.write_text('''{
  /* "d1_databases": [{ "binding": "RELAY_DB", "database_id": "nope" }] */
  "name": "x", // https://example.invalid, "binding": "RELAY_DB"
  "url": "https://a//b /* not a comment */",
  "d1_databases": [
    { "binding": "OTHER", "database_name": "other", "database_id": "11111111-1111-1111-1111-111111111111" },
    { "binding": "RELAY_DB", "database_name": "relay", "database_id": "6d78135c-f806-4ac6-b80d-dcaf6eb2c12b", },
  ],
}''')
        self.assertEqual(migrate.remote_target(str(path)), ("relay", "6d78135c-f806-4ac6-b80d-dcaf6eb2c12b"))

    def test_remote_refuses_the_placeholder_and_a_missing_config(self):
        with self.assertRaises(SystemExit) as e:
            migrate.remote_target(str(self.config(migrate.PLACEHOLDER_ID)))
        self.assertIn("placeholder", str(e.exception.code))
        self.assertIn("--config", self.refuses("verify", "m.json", "--remote"))
        self.assertIn("--config", self.refuses("verify", "m.json", "--config", str(self.config("6d78135c-f806-4ac6-b80d-dcaf6eb2c12b"))))

    def test_clear_empties_only_migrated_tables_after_a_bookmark(self):
        cfg = self.config("6d78135c-f806-4ac6-b80d-dcaf6eb2c12b")
        FakeD1.rows_by_table["push_challenges"] = [["'c'"]]
        with mock.patch("builtins.print") as out:
            self.main("clear", "--remote", "--config", str(cfg), "--confirm", "repowire-relay-native-shadow")
        said = [str(c.args[0]) for c in out.call_args_list]
        self.assertTrue(any(line.startswith("bookmark before clear: 00000085-") for line in said))
        self.assertEqual(len(FakeD1.executed), 1)  # one file: atomic remotely
        self.assertEqual(sorted(re.findall(r"DELETE FROM (\w+);", FakeD1.executed[0])), sorted(t.target for t in migrate.TABLES))
        self.assertTrue(all(not FakeD1.rows_by_table.get(t.target) for t in migrate.TABLES))
        self.assertEqual(FakeD1.rows_by_table["push_challenges"], [["'c'"]])  # native-only: untouched

    def test_clear_refuses_without_a_bookmark(self):
        cfg = self.config("6d78135c-f806-4ac6-b80d-dcaf6eb2c12b")
        with mock.patch.object(FakeD1, "bookmark", lambda self: migrate.fail("no Time Travel bookmark")):
            self.assertIn("bookmark", self.refuses("clear", "--remote", "--config", str(cfg), "--confirm", "repowire-relay-native-shadow"))
        self.assertEqual(FakeD1.executed, [])

    def test_clear_wants_the_database_named(self):
        cfg = self.config("6d78135c-f806-4ac6-b80d-dcaf6eb2c12b")
        self.assertIn("--confirm", self.refuses("clear", "--remote", "--config", str(cfg), "--confirm", "local"))
        self.assertIn("--confirm", self.refuses("clear", "--confirm", "repowire-relay-native-shadow"))
        self.assertEqual(FakeD1.executed, [])
        self.assertEqual(FakeD1.rows_by_table["relay_keys"], [KEY])

    # --- reverse --------------------------------------------------------------

    def test_reverse_leaves_homes_to_re_elect_and_is_private(self):
        go_snapshot(self.dir / "snap.db")
        self.main("reverse", str(self.dir / "snap.db"), "--out", str(self.dir / "rollback.db"))
        db = sqlite3.connect(self.dir / "rollback.db")
        # The snapshot's home ('desk') and native's moved one are both absent: Go re-elects.
        self.assertEqual(db.execute("SELECT COUNT(*) FROM relay_homes").fetchone(), (0,))
        self.assertEqual(db.execute("SELECT key_hash FROM relay_keys").fetchall(), [("aa",)])
        self.assertEqual(db.execute("SELECT value FROM oauth_settings WHERE key = 'consent_key'").fetchall(), [("secret",)])
        # Go's grants stay behind: native may have revoked them since the freeze.
        self.assertEqual(db.execute("SELECT COUNT(*) FROM oauth_records").fetchone(), (0,))
        self.assertEqual(self.mode(self.dir / "rollback.db"), 0o600)
        self.assertEqual([p.name for p in self.dir.iterdir() if p.name.startswith(".")], [])

    def test_a_failed_reverse_leaves_nothing_and_a_rerun_works(self):
        go_snapshot(self.dir / "snap.db")
        FakeD1.fail_on = "relay_shares"
        with self.assertRaises(RuntimeError):
            self.main("reverse", str(self.dir / "snap.db"), "--out", str(self.dir / "rollback.db"))
        self.assertEqual(sorted(p.name for p in self.dir.iterdir()), ["snap.db"])
        FakeD1.fail_on = None
        self.main("reverse", str(self.dir / "snap.db"), "--out", str(self.dir / "rollback.db"))
        self.assertTrue((self.dir / "rollback.db").exists())

    def test_reverse_checks_its_outputs_before_writing_anything(self):
        go_snapshot(self.dir / "snap.db")
        (self.dir / "bindings.db").write_text("")
        self.assertIn("refusing to overwrite", self.refuses("reverse", str(self.dir / "snap.db"), "--out", str(self.dir / "rollback.db"), "--bindings-out", str(self.dir / "bindings.db")))
        self.assertFalse((self.dir / "rollback.db").exists())
        FakeD1.rows_by_table["push_bindings"] = [["'ab'", "'token-aa'", "1", "'aa'"]]
        self.assertIn("give --bindings-out", self.refuses("reverse", str(self.dir / "snap.db"), "--out", str(self.dir / "rollback.db")))
        self.assertFalse((self.dir / "rollback.db").exists())

    def test_reverse_refuses_while_native_records_hold_rows(self):
        go_snapshot(self.dir / "snap.db")
        tables = [t.target for t in migrate.TABLES] + ["d1_migrations", *migrate.NATIVE_RECORDS, "managed_sessions", "managed_signins"]
        with mock.patch.object(FakeD1, "tables", lambda self: tables):
            # Empty: nothing Go cannot serve, so the rollback goes ahead as before.
            self.main("reverse", str(self.dir / "snap.db"), "--out", str(self.dir / "empty.db"))
            self.assertTrue((self.dir / "empty.db").exists())
            FakeD1.rows_by_table["managed_accounts"] = [["'1'"]]
            FakeD1.rows_by_table["managed_sessions"] = [["'d'"]]
            said = self.refuses("reverse", str(self.dir / "snap.db"), "--out", str(self.dir / "rollback.db"))
            self.assertIn("managed_accounts: 1 rows", said)
            self.assertIn("--leave-native-records", said)
            self.assertNotIn("managed_sessions", said)  # NATIVE_ONLY: dropped without asking
            self.assertFalse((self.dir / "rollback.db").exists())
            self.main("reverse", str(self.dir / "snap.db"), "--out", str(self.dir / "rollback.db"), "--leave-native-records")
        db = sqlite3.connect(self.dir / "rollback.db")
        names = {r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}
        self.assertEqual(names & {*migrate.NATIVE_RECORDS, "managed_sessions"}, set())
        self.assertEqual(FakeD1.executed, [])  # reverse never writes to D1: the records stay

    def test_reverse_writes_bindings_privately(self):
        go_snapshot(self.dir / "snap.db")
        FakeD1.rows_by_table["push_bindings"] = [["'ab'", "'token-aa'", "1", "'aa'"]]
        self.main("reverse", str(self.dir / "snap.db"), "--out", str(self.dir / "rollback.db"), "--bindings-out", str(self.dir / "b.db"))
        self.assertEqual(sqlite3.connect(self.dir / "b.db").execute("SELECT token, key_hash FROM push_bindings").fetchall(), [("ab", "aa")])
        self.assertEqual(self.mode(self.dir / "b.db"), 0o600)

    # --- wrangler's output ----------------------------------------------------

    def test_wrangler_failures_hide_row_values(self):
        out = "INSERT INTO relay_keys VALUES ('token-it''s', 'c0ffee00c0ffee00c0ffee00c0ffee00');\nError: UNIQUE constraint failed: relay_keys.key_hash"
        shown = migrate.redacted(out)
        self.assertNotIn("token-it", shown)
        self.assertNotIn("c0ffee00", shown)
        self.assertIn("UNIQUE constraint failed: relay_keys.key_hash", shown)
        self.assertLessEqual(len(migrate.redacted("x" * 10_000)), 1500)


if __name__ == "__main__":
    unittest.main()
