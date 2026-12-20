# /// script
# requires-python = ">=3.11"
# dependencies = ["websockets==17.4", "PyYAML==6.0.5"]
# ///
"""Offline tests. No owner config or real relay connection."""

import io
import json
import socket
import sys
import threading
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest.mock import patch

sys.dont_write_bytecode = True
from websockets.sync.server import serve

import pilot


class Fixture:
    """One deterministic managed peer. All receives are local."""

    def __init__(self, early=True, bad=None):
        self.early, self.bad = early, bad
        self.frames, self.creates, self.acks = [], [], []

    def recv(self, timeout):
        if not self.frames:
            raise TimeoutError
        return json.dumps(self.frames.pop(0))

    def send(self, raw):
        f = json.loads(raw)
        kind = f["type"]
        if kind == "machine_hello":
            assert f["capabilities"] == {"inbox": False}
            self.frames.append(
                {"type": "machine_hello_ack", "id": f["id"], "home": self.bad == "home"}
            )
            return
        if kind == "http_response":
            self.acks.append((f["request_id"], f["status"]))
            return
        if kind == "machine_list":
            body = {
                "descriptors": [
                    {
                        "id": "managed",
                        "kind": "daemon" if self.bad == "daemon" else "managed",
                    }
                ]
            }
        else:
            assert (
                kind == "machine_request"
                and f["method"] == "POST"
                and f["machine"] == "managed"
            )
            data = pilot.decode(f)
            assert data["from"] == {
                "peer_id": "pilot-test",
                "display_name": "pilot",
                "circle": "managed",
            }
            if f["path"] == "/remote/peers":
                assert data["name"] == "scout"
                body = {
                    "store_epoch": "epoch",
                    "peers": [
                        {
                            "peer_id": "scout",
                            "display_name": "Scout",
                            "backend": "managed",
                            "status": "online",
                            "circle": "other" if self.bad == "circle" else "managed",
                        }
                    ],
                }
            elif f["path"] == "/remote/ask":
                assert data["expected_epoch"] == "epoch" and data["to_peer"] == "scout"
                self.creates.append(data)
                if len(self.creates) == 1:
                    body = {
                        "id": data["id"],
                        "state": "open",
                        "responder": "Scout",
                        "store_epoch": "epoch",
                    }
                    self.settled = dict(
                        body, state="settled", close_reason="ack_with_msg", reply="42"
                    )
                    if self.early:
                        self.push()
                else:
                    assert data == self.creates[0]
                    body = (
                        self.settled
                        if self.bad != "replay"
                        else dict(self.settled, reply="43")
                    )
            else:
                assert f["path"] == "/remote/asks/" + self.settled["id"]
                body = self.settled
        self.frames.append(
            {
                "type": "machine_response",
                "id": f["id"],
                "status": 200,
                "body": pilot.encode(body),
            }
        )
        if not self.early and len(self.creates) == 2:
            self.push()

    def push(self):
        body = {
            k: self.settled[k] for k in ("id", "store_epoch", "close_reason", "reply")
        }
        if self.bad == "push":
            body["reply"] = "43"
        if self.bad == "epoch":
            body["store_epoch"] = "expired"
        for source in ("other", "managed"):
            self.frames.append(
                {
                    "type": "remote_request",
                    "request_id": source,
                    "from_machine": source,
                    "method": "POST",
                    "path": "/remote/settled",
                    "body": pilot.encode(body),
                }
            )


class Tests(unittest.TestCase):
    def exercise(self, ws, command="smoke"):
        client = pilot.Pilot(ws, "pilot-test")
        self.assertEqual(client.discover(), "scout@managed online")
        if command == "list":
            return
        return client.ask(
            pilot.SMOKE if command == "smoke" else "Hello 🌐", command == "smoke"
        )

    def test_smoke_both_orders(self):
        for early in (True, False):
            ws = Fixture(early)
            self.assertIn("Smoke passed", self.exercise(ws))
            self.assertEqual(ws.acks, [("other", 404), ("managed", 200)])
            self.assertEqual(len(ws.creates), 2)
            self.assertEqual(ws.creates[0], ws.creates[1])
            self.assertRegex(ws.creates[0]["id"], r"^ask-\d+-[a-f0-9]{32}$")

    def test_list_and_ask(self):
        ws = Fixture()
        self.exercise(ws, "list")
        self.assertFalse(ws.creates)
        self.assertEqual(self.exercise(ws, "ask"), "42")
        self.assertEqual(len(ws.creates), 1)
        self.assertEqual(ws.creates[0]["text"], "Hello 🌐")

    def test_refusals(self):
        for bad in ("home", "daemon", "circle", "replay", "push", "epoch"):
            with (
                self.subTest(bad=bad),
                self.assertRaises((pilot.Failure, TimeoutError)),
            ):
                self.exercise(Fixture(bad=bad))

    def test_run_uses_dedicated_socket_and_stdin(self):
        config = (
            "relay: {url: wss://relay.repowire.io, enabled: true, api_key: fake-key}"
        )
        fixture = Fixture()
        with (
            patch.object(Path, "read_text", return_value=config),
            patch.object(sys, "stdin", io.TextIOWrapper(io.BytesIO(b"stdin prompt"))),
            patch.object(pilot.socket, "create_connection") as dial,
            patch.object(pilot, "connect") as connect,
            patch.object(
                pilot.secrets,
                "token_hex",
                side_effect=lambda n: "test" if n == 12 else "0" * (2 * n),
            ),
        ):
            connect.return_value.__enter__.return_value = fixture
            self.assertEqual(pilot.run("ask"), "42")
            dial.assert_called_once_with(("relay.repowire.io", 443), timeout=10)
            self.assertEqual(
                connect.call_args.args[0],
                "wss://relay.repowire.io/ws/relay?daemon_id=pilot-test&install="
                + "0" * 32,
            )
            kwargs = connect.call_args.kwargs
            self.assertIsNone(kwargs["proxy"])
            self.assertIs(kwargs["sock"], dial.return_value.__enter__.return_value)
            self.assertEqual(
                kwargs["additional_headers"], {"Authorization": "Bearer fake-key"}
            )
            self.assertEqual(fixture.creates[0]["text"], "stdin prompt")

    def test_production_pin(self):
        for url in (
            "wss://relay.repowire.io.example",
            "ws://relay.repowire.io",
            "https://relay.repowire.io@evil",
        ):
            config = f"relay: {{url: {url}, api_key: fake}}"
            with (
                patch.object(Path, "read_text", return_value=config),
                self.assertRaises(pilot.Failure),
            ):
                pilot.relay_key()

    def test_yaml_failure_private(self):
        err = io.StringIO()
        with (
            patch.object(Path, "read_text", return_value="relay: [fake-secret"),
            patch.object(sys, "argv", ["pilot", "list"]),
            redirect_stderr(err),
        ):
            self.assertEqual(pilot.main(), 1)
        self.assertNotIn("fake-secret", err.getvalue())

    def test_redirect_is_blocked(self):
        # Exercise the actual sync client with a preconnected loopback socket.
        def redirect(conn, req):
            response = conn.respond(302, "redirect")
            response.headers["Location"] = "/another"
            return response

        with serve(lambda ws: None, "127.0.0.1", 0, process_request=redirect) as server:
            addr = server.socket.getsockname()
            thread = threading.Thread(target=server.serve_forever)
            thread.start()
            with (
                socket.create_connection(addr) as sock,
                self.assertRaisesRegex(ValueError, "cannot follow redirect"),
            ):
                pilot.connect(f"ws://127.0.0.1:{addr[1]}/", sock=sock, proxy=None)
        thread.join()


if __name__ == "__main__":
    unittest.main()
