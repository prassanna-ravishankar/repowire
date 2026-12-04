#!/usr/bin/env python3
# Fake Claude Code for smoke tests: offers a native inbox socket, runs the real
# SessionStart hook, then logs every inbox message it receives.
import json, os, socket, subprocess, threading, time, uuid
import sys
# `claude agents --json` (hooks look up a session's default name since #651):
# answer with no agents. Without this the fake would start a session per
# lookup, and each one's SessionStart hook would look up again.
if sys.argv[1:2] == ["agents"]:
    print("[]"); sys.exit(0)
home, pid = os.environ["HOME"], os.getpid()
sock_path = os.path.join(home, "i", f"{pid}.sock")
log_path = os.path.join(home, "logs", f"inbox-{os.path.basename(os.getcwd())}.log")
srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
srv.bind(sock_path); srv.listen(8)
def serve():
    while True:
        conn, _ = srv.accept()
        data = b""
        while chunk := conn.recv(65536):
            data += chunk
        conn.close()
        with open(log_path, "a") as f:
            for line in data.decode().splitlines():
                msg = json.loads(line)
                if msg.get("type") == "user":
                    f.write(json.dumps(msg["message"]["content"]) + "\n")
threading.Thread(target=serve, daemon=True).start()
env = dict(os.environ, CLAUDE_CODE_MESSAGING_SOCKET="uds:" + sock_path)
payload = {"session_id": str(uuid.uuid4()), "cwd": os.getcwd(), "hook_event_name": "SessionStart", "source": "startup", "transcript_path": ""}
r = subprocess.run([os.environ["RW_BIN"], "hook", "session"], input=json.dumps(payload), text=True, capture_output=True, env=env)
with open(os.path.join(home, "logs", f"fakeclaude-{pid}.log"), "w") as f:
    f.write(f"cwd={os.getcwd()} pid={pid} rc={r.returncode}\n{r.stderr}\n")
while True:
    time.sleep(3600)
