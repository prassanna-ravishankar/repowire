"""Review-only schema-24 binary switch controller. Sandbox processes only.
No setup, launchd, live config, notification or database restore capability.
"""
import argparse
import json
import os
import pathlib
import socket
import subprocess
import time
import urllib.request
from manifest import digest


def compatible(old, new, old_manifest, new_manifest):
    for binary, manifest in ((old, old_manifest), (new, new_manifest)):
        if digest(binary) != manifest["binary_sha256"]:
            raise RuntimeError("Binary differs from its build manifest")
    if old_manifest["schema"] != 24 or new_manifest["schema"] != 24:
        raise RuntimeError("Only equal schema24 is supported; no restore policy")
    if not old_manifest.get("state_fingerprint") or old_manifest["state_fingerprint"] != new_manifest.get("state_fingerprint"):
        raise RuntimeError("State/migration implementation changed; refuse binary-only rollback")


def free(port):
    with socket.socket() as s:
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        s.bind(("127.0.0.1", port))


class Sandbox:
    def __init__(self, home, port):
        self.home = pathlib.Path(home).resolve()
        if self.home == pathlib.Path.home() or not (self.home / ".release-rehearsal").is_file():
            raise RuntimeError("Unowned sandbox HOME")
        if port not in (8383, 18383):
            raise RuntimeError("Only dedicated watchdog sandbox ports allowed")
        self.port = port
        free(port)  # Abort occupied listener before any mutation.
        config = self.home / ".repowire/config.yaml"
        if config.exists() or (self.home / ".repowire/state.db").exists():
            raise RuntimeError("Watchdog requires fresh sandbox config/state")
        config.parent.mkdir(exist_ok=True, mode=0o700)
        config.write_text(f"daemon:\n    host: 127.0.0.1\n    port: {port}\nrelay:\n    enabled: false\ntelegram:\n    enabled: false\nslack:\n    enabled: false\n")
        config.chmod(0o600)
        self.proc = None
        self.log = open(self.home / "watchdog.log", "ab")

    def start(self, binary):
        free(self.port)
        (self.home / "t").mkdir(exist_ok=True, mode=0o700)
        env = dict(HOME=str(self.home), PATH="/usr/bin:/bin:/usr/sbin:/sbin",
                   TMUX_TMPDIR=str(self.home / "t"), TMUX=str(self.home / "t/gone,0,0"))
        self.proc = subprocess.Popen([str(pathlib.Path(binary).resolve()), "serve"], env=env,
                                     cwd=self.home, stdout=self.log, stderr=self.log)
        (self.home / "owned.pid").write_text(str(self.proc.pid))
        until = time.monotonic() + 15
        while time.monotonic() < until:
            if self.proc.poll() is not None:
                raise RuntimeError("Owned serving process exited")
            try:
                with urllib.request.urlopen(f"http://127.0.0.1:{self.port}/health", timeout=.3) as r:
                    health = json.load(r)
                # Prove listener PID equals our child, not merely a healthy port.
                listeners = subprocess.check_output(["lsof", "-nP", f"-iTCP:{self.port}", "-sTCP:LISTEN", "-t"], text=True).split()
                if set(listeners) != {str(self.proc.pid)}:
                    raise RuntimeError("Listener is not owned process")
                if health.get("status") != "ok" or health.get("schema_version") != 24:
                    raise RuntimeError("Wrong health/schema")
                return
            except (OSError, ValueError, subprocess.CalledProcessError):
                time.sleep(.05)
        raise RuntimeError("Sandbox did not become healthy")

    def stop(self):
        if self.proc is not None and self.proc.poll() is None:
            if (self.home / "owned.pid").read_text() != str(self.proc.pid):
                raise RuntimeError("PID ownership changed; refusing signal")
            self.proc.terminate()
            try:
                self.proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                raise RuntimeError("Process did not stop; refusing binary switch")
        free(self.port)


def run(home, port, old, new, old_manifest, new_manifest, force_fail=False, observe=1):
    compatible(old, new, old_manifest, new_manifest)  # Before starting anything.
    sandbox = Sandbox(home, port)
    launcher = sandbox.home / "launcher"

    def switch(binary):
        sandbox.stop()  # Child exit + listener absence before symlink mutation.
        temporary = sandbox.home / "launcher.next"
        if temporary.exists() or temporary.is_symlink():
            raise RuntimeError("Unexpected launcher.next")
        temporary.symlink_to(pathlib.Path(binary).resolve())
        temporary.replace(launcher)
        sandbox.start(launcher)

    try:
        switch(old)
        try:
            switch(new)
            (sandbox.home / "candidate-ready").write_text(str(sandbox.proc.pid))
            time.sleep(observe)
            if force_fail or sandbox.proc.poll() is not None:
                raise RuntimeError("Forced failure" if force_fail else "Candidate exited")
        except Exception:
            # Compatibility was proven for these exact binary hashes. Keep DB,
            # WAL, config and all intervening writes; do not restore a snapshot.
            compatible(old, new, old_manifest, new_manifest)
            switch(old)
            (sandbox.home / "rollback-ok").write_text(str(sandbox.proc.pid))
            return "ROLLBACK OK (state retained)"
        return "SWITCH OK"
    finally:
        try:
            sandbox.stop()
        finally:
            sandbox.log.close()


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("home")
    p.add_argument("old")
    p.add_argument("new")
    p.add_argument("old_manifest")
    p.add_argument("new_manifest")
    p.add_argument("--port", type=int, default=8383)
    p.add_argument("--force-fail", action="store_true")
    a = p.parse_args()
    print(run(a.home, a.port, a.old, a.new, json.loads(pathlib.Path(a.old_manifest).read_text()),
              json.loads(pathlib.Path(a.new_manifest).read_text()), a.force_fail))
