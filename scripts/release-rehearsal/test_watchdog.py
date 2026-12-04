import json
import os
import pathlib
import socket
import sqlite3
import tempfile
import threading
import time
import unittest
from manifest import digest
import watchdog as w

# A real child process/listener and SQLite database, no model or daemon build.
FAKE = '''#!/usr/bin/python3
import http.server, json, os, pathlib, sqlite3
h=pathlib.Path(os.environ["HOME"])
c=json.loads((h/"config.json").read_text())
db=sqlite3.connect(h/"state.db"); db.execute("CREATE TABLE IF NOT EXISTS sentinel (value TEXT)"); db.commit(); db.close()
(h/"starts").open("a").write("LABEL\\n")
class Handler(http.server.BaseHTTPRequestHandler):
 def do_GET(self):
  self.send_response(200); self.end_headers(); self.wfile.write(b'{"status":"ok","schema_version":24}')
 def log_message(self,*a): pass
http.server.HTTPServer(("127.0.0.1",c["port"]),Handler).serve_forever()
'''


class WatchdogTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="rwwatch-")
        self.addCleanup(self.tmp.cleanup)
        self.h = pathlib.Path(self.tmp.name)
        (self.h/".release-rehearsal").touch()
        (self.h/"config.json").write_text(json.dumps(dict(port=18383)))
        self.old, self.new = self.h/"old", self.h/"new"
        for p in (self.old, self.new):
            p.write_text(FAKE.replace("LABEL", p.name)); p.chmod(0o700)
        self.om, self.nm = [dict(schema=24, state_fingerprint="same-reviewed-state", binary_sha256=digest(p)) for p in (self.old,self.new)]

    def test_forced_rollback_retains_intervening_sqlite_and_config_writes(self):
        errors=[]
        def sentinel():
            try:
                until=time.monotonic()+10
                while not (self.h/"candidate-ready").exists():
                    if time.monotonic()>until: raise RuntimeError("Candidate never ready")
                    time.sleep(.01)
                with sqlite3.connect(self.h/"state.db") as db:
                    db.execute("INSERT INTO sentinel VALUES ('written-after-switch')")
                (self.h/"config.json").write_text(json.dumps(dict(port=18383, sentinel="keep me")))
                with (self.h/".repowire/config.yaml").open("a") as config: config.write("# sentinel keep me\n")
            except Exception as e: errors.append(e)
        thread=threading.Thread(target=sentinel);thread.start()
        try:
            result=w.run(self.h,18383,self.old,self.new,self.om,self.nm,True,.5)
        finally: thread.join(timeout=11)
        self.assertFalse(errors)
        self.assertIn("ROLLBACK OK",result)
        with sqlite3.connect(self.h/"state.db") as db:
            self.assertEqual(db.execute("SELECT value FROM sentinel").fetchall(),[("written-after-switch",)])
        self.assertEqual(json.loads((self.h/"config.json").read_text())["sentinel"],"keep me")
        self.assertIn("# sentinel keep me", (self.h/".repowire/config.yaml").read_text())
        self.assertEqual((self.h/"starts").read_text().splitlines(),["old","new","old"])
        self.assertEqual((self.h/"launcher").resolve(),self.old.resolve())
        w.free(18383)

    def test_refuses_schema_migration_or_binary_mismatch_before_start(self):
        for changes in (dict(schema=25),dict(state_fingerprint="changed"),dict(binary_sha256="wrong")):
            with self.subTest(changes=changes):
                with self.assertRaises(RuntimeError): w.run(self.h,18383,self.old,self.new,self.om,self.nm|changes)
                self.assertFalse((self.h/"launcher").exists())

    def test_occupied_port_does_not_signal_or_switch(self):
        with socket.socket() as sock:
            sock.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1)
            sock.bind(("127.0.0.1",18383));sock.listen()
            with self.assertRaises(OSError): w.run(self.h,18383,self.old,self.new,self.om,self.nm)
            self.assertFalse((self.h/"launcher").exists())

    def test_unowned_home_refused(self):
        (self.h/".release-rehearsal").unlink()
        with self.assertRaises(RuntimeError): w.run(self.h,18383,self.old,self.new,self.om,self.nm)


if __name__ == "__main__": unittest.main()
