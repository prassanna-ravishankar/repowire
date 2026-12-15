"""oauth_clients.py against the golden fixture consent-flow.test.ts runs through
the library. Run: python3 -m unittest migrate/test_oauth_clients.py
"""

import importlib.util
import json
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
_spec = importlib.util.spec_from_file_location("oauth_clients", HERE / "oauth_clients.py")
oauth_clients = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(oauth_clients)
GOLDEN = json.loads((HERE.parent / "test/fixtures/oauth-client-import.golden.json").read_text())


def snapshot(path: Path, rows: list[dict]) -> None:
    db = sqlite3.connect(path)
    db.execute("CREATE TABLE oauth_records (kind TEXT NOT NULL,key TEXT NOT NULL,data TEXT NOT NULL,expires INTEGER NOT NULL,owner TEXT NOT NULL,PRIMARY KEY(kind,key))")
    for r in rows:
        c = json.loads(r["data"])
        db.execute("INSERT INTO oauth_records VALUES ('client', ?, ?, ?, ?)", (c["client_id"], r["data"], r["expires_ns"], "linked" if c["Linked"] else "unlinked"))
    # A grant and a refresh token stay behind (decision 1).
    db.execute("INSERT INTO oauth_records VALUES ('grant', 'g1', '{}', 4102444800000000000, 'u1')")
    db.execute("INSERT INTO oauth_records VALUES ('refresh', 'r1', '{}', 4102444800000000000, 'u1')")
    db.commit()
    db.close()


class OAuthClients(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.db = self.dir / "snapshot.db"

    def test_linked_clients_become_the_golden_kv_entries(self):
        snapshot(self.db, GOLDEN["go"])
        self.assertEqual(oauth_clients.kv_entries(str(self.db), GOLDEN["now"]), GOLDEN["kv"])

    def test_an_expired_or_nearly_expired_client_stays_behind(self):
        row = dict(GOLDEN["go"][0])
        snapshot(self.db, [row])
        expires = row["expires_ns"] // 1_000_000_000
        self.assertEqual(oauth_clients.kv_entries(str(self.db), expires - 59), [])
        self.assertEqual(len(oauth_clients.kv_entries(str(self.db), expires - 61)), 1)

    def test_the_cli_writes_a_private_file_and_never_overwrites(self):
        snapshot(self.db, GOLDEN["go"])
        out = self.dir / "clients.json"
        run = subprocess.run([sys.executable, str(HERE / "oauth_clients.py"), str(self.db), "--out", str(out)], capture_output=True, text=True)
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertIn("1 linked registrations", run.stdout)
        self.assertEqual(out.stat().st_mode & 0o777, 0o600)
        self.assertEqual([e["key"] for e in json.loads(out.read_text())], [e["key"] for e in GOLDEN["kv"]])
        again = subprocess.run([sys.executable, str(HERE / "oauth_clients.py"), str(self.db), "--out", str(out)], capture_output=True, text=True)
        self.assertNotEqual(again.returncode, 0)


if __name__ == "__main__":
    unittest.main()
